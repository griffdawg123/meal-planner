package auth_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/griffdawg123/meal-planner/auth"
	mealdb "github.com/griffdawg123/meal-planner/db"
	_ "modernc.org/sqlite"
)

func TestMagicLinkAuthentication(t *testing.T) {
	t.Run("verifies a requested link and resolves the session to its household member", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertHousehold(t, database, "household-2", "member-2")
		service := auth.NewService(database)

		if err := service.LinkEmail(context.Background(), "household-2", "member-2", " Person@Example.com "); err != nil {
			t.Fatalf("link email: %v", err)
		}
		magicToken, err := service.RequestMagicLink(context.Background(), "person@example.com")
		if err != nil {
			t.Fatalf("request magic link: %v", err)
		}
		if magicToken == "" {
			t.Fatal("magic-link token: got empty, want non-empty")
		}

		var storedToken string
		if err := database.QueryRow(`SELECT token_hash FROM magic_link`).Scan(&storedToken); err != nil {
			t.Fatalf("read stored magic link: %v", err)
		}
		if storedToken == magicToken {
			t.Errorf("stored magic-link token: got raw token %q, want a hash", storedToken)
		}

		session, err := service.VerifyMagicLink(context.Background(), magicToken)
		if err != nil {
			t.Fatalf("verify magic link: %v", err)
		}
		if session.Token == "" {
			t.Fatal("session token: got empty, want non-empty")
		}

		principal, err := service.ResolveSession(context.Background(), session.Token)
		if err != nil {
			t.Fatalf("resolve session: %v", err)
		}
		if principal.HouseholdID != "household-2" {
			t.Errorf("session household ID: got %q, want %q", principal.HouseholdID, "household-2")
		}
		if principal.MemberID != "member-2" {
			t.Errorf("session member ID: got %q, want %q", principal.MemberID, "member-2")
		}
	})

	t.Run("rejects a second use of the same magic link", func(t *testing.T) {
		service, _, token := newLinkedService(t)

		if _, err := service.VerifyMagicLink(context.Background(), token); err != nil {
			t.Fatalf("first verification: %v", err)
		}
		if _, err := service.VerifyMagicLink(context.Background(), token); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("second verification error: got %v, want ErrInvalidMagicLink", err)
		}
	})

	t.Run("rejects an expired magic link", func(t *testing.T) {
		service, database, token := newLinkedService(t)

		if _, err := database.Exec(`UPDATE magic_link SET created_at = -1, expires_at = 0`); err != nil {
			t.Fatalf("expire magic link: %v", err)
		}
		if _, err := service.VerifyMagicLink(context.Background(), token); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("expired verification error: got %v, want ErrInvalidMagicLink", err)
		}
	})

	t.Run("rejects a magic link created after the verification time", func(t *testing.T) {
		service, database, token := newLinkedService(t)

		// Simulates the clock stepping backwards after the link was requested.
		if _, err := database.Exec(`UPDATE magic_link SET created_at = unixepoch() + 3600, expires_at = unixepoch() + 7200`); err != nil {
			t.Fatalf("future-date magic link: %v", err)
		}
		if _, err := service.VerifyMagicLink(context.Background(), token); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("verification error: got %v, want ErrInvalidMagicLink", err)
		}

		if got := countRows(t, database, "web_session"); got != 0 {
			t.Errorf("web sessions: got %d, want 0", got)
		}
		var usedAt sql.NullInt64
		if err := database.QueryRow(`SELECT used_at FROM magic_link`).Scan(&usedAt); err != nil {
			t.Fatalf("read used_at: %v", err)
		}
		if usedAt.Valid {
			t.Errorf("used_at: got %d, want NULL", usedAt.Int64)
		}
	})

	t.Run("rejects a magic link at the instant it expires", func(t *testing.T) {
		service, database, token := newLinkedService(t)

		if _, err := database.Exec(`UPDATE magic_link SET created_at = unixepoch() - 60, expires_at = unixepoch()`); err != nil {
			t.Fatalf("expire magic link now: %v", err)
		}
		if _, err := service.VerifyMagicLink(context.Background(), token); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("boundary verification error: got %v, want ErrInvalidMagicLink", err)
		}
	})

	t.Run("issues no session when a used magic link is presented again", func(t *testing.T) {
		service, database, token := newLinkedService(t)

		first, err := service.VerifyMagicLink(context.Background(), token)
		if err != nil {
			t.Fatalf("first verification: %v", err)
		}
		if _, err := service.VerifyMagicLink(context.Background(), token); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("second verification error: got %v, want ErrInvalidMagicLink", err)
		}

		if got := countRows(t, database, "web_session"); got != 1 {
			t.Errorf("web sessions: got %d, want 1", got)
		}
		if _, err := service.ResolveSession(context.Background(), first.Token); err != nil {
			t.Errorf("resolve first session after rejected reuse: got %v, want nil", err)
		}
	})

	t.Run("issues no session and prunes the link when it has expired", func(t *testing.T) {
		auth.SetShouldPrune(t, func() bool { return true })
		service, database, token := newLinkedService(t)

		if _, err := database.Exec(`UPDATE magic_link SET created_at = -1, expires_at = 0`); err != nil {
			t.Fatalf("expire magic link: %v", err)
		}
		if _, err := service.VerifyMagicLink(context.Background(), token); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("expired verification error: got %v, want ErrInvalidMagicLink", err)
		}

		if got := countRows(t, database, "web_session"); got != 0 {
			t.Errorf("web sessions: got %d, want 0", got)
		}
		if got := countRows(t, database, "magic_link"); got != 0 {
			t.Errorf("expired magic links: got %d, want 0", got)
		}
	})

	t.Run("rejects unknown and empty magic-link tokens", func(t *testing.T) {
		service, database, _ := newLinkedService(t)

		for _, token := range []string{"", "not-a-real-token"} {
			if _, err := service.VerifyMagicLink(context.Background(), token); !errors.Is(err, auth.ErrInvalidMagicLink) {
				t.Errorf("verify %q error: got %v, want ErrInvalidMagicLink", token, err)
			}
		}
		if got := countRows(t, database, "web_session"); got != 0 {
			t.Errorf("web sessions: got %d, want 0", got)
		}
	})

	t.Run("resolves each session to its own member within a shared household", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertMember(t, database, "household-1", "member-2")
		insertHousehold(t, database, "household-2", "member-3")
		service := auth.NewService(database)

		want := map[string]auth.Principal{
			"one@example.com":   {HouseholdID: "household-1", MemberID: "member-1"},
			"two@example.com":   {HouseholdID: "household-1", MemberID: "member-2"},
			"three@example.com": {HouseholdID: "household-2", MemberID: "member-3"},
		}
		sessions := make(map[string]string)
		for email, principal := range want {
			if err := service.LinkEmail(context.Background(), principal.HouseholdID, principal.MemberID, email); err != nil {
				t.Fatalf("link %s: %v", email, err)
			}
			magicToken, err := service.RequestMagicLink(context.Background(), email)
			if err != nil {
				t.Fatalf("request magic link for %s: %v", email, err)
			}
			session, err := service.VerifyMagicLink(context.Background(), magicToken)
			if err != nil {
				t.Fatalf("verify magic link for %s: %v", email, err)
			}
			sessions[email] = session.Token
		}

		for email, sessionToken := range sessions {
			got, err := service.ResolveSession(context.Background(), sessionToken)
			if err != nil {
				t.Fatalf("resolve session for %s: %v", email, err)
			}
			if got != want[email] {
				t.Errorf("principal for %s: got %+v, want %+v", email, got, want[email])
			}
		}
	})

	t.Run("rejects unknown, empty, and magic-link tokens as sessions", func(t *testing.T) {
		service, _, magicToken := newLinkedService(t)

		for _, token := range []string{"", "not-a-real-token", magicToken} {
			if _, err := service.ResolveSession(context.Background(), token); !errors.Is(err, auth.ErrInvalidSession) {
				t.Errorf("resolve %q error: got %v, want ErrInvalidSession", token, err)
			}
		}
	})

	t.Run("rejects an expired session", func(t *testing.T) {
		service, database, token := newLinkedService(t)
		session, err := service.VerifyMagicLink(context.Background(), token)
		if err != nil {
			t.Fatalf("verify magic link: %v", err)
		}
		if _, err := database.Exec(`UPDATE web_session SET created_at = -1, expires_at = 0`); err != nil {
			t.Fatalf("expire session: %v", err)
		}

		if _, err := service.ResolveSession(context.Background(), session.Token); !errors.Is(err, auth.ErrInvalidSession) {
			t.Fatalf("expired session error: got %v, want ErrInvalidSession", err)
		}
	})

	t.Run("prunes used and expired magic links and expired sessions on verification", func(t *testing.T) {
		auth.SetShouldPrune(t, func() bool { return true })
		service, database, firstToken := newLinkedService(t)
		if _, err := service.VerifyMagicLink(context.Background(), firstToken); err != nil {
			t.Fatalf("verify first magic link: %v", err)
		}
		expiredToken, err := service.RequestMagicLink(context.Background(), "person@example.com")
		if err != nil {
			t.Fatalf("request expiring magic link: %v", err)
		}
		if _, err := database.Exec(`UPDATE web_session SET created_at = -1, expires_at = 0`); err != nil {
			t.Fatalf("expire session: %v", err)
		}
		if _, err := database.Exec(`
			UPDATE magic_link SET created_at = -1, expires_at = 0 WHERE used_at IS NULL
		`); err != nil {
			t.Fatalf("expire magic link: %v", err)
		}
		freshToken, err := service.RequestMagicLink(context.Background(), "person@example.com")
		if err != nil {
			t.Fatalf("request fresh magic link: %v", err)
		}

		if _, err := service.VerifyMagicLink(context.Background(), expiredToken); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("expired link error: got %v, want ErrInvalidMagicLink", err)
		}
		if got := countRows(t, database, "magic_link"); got != 1 {
			t.Errorf("magic_link rows after pruning: got %d, want 1 (the fresh link)", got)
		}
		if got := countRows(t, database, "web_session"); got != 0 {
			t.Errorf("web_session rows after pruning: got %d, want 0", got)
		}

		if _, err := service.VerifyMagicLink(context.Background(), freshToken); err != nil {
			t.Fatalf("verify fresh magic link: %v", err)
		}
		if got := countRows(t, database, "web_session"); got != 1 {
			t.Errorf("web_session rows after verification: got %d, want 1", got)
		}
	})

	t.Run("skips pruning on verifications the sampling check declines", func(t *testing.T) {
		pruneEnabled := false
		auth.SetShouldPrune(t, func() bool { return pruneEnabled })
		service, database, firstToken := newLinkedService(t)
		if _, err := service.VerifyMagicLink(context.Background(), firstToken); err != nil {
			t.Fatalf("verify first magic link: %v", err)
		}
		if _, err := database.Exec(`UPDATE web_session SET created_at = -1, expires_at = 0`); err != nil {
			t.Fatalf("expire session: %v", err)
		}

		if _, err := service.VerifyMagicLink(context.Background(), "not-a-real-token"); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("invalid link error: got %v, want ErrInvalidMagicLink", err)
		}
		if got := countRows(t, database, "web_session"); got != 1 {
			t.Errorf("web_session rows after skipped prune: got %d, want 1 (expired row survives)", got)
		}
		if got := countRows(t, database, "magic_link"); got != 1 {
			t.Errorf("magic_link rows after skipped prune: got %d, want 1 (used row survives)", got)
		}

		pruneEnabled = true
		if _, err := service.VerifyMagicLink(context.Background(), "not-a-real-token"); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("invalid link error: got %v, want ErrInvalidMagicLink", err)
		}
		if got := countRows(t, database, "web_session"); got != 0 {
			t.Errorf("web_session rows after prune: got %d, want 0", got)
		}
		if got := countRows(t, database, "magic_link"); got != 0 {
			t.Errorf("magic_link rows after prune: got %d, want 0", got)
		}
	})

	t.Run("prunes on magic-link requests when the sampling check allows it", func(t *testing.T) {
		pruneEnabled := false
		auth.SetShouldPrune(t, func() bool { return pruneEnabled })
		service, database, _ := newLinkedService(t)
		if _, err := database.Exec(`UPDATE magic_link SET created_at = -1, expires_at = 0`); err != nil {
			t.Fatalf("expire magic link: %v", err)
		}

		if _, err := service.RequestMagicLink(context.Background(), "person@example.com"); err != nil {
			t.Fatalf("request magic link: %v", err)
		}
		if got := countRows(t, database, "magic_link"); got != 2 {
			t.Errorf("magic_link rows after skipped prune: got %d, want 2 (expired row survives)", got)
		}

		pruneEnabled = true
		if _, err := service.RequestMagicLink(context.Background(), "person@example.com"); err != nil {
			t.Fatalf("request magic link: %v", err)
		}
		if got := countRows(t, database, "magic_link"); got != 2 {
			t.Errorf("magic_link rows after prune: got %d, want 2 (expired row removed, two live remain)", got)
		}
	})

	t.Run("keeps unexpired magic links and sessions when pruning runs", func(t *testing.T) {
		auth.SetShouldPrune(t, func() bool { return true })
		service, database, firstToken := newLinkedService(t)
		session, err := service.VerifyMagicLink(context.Background(), firstToken)
		if err != nil {
			t.Fatalf("verify first magic link: %v", err)
		}
		liveToken, err := service.RequestMagicLink(context.Background(), "person@example.com")
		if err != nil {
			t.Fatalf("request live magic link: %v", err)
		}
		// The first link is used (prunable); the second is unexpired and unused, as is the session.
		if _, err := service.VerifyMagicLink(context.Background(), "not-a-real-token"); !errors.Is(err, auth.ErrInvalidMagicLink) {
			t.Fatalf("invalid link error: got %v, want ErrInvalidMagicLink", err)
		}

		if got := countRows(t, database, "magic_link"); got != 1 {
			t.Errorf("magic_link rows after prune: got %d, want 1 (the live link)", got)
		}
		if got := countRows(t, database, "web_session"); got != 1 {
			t.Errorf("web_session rows after prune: got %d, want 1 (the live session)", got)
		}
		if _, err := service.ResolveSession(context.Background(), session.Token); err != nil {
			t.Errorf("resolve live session after prune: got %v, want nil", err)
		}
		if _, err := service.VerifyMagicLink(context.Background(), liveToken); err != nil {
			t.Errorf("verify live link after prune: got %v, want nil", err)
		}
	})

	t.Run("ignores a pruning failure during verification and still attempts every prune", func(t *testing.T) {
		tests := []struct {
			name          string
			blocked       []string
			wantLinkRows  int
			wantSessRows  int
			wantLogParts  []string
			wantNotLogged []string
		}{
			{"magic_link delete fails", []string{"magic_link"}, 2, 0, []string{"prune magic links"}, []string{"prune sessions"}},
			{"web_session delete fails", []string{"web_session"}, 1, 1, []string{"prune sessions"}, []string{"prune magic links"}},
			{"both deletes fail", []string{"magic_link", "web_session"}, 2, 1, []string{"prune magic links", "prune sessions"}, nil},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				// Setup requests also sample the prune seam, so keep it off until the rows are staged.
				pruneEnabled := false
				auth.SetShouldPrune(t, func() bool { return pruneEnabled })
				service, database, firstToken := newLinkedService(t)
				if _, err := service.VerifyMagicLink(context.Background(), firstToken); err != nil {
					t.Fatalf("verify first magic link: %v", err)
				}
				validToken, err := service.RequestMagicLink(context.Background(), "person@example.com")
				if err != nil {
					t.Fatalf("request magic link: %v", err)
				}
				if _, err := database.Exec(`UPDATE web_session SET created_at = -1, expires_at = 0`); err != nil {
					t.Fatalf("expire session: %v", err)
				}
				// The used link and expired session exist, so both prune DELETEs have rows to remove.
				for _, table := range tt.blocked {
					if _, err := database.Exec(`
						CREATE TRIGGER block_` + table + `_delete BEFORE DELETE ON ` + table + `
						BEGIN SELECT RAISE(ABORT, 'delete blocked'); END
					`); err != nil {
						t.Fatalf("create %s delete trigger: %v", table, err)
					}
				}
				var logs bytes.Buffer
				log.SetOutput(&logs)
				t.Cleanup(func() { log.SetOutput(os.Stderr) })

				pruneEnabled = true
				if _, err := service.VerifyMagicLink(context.Background(), "not-a-real-token"); !errors.Is(err, auth.ErrInvalidMagicLink) {
					t.Fatalf("invalid link error: got %v, want ErrInvalidMagicLink", err)
				}
				// Rows are still present exactly where a DELETE was blocked, and gone where it was not.
				if got := countRows(t, database, "magic_link"); got != tt.wantLinkRows {
					t.Errorf("magic_link rows: got %d, want %d", got, tt.wantLinkRows)
				}
				if got := countRows(t, database, "web_session"); got != tt.wantSessRows {
					t.Errorf("web_session rows: got %d, want %d", got, tt.wantSessRows)
				}
				for _, part := range tt.wantLogParts {
					if !strings.Contains(logs.String(), part) {
						t.Errorf("log %q missing %q", logs.String(), part)
					}
				}
				for _, part := range tt.wantNotLogged {
					if strings.Contains(logs.String(), part) {
						t.Errorf("log %q unexpectedly contains %q", logs.String(), part)
					}
				}

				if _, err := service.VerifyMagicLink(context.Background(), firstToken); !errors.Is(err, auth.ErrInvalidMagicLink) {
					t.Fatalf("used link error: got %v, want ErrInvalidMagicLink", err)
				}
				session, err := service.VerifyMagicLink(context.Background(), validToken)
				if err != nil {
					t.Fatalf("verify valid link despite prune failure: %v", err)
				}
				if _, err := service.ResolveSession(context.Background(), session.Token); err != nil {
					t.Fatalf("resolve new session: %v", err)
				}
			})
		}
	})

	t.Run("does not log a pruning failure caused by a cancelled context", func(t *testing.T) {
		auth.SetShouldPrune(t, func() bool { return true })
		service, _, token := newLinkedService(t)
		var logs bytes.Buffer
		log.SetOutput(&logs)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		if _, err := service.VerifyMagicLink(ctx, token); !errors.Is(err, auth.ErrInternal) {
			t.Fatalf("cancelled verify error: got %v, want ErrInternal", err)
		}
		if logs.Len() != 0 {
			t.Errorf("unexpected log output: %q", logs.String())
		}
	})

	t.Run("rejects an email that is not linked to a member", func(t *testing.T) {
		service := auth.NewService(newTestDatabase(t))

		_, err := service.RequestMagicLink(context.Background(), "missing@example.com")
		if !errors.Is(err, auth.ErrIdentityNotFound) {
			t.Fatalf("request error: got %v, want ErrIdentityNotFound", err)
		}
	})

	t.Run("rejects linking an email to a member outside the household", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertHousehold(t, database, "household-2", "member-2")
		service := auth.NewService(database)

		err := service.LinkEmail(context.Background(), "household-1", "member-2", "person@example.com")
		if !errors.Is(err, auth.ErrMemberNotFound) {
			t.Fatalf("link error: got %v, want ErrMemberNotFound", err)
		}
	})
}

func TestLinkEmailDuplicate(t *testing.T) {
	t.Run("returns ErrEmailAlreadyLinked for an email linked to another member", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertMember(t, database, "household-1", "member-2")
		service := auth.NewService(database)
		if err := service.LinkEmail(context.Background(), "household-1", "member-1", "person@example.com"); err != nil {
			t.Fatalf("first link: %v", err)
		}

		err := service.LinkEmail(context.Background(), "household-1", "member-2", " Person@Example.com ")
		if !errors.Is(err, auth.ErrEmailAlreadyLinked) {
			t.Fatalf("link error: got %v, want ErrEmailAlreadyLinked", err)
		}
		if errors.Is(err, auth.ErrInternal) {
			t.Fatalf("link error %v must not be ErrInternal", err)
		}
	})

	t.Run("re-linking the same email to the same member is idempotent", func(t *testing.T) {
		service, database, _ := newLinkedService(t)

		if err := service.LinkEmail(context.Background(), "household-1", "member-1", " Person@Example.com "); err != nil {
			t.Fatalf("re-link: %v", err)
		}
		if got := countRows(t, database, "web_identity"); got != 1 {
			t.Fatalf("web_identity rows: got %d, want 1", got)
		}
	})

	t.Run("returns ErrMemberAlreadyLinked for a member with a different email", func(t *testing.T) {
		service, database, _ := newLinkedService(t)

		err := service.LinkEmail(context.Background(), "household-1", "member-1", "other@example.com")
		if !errors.Is(err, auth.ErrMemberAlreadyLinked) {
			t.Fatalf("link error: got %v, want ErrMemberAlreadyLinked", err)
		}
		if errors.Is(err, auth.ErrInternal) {
			t.Fatalf("link error %v must not be ErrInternal", err)
		}
		if got := countRows(t, database, "web_identity"); got != 1 {
			t.Fatalf("web_identity rows: got %d, want 1", got)
		}
	})

	t.Run("still links distinct emails to distinct members", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertMember(t, database, "household-1", "member-2")
		service := auth.NewService(database)
		for member, email := range map[string]string{"member-1": "a@example.com", "member-2": "b@example.com"} {
			if err := service.LinkEmail(context.Background(), "household-1", member, email); err != nil {
				t.Fatalf("link %s: %v", member, err)
			}
		}
	})
}

func newLinkedService(t *testing.T) (*auth.Service, *sql.DB, string) {
	t.Helper()

	database := newTestDatabase(t)
	insertHousehold(t, database, "household-1", "member-1")
	service := auth.NewService(database)
	if err := service.LinkEmail(context.Background(), "household-1", "member-1", "person@example.com"); err != nil {
		t.Fatalf("link email: %v", err)
	}
	token, err := service.RequestMagicLink(context.Background(), "person@example.com")
	if err != nil {
		t.Fatalf("request magic link: %v", err)
	}
	return service, database, token
}

func newTestDatabase(t *testing.T) *sql.DB {
	t.Helper()

	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	return database
}

func insertHousehold(t *testing.T, database *sql.DB, householdID, memberID string) {
	t.Helper()

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("begin household creation: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(
		`INSERT INTO household (id, name, timezone, created_by_member_id) VALUES (?, ?, ?, ?)`,
		householdID, "Test Household", "Australia/Sydney", memberID,
	); err != nil {
		t.Fatalf("insert household: %v", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO member (id, household_id, name) VALUES (?, ?, ?)`,
		memberID, householdID, "Test Member",
	); err != nil {
		t.Fatalf("insert member: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit household creation: %v", err)
	}
}

func insertMember(t *testing.T, database *sql.DB, householdID, memberID string) {
	t.Helper()

	if _, err := database.Exec(
		`INSERT INTO member (id, household_id, name) VALUES (?, ?, ?)`,
		memberID, householdID, "Test Member",
	); err != nil {
		t.Fatalf("insert member: %v", err)
	}
}

func countRows(t *testing.T, database *sql.DB, table string) int {
	t.Helper()

	var count int
	if err := database.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil {
		t.Fatalf("count %s rows: %v", table, err)
	}
	return count
}

func TestPruneStatementsUseIndexes(t *testing.T) {
	database := newTestDatabase(t)

	for index, stmt := range auth.PruneStatements() {
		args := make([]any, stmt.Params)
		for i := range args {
			args[i] = 0
		}
		rows, err := database.Query(`EXPLAIN QUERY PLAN `+stmt.SQL, args...)
		if err != nil {
			t.Fatalf("explain %q: %v", stmt.SQL, err)
		}
		var plan string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatalf("scan plan: %v", err)
			}
			plan += detail + "\n"
		}
		rows.Close()
		if !strings.Contains(plan, index) {
			t.Errorf("%q does not use %s: %s", stmt.SQL, index, plan)
		}
	}
}

func TestRevokeSession(t *testing.T) {
	database := newTestDatabase(t)
	insertHousehold(t, database, "household-revoke", "member-revoke")
	service := auth.NewService(database)
	ctx := context.Background()

	if err := service.LinkEmail(ctx, "household-revoke", "member-revoke", "sam@example.com"); err != nil {
		t.Fatalf("link email: %v", err)
	}
	token, err := service.RequestMagicLink(ctx, "sam@example.com")
	if err != nil {
		t.Fatalf("request magic link: %v", err)
	}
	session, err := service.VerifyMagicLink(ctx, token)
	if err != nil {
		t.Fatalf("verify magic link: %v", err)
	}

	if err := service.RevokeSession(ctx, session.Token); err != nil {
		t.Fatalf("revoke session: %v", err)
	}
	if _, err := service.ResolveSession(ctx, session.Token); !errors.Is(err, auth.ErrInvalidSession) {
		t.Fatalf("resolve revoked session err = %v, want ErrInvalidSession", err)
	}
	// Revoking again or revoking an empty token is a no-op.
	if err := service.RevokeSession(ctx, session.Token); err != nil {
		t.Fatalf("second revoke session: %v", err)
	}
	if err := service.RevokeSession(ctx, ""); err != nil {
		t.Fatalf("empty revoke session: %v", err)
	}
}
