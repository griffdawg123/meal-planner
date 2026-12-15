package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"os"
	"strings"
	"testing"

	mealdb "github.com/griffdawg123/meal-planner/db"
	// modernc.org/sqlite is pure Go, so self-hosters do not need a C toolchain.
	_ "modernc.org/sqlite"
)

func TestHouseholdMemberSchema(t *testing.T) {
	t.Run("creates a household with its first member", func(t *testing.T) {
		database := newTestDatabase(t)

		insertHousehold(t, database, "household-1", "member-1")
	})

	t.Run("rejects a creator from another household", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertHousehold(t, database, "household-2", "member-2")

		tx, err := database.Begin()
		if err != nil {
			t.Fatalf("begin creator update: %v", err)
		}
		if _, err := tx.Exec(`UPDATE household SET created_by_member_id = ? WHERE id = ?`, "member-2", "household-1"); err != nil {
			t.Fatalf("update creator before deferred constraint check: %v", err)
		}
		if err := tx.Commit(); err == nil {
			t.Fatal("commit accepted a creator belonging to another household")
		}
	})

	t.Run("deleting a household cascades to its members", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		if _, err := database.Exec(`DELETE FROM household WHERE id = ?`, "household-1"); err != nil {
			t.Fatalf("delete household: %v", err)
		}

		var members int
		if err := database.QueryRow(`SELECT count(*) FROM member WHERE household_id = ?`, "household-1").Scan(&members); err != nil {
			t.Fatalf("count members: %v", err)
		}
		if members != 0 {
			t.Fatalf("members remaining after household deletion: got %d, want 0", members)
		}
	})
}

func TestPreferenceSchema(t *testing.T) {
	database := newTestDatabase(t)
	insertHousehold(t, database, "household-1", "member-1")
	insertHousehold(t, database, "household-2", "member-2")

	if _, err := database.Exec(`
		INSERT INTO preference (id, household_id, kind, category, value)
		VALUES (?, ?, ?, ?, ?)
	`, "preference-household", "household-1", "hard", "allergy", "peanuts"); err != nil {
		t.Fatalf("insert household preference: %v", err)
	}
	if _, err := database.Exec(`
		INSERT INTO preference (id, household_id, member_id, kind, category, value, strength)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, "preference-member", "household-1", "member-1", "soft", "cuisine", "Italian", 4); err != nil {
		t.Fatalf("insert member preference: %v", err)
	}

	var householdKind, memberKind string
	if err := database.QueryRow(`SELECT kind FROM preference WHERE id = ?`, "preference-household").Scan(&householdKind); err != nil {
		t.Fatalf("read household preference kind: %v", err)
	}
	if err := database.QueryRow(`SELECT kind FROM preference WHERE id = ?`, "preference-member").Scan(&memberKind); err != nil {
		t.Fatalf("read member preference kind: %v", err)
	}
	if householdKind != "hard" || memberKind != "soft" {
		t.Fatalf("preference kinds: got household=%q member=%q, want household=%q member=%q", householdKind, memberKind, "hard", "soft")
	}

	if _, err := database.Exec(`
		INSERT INTO preference (id, household_id, member_id, kind, category, value, strength)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, "preference-wrong-household", "household-1", "member-2", "soft", "dislike", "mushrooms", 3); err == nil {
		t.Fatal("insert accepted a preference for a member belonging to another household")
	}
}

func TestStapleSchema(t *testing.T) {
	t.Run("stores a staple ingredient for a household", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		insertStaple(t, database, "staple-1", "household-1", "salt")

		var name string
		if err := database.QueryRow(`SELECT name FROM staple WHERE id = ?`, "staple-1").Scan(&name); err != nil {
			t.Fatalf("read staple name: %v", err)
		}
		if name != "salt" {
			t.Fatalf("staple name: got %q, want %q", name, "salt")
		}
	})

	t.Run("rejects a second staple with the same name in a household", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertStaple(t, database, "staple-1", "household-1", "salt")

		if _, err := database.Exec(
			`INSERT INTO staple (id, household_id, name) VALUES (?, ?, ?)`,
			"staple-2", "household-1", "salt",
		); err == nil {
			t.Fatal("insert accepted a duplicate staple name in the same household")
		}
	})

	t.Run("allows the same staple name in different households", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertHousehold(t, database, "household-2", "member-2")
		insertStaple(t, database, "staple-1", "household-1", "salt")

		insertStaple(t, database, "staple-2", "household-2", "salt")
	})

	t.Run("rejects an empty or unTrimmed name", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		for _, name := range []string{"", " salt", "salt ", "  "} {
			if _, err := database.Exec(
				`INSERT INTO staple (id, household_id, name) VALUES (?, ?, ?)`,
				"staple-1", "household-1", name,
			); err == nil {
				t.Errorf("insert accepted staple name %q, want rejection", name)
			}
		}
	})

	t.Run("rejects a staple for an unknown household", func(t *testing.T) {
		database := newTestDatabase(t)

		if _, err := database.Exec(
			`INSERT INTO staple (id, household_id, name) VALUES (?, ?, ?)`,
			"staple-1", "missing-household", "salt",
		); err == nil {
			t.Fatal("insert accepted a staple for an unknown household")
		}
	})

	t.Run("deleting a household cascades to its staples", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertStaple(t, database, "staple-1", "household-1", "salt")

		if _, err := database.Exec(`DELETE FROM household WHERE id = ?`, "household-1"); err != nil {
			t.Fatalf("delete household: %v", err)
		}

		assertRowCount(t, database, "staple", 0)
	})
}

func insertStaple(t *testing.T, database *sql.DB, id, householdID, name string) {
	t.Helper()

	if _, err := database.Exec(
		`INSERT INTO staple (id, household_id, name) VALUES (?, ?, ?)`,
		id, householdID, name,
	); err != nil {
		t.Fatalf("insert staple %s: %v", name, err)
	}
}

func TestMagicLinkSchema(t *testing.T) {
	t.Run("stores an unused link for a member", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		insertMagicLink(t, database, tokenHash(1), "member-1", 100, 200)
	})

	t.Run("rejects a link for an unknown member", func(t *testing.T) {
		database := newTestDatabase(t)

		if err := execMagicLink(database, tokenHash(1), "missing-member", 100, 200); err == nil {
			t.Fatal("insert accepted a magic link for an unknown member: got nil error, want error")
		}
	})

	t.Run("rejects a token hash that is not a SHA-256 digest", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		if err := execMagicLink(database, []byte("raw-token"), "member-1", 100, 200); err == nil {
			t.Fatal("insert accepted a non-digest token hash: got nil error, want error")
		}
	})

	t.Run("rejects a token hash that is null or not a blob", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		assertTokenHashRequired(t, database)
	})

	t.Run("rejects a link that expires before it is created", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		if err := execMagicLink(database, tokenHash(1), "member-1", 200, 200); err == nil {
			t.Fatal("insert accepted expires_at equal to created_at: got nil error, want error")
		}
	})

	t.Run("allows consuming a link within its lifetime", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertMagicLink(t, database, tokenHash(1), "member-1", 100, 200)

		if _, err := database.Exec(`UPDATE magic_link SET used_at = 150`); err != nil {
			t.Fatalf("consume magic link: got %v, want nil", err)
		}
	})

	t.Run("rejects consuming a link at or after its expiry", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertMagicLink(t, database, tokenHash(1), "member-1", 100, 200)

		for _, usedAt := range []int64{200, 201} {
			if _, err := database.Exec(`UPDATE magic_link SET used_at = ?`, usedAt); err == nil {
				t.Errorf("consume at %d: got nil error, want error", usedAt)
			}
		}
	})

	t.Run("rejects consuming a link before it was created", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertMagicLink(t, database, tokenHash(1), "member-1", 100, 200)

		if _, err := database.Exec(`UPDATE magic_link SET used_at = 99`); err == nil {
			t.Fatal("consume before creation: got nil error, want error")
		}
	})

	t.Run("rejects clearing or changing the use of a consumed link", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertMagicLink(t, database, tokenHash(1), "member-1", 100, 200)
		if _, err := database.Exec(`UPDATE magic_link SET used_at = 150`); err != nil {
			t.Fatalf("consume magic link: %v", err)
		}

		for _, statement := range []string{
			`UPDATE magic_link SET used_at = NULL`,
			`UPDATE magic_link SET used_at = 160`,
		} {
			if _, err := database.Exec(statement); err == nil {
				t.Errorf("%s: got nil error, want error", statement)
			}
		}

		var usedAt int64
		if err := database.QueryRow(`SELECT used_at FROM magic_link`).Scan(&usedAt); err != nil {
			t.Fatalf("read used_at: %v", err)
		}
		if usedAt != 150 {
			t.Errorf("used_at after rejected updates: got %d, want 150", usedAt)
		}
	})

	t.Run("rejects timestamps that are not integers", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		for _, values := range [][2]any{
			{"never", 200},
			{100, "never"},
			{100, 200.5},
		} {
			if _, err := database.Exec(
				`INSERT INTO magic_link (token_hash, member_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
				tokenHash(1), "member-1", values[0], values[1],
			); err == nil {
				t.Errorf("insert created_at=%v expires_at=%v: got nil error, want error", values[0], values[1])
			}
		}

		insertMagicLink(t, database, tokenHash(2), "member-1", 100, 200)
		for _, statement := range []string{
			`UPDATE magic_link SET expires_at = 'never'`,
			`UPDATE magic_link SET used_at = 'never'`,
			`UPDATE magic_link SET used_at = 150.5`,
		} {
			if _, err := database.Exec(statement); err == nil {
				t.Errorf("%s: got nil error, want error", statement)
			}
		}
	})

	t.Run("deleting a member cascades to its magic links", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		if _, err := database.Exec(
			`INSERT INTO member (id, household_id, name) VALUES (?, ?, ?)`,
			"member-2", "household-1", "Second Member",
		); err != nil {
			t.Fatalf("insert second member: %v", err)
		}
		insertMagicLink(t, database, tokenHash(1), "member-2", 100, 200)

		if _, err := database.Exec(`DELETE FROM member WHERE id = ?`, "member-2"); err != nil {
			t.Fatalf("delete member: %v", err)
		}

		var links int
		if err := database.QueryRow(`SELECT count(*) FROM magic_link`).Scan(&links); err != nil {
			t.Fatalf("count magic links: %v", err)
		}
		if links != 0 {
			t.Errorf("magic links remaining after member deletion: got %d, want 0", links)
		}
	})
}

func TestApplySchemaCanBeReapplied(t *testing.T) {
	database := newTestDatabase(t)
	insertHousehold(t, database, "household-1", "member-1")

	var householdCreatedAt, memberCreatedAt string
	if err := database.QueryRow(
		`SELECT created_at FROM household WHERE id = ?`, "household-1",
	).Scan(&householdCreatedAt); err != nil {
		t.Fatalf("read household creation time: %v", err)
	}
	if err := database.QueryRow(
		`SELECT created_at FROM member WHERE id = ?`, "member-1",
	).Scan(&memberCreatedAt); err != nil {
		t.Fatalf("read member creation time: %v", err)
	}

	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("reapply schema: %v", err)
	}

	var householdID, householdName, timezone, creatorID, gotHouseholdCreatedAt string
	if err := database.QueryRow(
		`SELECT id, name, timezone, created_by_member_id, created_at FROM household WHERE id = ?`,
		"household-1",
	).Scan(&householdID, &householdName, &timezone, &creatorID, &gotHouseholdCreatedAt); err != nil {
		t.Fatalf("read household after schema reapplication: %v", err)
	}
	if householdID != "household-1" || householdName != "Test Household" || timezone != "Australia/Sydney" || creatorID != "member-1" || gotHouseholdCreatedAt != householdCreatedAt {
		t.Fatalf(
			"household changed after schema reapplication: got (%q, %q, %q, %q, %q), want (%q, %q, %q, %q, %q)",
			householdID, householdName, timezone, creatorID, gotHouseholdCreatedAt,
			"household-1", "Test Household", "Australia/Sydney", "member-1", householdCreatedAt,
		)
	}

	var memberID, memberHouseholdID, memberName, gotMemberCreatedAt string
	if err := database.QueryRow(
		`SELECT id, household_id, name, created_at FROM member WHERE id = ?`,
		"member-1",
	).Scan(&memberID, &memberHouseholdID, &memberName, &gotMemberCreatedAt); err != nil {
		t.Fatalf("read member after schema reapplication: %v", err)
	}
	if memberID != "member-1" || memberHouseholdID != "household-1" || memberName != "Test Member" || gotMemberCreatedAt != memberCreatedAt {
		t.Fatalf(
			"member changed after schema reapplication: got (%q, %q, %q, %q), want (%q, %q, %q, %q)",
			memberID, memberHouseholdID, memberName, gotMemberCreatedAt,
			"member-1", "household-1", "Test Member", memberCreatedAt,
		)
	}
}

func TestApplySchemaUpgradesMagicLinkLifecycle(t *testing.T) {
	// The fixture is the schema as released before the magic-link lifecycle
	// rules, so existing databases must gain them when the schema is reapplied.
	legacySchema, err := os.ReadFile("testdata/schema_before_magic_link_lifecycle.sql")
	if err != nil {
		t.Fatalf("read legacy schema: %v", err)
	}
	database := openTestDatabase(t)
	if _, err := database.Exec(string(legacySchema)); err != nil {
		t.Fatalf("apply legacy schema: %v", err)
	}
	insertHousehold(t, database, "household-1", "member-1")
	insertMagicLink(t, database, tokenHash(1), "member-1", 100, 200)

	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("upgrade schema: %v", err)
	}

	for _, statement := range []string{
		`UPDATE magic_link SET used_at = 201`,
		`UPDATE magic_link SET used_at = 99`,
		`UPDATE magic_link SET expires_at = 'never'`,
	} {
		if _, err := database.Exec(statement); err == nil {
			t.Errorf("%s: got nil error, want error", statement)
		}
	}
	if err := execMagicLink(database, tokenHash(2), "member-1", 100, 200); err != nil {
		t.Fatalf("insert magic link after upgrade: got %v, want nil", err)
	}
	if _, err := database.Exec(
		`INSERT INTO magic_link (token_hash, member_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		tokenHash(3), "member-1", 100, "never",
	); err == nil {
		t.Error("insert non-expiring magic link after upgrade: got nil error, want error")
	}
	assertTokenHashRequired(t, database)

	if _, err := database.Exec(`UPDATE magic_link SET used_at = 150 WHERE token_hash = ?`, tokenHash(1)); err != nil {
		t.Fatalf("consume magic link after upgrade: got %v, want nil", err)
	}
	if _, err := database.Exec(`UPDATE magic_link SET used_at = NULL WHERE token_hash = ?`, tokenHash(1)); err == nil {
		t.Error("reset consumed magic link after upgrade: got nil error, want error")
	}
}

func TestApplySchemaDiscardsInvalidLegacyMagicLinks(t *testing.T) {
	legacySchema, err := os.ReadFile("testdata/schema_before_magic_link_lifecycle.sql")
	if err != nil {
		t.Fatalf("read legacy schema: %v", err)
	}
	database := openTestDatabase(t)
	if _, err := database.Exec(string(legacySchema)); err != nil {
		t.Fatalf("apply legacy schema: %v", err)
	}
	insertHousehold(t, database, "household-1", "member-1")

	// Every row below was accepted by the legacy schema's constraints.
	legacyRows := []struct {
		name      string
		hash      any
		createdAt any
		expiresAt any
		usedAt    any
	}{
		{"valid unused link", tokenHash(1), 100, 200, nil},
		{"valid consumed link", tokenHash(2), 100, 200, 150},
		{"non-expiring link", tokenHash(3), 100, "never", nil},
		{"fractional created_at", tokenHash(4), 100.5, 200, nil},
		{"null token hash", nil, 100, 200, nil},
		{"text token hash", strings.Repeat("x", 32), 100, 200, nil},
		{"consumed at expiry", tokenHash(5), 100, 200, 200},
		{"consumed before creation", tokenHash(6), 100, 200, 99},
		{"text used_at", tokenHash(7), 100, 200, "soon"},
	}
	for _, row := range legacyRows {
		if _, err := database.Exec(
			`INSERT INTO magic_link (token_hash, member_id, created_at, expires_at, used_at) VALUES (?, ?, ?, ?, ?)`,
			row.hash, "member-1", row.createdAt, row.expiresAt, row.usedAt,
		); err != nil {
			t.Fatalf("insert legacy %s: %v", row.name, err)
		}
	}

	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("upgrade schema: %v", err)
	}

	rows, err := database.Query(`SELECT token_hash FROM magic_link ORDER BY created_at, used_at`)
	if err != nil {
		t.Fatalf("query magic links: %v", err)
	}
	defer rows.Close()

	var remaining [][]byte
	for rows.Next() {
		var hash []byte
		if err := rows.Scan(&hash); err != nil {
			t.Fatalf("scan magic link: %v", err)
		}
		remaining = append(remaining, hash)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate magic links: %v", err)
	}

	want := [][]byte{tokenHash(1), tokenHash(2)}
	if len(remaining) != len(want) || !bytes.Equal(remaining[0], want[0]) || !bytes.Equal(remaining[1], want[1]) {
		t.Fatalf("magic links after upgrade: got %x, want %x", remaining, want)
	}
}

func newTestDatabase(t *testing.T) *sql.DB {
	t.Helper()

	database := openTestDatabase(t)
	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	return database
}

func openTestDatabase(t *testing.T) *sql.DB {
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
		t.Fatalf("insert first member: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit household creation: %v", err)
	}
}

func insertMagicLink(t *testing.T, database *sql.DB, hash []byte, memberID string, createdAt, expiresAt int64) {
	t.Helper()

	if err := execMagicLink(database, hash, memberID, createdAt, expiresAt); err != nil {
		t.Fatalf("insert magic link: %v", err)
	}
}

func execMagicLink(database *sql.DB, hash []byte, memberID string, createdAt, expiresAt int64) error {
	return execMagicLinkValue(database, hash, memberID, createdAt, expiresAt)
}

func execMagicLinkValue(database *sql.DB, hash any, memberID string, createdAt, expiresAt int64) error {
	_, err := database.Exec(
		`INSERT INTO magic_link (token_hash, member_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hash, memberID, createdAt, expiresAt,
	)
	return err
}

// assertTokenHashRequired checks that magic links cannot be stored or updated
// with a token hash that is NULL or a 32-character string rather than a
// 32-byte digest. The database must contain member-1.
func assertTokenHashRequired(t *testing.T, database *sql.DB) {
	t.Helper()

	textHash := strings.Repeat("a", 32)
	for _, hash := range []any{nil, textHash} {
		for attempt := 0; attempt < 2; attempt++ {
			if err := execMagicLinkValue(database, hash, "member-1", 100, 200); err == nil {
				t.Errorf("insert token_hash=%v (attempt %d): got nil error, want error", hash, attempt+1)
			}
		}
	}

	valid := tokenHash(99)
	insertMagicLink(t, database, valid, "member-1", 100, 200)
	for _, hash := range []any{nil, textHash} {
		if _, err := database.Exec(
			`UPDATE magic_link SET token_hash = ? WHERE token_hash = ?`, hash, valid,
		); err == nil {
			t.Errorf("update token_hash to %v: got nil error, want error", hash)
		}
	}

	var invalid int
	if err := database.QueryRow(
		`SELECT count(*) FROM magic_link WHERE typeof(token_hash) <> 'blob' OR length(token_hash) <> 32`,
	).Scan(&invalid); err != nil {
		t.Fatalf("count invalid token hashes: %v", err)
	}
	if invalid != 0 {
		t.Errorf("magic links with invalid token hashes: got %d, want 0", invalid)
	}
}

// tokenHash returns a distinct 32-byte value shaped like a SHA-256 digest.
func tokenHash(seed byte) []byte {
	hash := sha256.Sum256([]byte{seed})
	return hash[:]
}

func TestAwayNightSchema(t *testing.T) {
	t.Run("records the nights a member is away", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		insertAwayNight(t, database, "household-1", "member-1", "2026-10-06")
		insertAwayNight(t, database, "household-1", "member-1", "2026-10-08")

		rows, err := database.Query(
			`SELECT night FROM away_night WHERE household_id = ? AND member_id = ? ORDER BY night`,
			"household-1", "member-1",
		)
		if err != nil {
			t.Fatalf("query away nights: %v", err)
		}
		defer rows.Close()

		var nights []string
		for rows.Next() {
			var night string
			if err := rows.Scan(&night); err != nil {
				t.Fatalf("scan away night: %v", err)
			}
			nights = append(nights, night)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate away nights: %v", err)
		}
		if len(nights) != 2 || nights[0] != "2026-10-06" || nights[1] != "2026-10-08" {
			t.Fatalf("away nights: got %q, want %q", nights, []string{"2026-10-06", "2026-10-08"})
		}
	})

	t.Run("rejects recording the same member away twice on one night", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertAwayNight(t, database, "household-1", "member-1", "2026-10-06")

		if _, err := database.Exec(
			`INSERT INTO away_night (household_id, member_id, night) VALUES (?, ?, ?)`,
			"household-1", "member-1", "2026-10-06",
		); err == nil {
			t.Fatal("insert accepted a duplicate away night for the same member")
		}
	})

	t.Run("rejects an away night for a member of another household", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertHousehold(t, database, "household-2", "member-2")

		if _, err := database.Exec(
			`INSERT INTO away_night (household_id, member_id, night) VALUES (?, ?, ?)`,
			"household-1", "member-2", "2026-10-06",
		); err == nil {
			t.Fatal("insert accepted an away night for a member belonging to another household")
		}
	})

	t.Run("rejects nights that are not calendar dates", func(t *testing.T) {
		for _, night := range []string{"", "Tuesday", "2026-10-6", "2026-02-30", "2026-10-06T18:00:00", " 2026-10-06"} {
			database := newTestDatabase(t)
			insertHousehold(t, database, "household-1", "member-1")

			if _, err := database.Exec(
				`INSERT INTO away_night (household_id, member_id, night) VALUES (?, ?, ?)`,
				"household-1", "member-1", night,
			); err == nil {
				t.Errorf("insert accepted away night %q, want rejection", night)
			}
		}
	})

	t.Run("marking a member present again removes only that night", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertAwayNight(t, database, "household-1", "member-1", "2026-10-06")
		insertAwayNight(t, database, "household-1", "member-1", "2026-10-07")

		if _, err := database.Exec(
			`DELETE FROM away_night WHERE member_id = ? AND night = ?`, "member-1", "2026-10-06",
		); err != nil {
			t.Fatalf("delete away night: %v", err)
		}

		var remaining string
		if err := database.QueryRow(
			`SELECT group_concat(night) FROM away_night WHERE member_id = ?`, "member-1",
		).Scan(&remaining); err != nil {
			t.Fatalf("read remaining away nights: %v", err)
		}
		if remaining != "2026-10-07" {
			t.Fatalf("remaining away nights: got %q, want %q", remaining, "2026-10-07")
		}
	})

	t.Run("deleting a household cascades to its away nights", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertAwayNight(t, database, "household-1", "member-1", "2026-10-06")

		if _, err := database.Exec(`DELETE FROM household WHERE id = ?`, "household-1"); err != nil {
			t.Fatalf("delete household: %v", err)
		}

		var awayNights int
		if err := database.QueryRow(`SELECT count(*) FROM away_night`).Scan(&awayNights); err != nil {
			t.Fatalf("count away nights: %v", err)
		}
		if awayNights != 0 {
			t.Fatalf("away nights remaining after household deletion: got %d, want 0", awayNights)
		}
	})
}

func insertAwayNight(t *testing.T, database *sql.DB, householdID, memberID, night string) {
	t.Helper()

	if _, err := database.Exec(
		`INSERT INTO away_night (household_id, member_id, night) VALUES (?, ?, ?)`,
		householdID, memberID, night,
	); err != nil {
		t.Fatalf("insert away night %s for %s: %v", night, memberID, err)
	}
}

func TestTelegramIdentitySchema(t *testing.T) {
	t.Run("links a telegram user to a member and resolves their household", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertTelegramIdentity(t, database, 123456789, "member-1")

		var householdID, memberID string
		if err := database.QueryRow(`
			SELECT member.household_id, member.id
			FROM telegram_identity
			JOIN member ON member.id = telegram_identity.member_id
			WHERE telegram_identity.telegram_user_id = ?
		`, 123456789).Scan(&householdID, &memberID); err != nil {
			t.Fatalf("resolve telegram identity: %v", err)
		}
		if householdID != "household-1" || memberID != "member-1" {
			t.Fatalf("resolved identity: got (%q, %q), want (%q, %q)", householdID, memberID, "household-1", "member-1")
		}
	})

	t.Run("an unlinked telegram user resolves to no member", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertTelegramIdentity(t, database, 123456789, "member-1")

		var memberID string
		err := database.QueryRow(
			`SELECT member_id FROM telegram_identity WHERE telegram_user_id = ?`, 987654321,
		).Scan(&memberID)
		if err != sql.ErrNoRows {
			t.Fatalf("resolve unlinked telegram user: got %v, want %v", err, sql.ErrNoRows)
		}
	})

	t.Run("rejects linking one telegram user to two members", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertHousehold(t, database, "household-2", "member-2")
		insertTelegramIdentity(t, database, 123456789, "member-1")

		if err := execTelegramIdentity(database, 123456789, "member-2", 100); err == nil {
			t.Fatal("insert telegram user linked to a second member: got nil error, want error")
		}
	})

	t.Run("rejects linking two telegram users to one member", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertTelegramIdentity(t, database, 123456789, "member-1")

		if err := execTelegramIdentity(database, 987654321, "member-1", 100); err == nil {
			t.Fatal("insert second telegram user for one member: got nil error, want error")
		}
	})

	t.Run("rejects a link for an unknown member", func(t *testing.T) {
		database := newTestDatabase(t)

		if err := execTelegramIdentity(database, 123456789, "missing-member", 100); err == nil {
			t.Fatal("insert telegram identity for an unknown member: got nil error, want error")
		}
	})

	t.Run("rejects telegram user ids that are not positive integers", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		for _, userID := range []any{nil, 0, -5, 12.5, "alice"} {
			if err := execTelegramIdentity(database, userID, "member-1", 100); err == nil {
				t.Errorf("insert telegram_user_id=%v: got nil error, want error", userID)
			}
		}
	})

	t.Run("rejects a link time that is not an integer", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		for _, linkedAt := range []any{nil, "now", 100.5} {
			if err := execTelegramIdentity(database, 123456789, "member-1", linkedAt); err == nil {
				t.Errorf("insert linked_at=%v: got nil error, want error", linkedAt)
			}
		}
	})

	t.Run("deleting a member cascades to its telegram identity", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertSecondMember(t, database, "household-1", "member-2")
		insertTelegramIdentity(t, database, 123456789, "member-2")

		if _, err := database.Exec(`DELETE FROM member WHERE id = ?`, "member-2"); err != nil {
			t.Fatalf("delete member: %v", err)
		}

		assertRowCount(t, database, "telegram_identity", 0)
	})
}

func TestTelegramLinkCodeSchema(t *testing.T) {
	t.Run("stores an unused code for a member", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		insertTelegramLinkCode(t, database, tokenHash(1), "member-1", 100, 200)
	})

	t.Run("rejects a code for an unknown member", func(t *testing.T) {
		database := newTestDatabase(t)

		if err := execTelegramLinkCode(database, tokenHash(1), "missing-member", 100, 200); err == nil {
			t.Fatal("insert link code for an unknown member: got nil error, want error")
		}
	})

	t.Run("rejects a code hash that is not a SHA-256 digest", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		for _, hash := range []any{nil, []byte("ABCD-1234"), strings.Repeat("a", 32)} {
			if err := execTelegramLinkCode(database, hash, "member-1", 100, 200); err == nil {
				t.Errorf("insert code_hash=%v: got nil error, want error", hash)
			}
		}
	})

	t.Run("rejects a code that expires before it is created", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		if err := execTelegramLinkCode(database, tokenHash(1), "member-1", 200, 200); err == nil {
			t.Fatal("insert expires_at equal to created_at: got nil error, want error")
		}
	})

	t.Run("rejects timestamps that are not integers", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		for _, values := range [][2]any{
			{"never", 200},
			{100, "never"},
			{100, 200.5},
		} {
			if err := execTelegramLinkCode(database, tokenHash(1), "member-1", values[0], values[1]); err == nil {
				t.Errorf("insert created_at=%v expires_at=%v: got nil error, want error", values[0], values[1])
			}
		}

		insertTelegramLinkCode(t, database, tokenHash(2), "member-1", 100, 200)
		for _, statement := range []string{
			`UPDATE telegram_link_code SET used_at = 'never'`,
			`UPDATE telegram_link_code SET used_at = 150.5`,
		} {
			if _, err := database.Exec(statement); err == nil {
				t.Errorf("%s: got nil error, want error", statement)
			}
		}
	})

	t.Run("allows consuming a code within its lifetime", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertTelegramLinkCode(t, database, tokenHash(1), "member-1", 100, 200)

		if _, err := database.Exec(`UPDATE telegram_link_code SET used_at = 150`); err != nil {
			t.Fatalf("consume link code: got %v, want nil", err)
		}
	})

	t.Run("rejects consuming a code outside its lifetime", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertTelegramLinkCode(t, database, tokenHash(1), "member-1", 100, 200)

		for _, usedAt := range []int64{99, 200, 201} {
			if _, err := database.Exec(`UPDATE telegram_link_code SET used_at = ?`, usedAt); err == nil {
				t.Errorf("consume at %d: got nil error, want error", usedAt)
			}
		}
	})

	t.Run("rejects clearing or changing the use of a consumed code", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertTelegramLinkCode(t, database, tokenHash(1), "member-1", 100, 200)
		if _, err := database.Exec(`UPDATE telegram_link_code SET used_at = 150`); err != nil {
			t.Fatalf("consume link code: %v", err)
		}

		for _, statement := range []string{
			`UPDATE telegram_link_code SET used_at = NULL`,
			`UPDATE telegram_link_code SET used_at = 160`,
		} {
			if _, err := database.Exec(statement); err == nil {
				t.Errorf("%s: got nil error, want error", statement)
			}
		}

		var usedAt int64
		if err := database.QueryRow(`SELECT used_at FROM telegram_link_code`).Scan(&usedAt); err != nil {
			t.Fatalf("read used_at: %v", err)
		}
		if usedAt != 150 {
			t.Errorf("used_at after rejected updates: got %d, want 150", usedAt)
		}
	})

	t.Run("deleting a member cascades to its link codes", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertSecondMember(t, database, "household-1", "member-2")
		insertTelegramLinkCode(t, database, tokenHash(1), "member-2", 100, 200)

		if _, err := database.Exec(`DELETE FROM member WHERE id = ?`, "member-2"); err != nil {
			t.Fatalf("delete member: %v", err)
		}

		assertRowCount(t, database, "telegram_link_code", 0)
	})
}

func TestApplySchemaAddsTelegramTablesToExistingDatabase(t *testing.T) {
	legacySchema, err := os.ReadFile("testdata/schema_before_magic_link_lifecycle.sql")
	if err != nil {
		t.Fatalf("read legacy schema: %v", err)
	}
	database := openTestDatabase(t)
	if _, err := database.Exec(string(legacySchema)); err != nil {
		t.Fatalf("apply legacy schema: %v", err)
	}
	insertHousehold(t, database, "household-1", "member-1")

	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("upgrade schema: %v", err)
	}

	insertTelegramLinkCode(t, database, tokenHash(1), "member-1", 100, 200)
	insertTelegramIdentity(t, database, 123456789, "member-1")
	if err := execTelegramLinkAttempt(database, 123456789, 1, 100); err != nil {
		t.Fatalf("insert telegram link attempt: %v", err)
	}
}

func TestTelegramLinkAttemptSchema(t *testing.T) {
	t.Run("records failed attempts for a Telegram user who is not linked", func(t *testing.T) {
		database := newTestDatabase(t)

		if err := execTelegramLinkAttempt(database, 123456789, 1, 100); err != nil {
			t.Fatalf("insert link attempt: got %v, want nil", err)
		}
	})

	t.Run("rejects a second record for the same Telegram user", func(t *testing.T) {
		database := newTestDatabase(t)
		if err := execTelegramLinkAttempt(database, 123456789, 1, 100); err != nil {
			t.Fatalf("insert link attempt: %v", err)
		}

		if err := execTelegramLinkAttempt(database, 123456789, 2, 100); err == nil {
			t.Fatal("insert duplicate link attempt: got nil error, want error")
		}
	})

	t.Run("rejects Telegram user IDs that are not positive integers", func(t *testing.T) {
		database := newTestDatabase(t)

		for _, userID := range []any{nil, 0, -1, 1.5, "alice"} {
			if err := execTelegramLinkAttempt(database, userID, 1, 100); err == nil {
				t.Errorf("insert telegram_user_id=%v: got nil error, want error", userID)
			}
		}
	})

	t.Run("rejects failed-attempt counts that are not positive integers", func(t *testing.T) {
		database := newTestDatabase(t)

		for _, count := range []any{nil, 0, -1, 1.5, "many"} {
			if err := execTelegramLinkAttempt(database, 123456789, count, 100); err == nil {
				t.Errorf("insert failed_attempts=%v: got nil error, want error", count)
			}
		}
	})

	t.Run("rejects a window start that is not an integer", func(t *testing.T) {
		database := newTestDatabase(t)

		for _, windowStartedAt := range []any{nil, "never", 100.5} {
			if err := execTelegramLinkAttempt(database, 123456789, 1, windowStartedAt); err == nil {
				t.Errorf("insert window_started_at=%v: got nil error, want error", windowStartedAt)
			}
		}
	})
}

func execTelegramLinkAttempt(database *sql.DB, telegramUserID, failedAttempts, windowStartedAt any) error {
	_, err := database.Exec(
		`INSERT INTO telegram_link_attempt (telegram_user_id, failed_attempts, window_started_at) VALUES (?, ?, ?)`,
		telegramUserID, failedAttempts, windowStartedAt,
	)
	return err
}

func insertSecondMember(t *testing.T, database *sql.DB, householdID, memberID string) {
	t.Helper()

	if _, err := database.Exec(
		`INSERT INTO member (id, household_id, name) VALUES (?, ?, ?)`,
		memberID, householdID, "Second Member",
	); err != nil {
		t.Fatalf("insert member %s: %v", memberID, err)
	}
}

func assertRowCount(t *testing.T, database *sql.DB, table string, want int) {
	t.Helper()

	var got int
	if err := database.QueryRow(`SELECT count(*) FROM ` + table).Scan(&got); err != nil {
		t.Fatalf("count %s rows: %v", table, err)
	}
	if got != want {
		t.Errorf("%s rows: got %d, want %d", table, got, want)
	}
}

func insertTelegramIdentity(t *testing.T, database *sql.DB, telegramUserID int64, memberID string) {
	t.Helper()

	if err := execTelegramIdentity(database, telegramUserID, memberID, 100); err != nil {
		t.Fatalf("insert telegram identity: %v", err)
	}
}

func execTelegramIdentity(database *sql.DB, telegramUserID any, memberID string, linkedAt any) error {
	_, err := database.Exec(
		`INSERT INTO telegram_identity (telegram_user_id, member_id, linked_at) VALUES (?, ?, ?)`,
		telegramUserID, memberID, linkedAt,
	)
	return err
}

func insertTelegramLinkCode(t *testing.T, database *sql.DB, hash []byte, memberID string, createdAt, expiresAt int64) {
	t.Helper()

	if err := execTelegramLinkCode(database, hash, memberID, createdAt, expiresAt); err != nil {
		t.Fatalf("insert telegram link code: %v", err)
	}
}

func execTelegramLinkCode(database *sql.DB, hash any, memberID string, createdAt, expiresAt any) error {
	_, err := database.Exec(
		`INSERT INTO telegram_link_code (code_hash, member_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hash, memberID, createdAt, expiresAt,
	)
	return err
}

func TestMemberForeignKeyIndexes(t *testing.T) {
	database := newTestDatabase(t)

	for _, tc := range []struct{ index, table string }{
		{"magic_link_member", "magic_link"},
		{"web_session_member", "web_session"},
	} {
		var table, column string
		if err := database.QueryRow(
			`SELECT m.tbl_name, i.name
			FROM sqlite_master m, pragma_index_info(m.name) i
			WHERE m.type = 'index' AND m.name = ?`, tc.index,
		).Scan(&table, &column); err != nil {
			t.Fatalf("read index %s: %v", tc.index, err)
		}
		if table != tc.table || column != "member_id" {
			t.Fatalf("index %s is on %s(%s), want %s(member_id)", tc.index, table, column, tc.table)
		}

		var plan string
		rows, err := database.Query(`EXPLAIN QUERY PLAN DELETE FROM `+tc.table+` WHERE member_id = ?`, "member-1")
		if err != nil {
			t.Fatalf("explain delete from %s: %v", tc.table, err)
		}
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
		if !strings.Contains(plan, tc.index) {
			t.Fatalf("delete from %s does not use %s: %s", tc.table, tc.index, plan)
		}
	}
}

func TestModelProviderSchema(t *testing.T) {
	insert := func(database *sql.DB, householdID, apiKeyRef string) error {
		_, err := database.Exec(`
			INSERT INTO model_provider (household_id, base_url, model, api_key_ref)
			VALUES (?, ?, ?, ?)
		`, householdID, "https://api.openai.com/v1", "gpt-4o-mini", apiKeyRef)
		return err
	}

	t.Run("stores only a reference to the API key", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		for _, ref := range []string{"env:MODEL_PROVIDER_API_KEY", "file:/run/secrets/model-api-key"} {
			if _, err := database.Exec(`DELETE FROM model_provider`); err != nil {
				t.Fatalf("clear model providers: %v", err)
			}
			if err := insert(database, "household-1", ref); err != nil {
				t.Errorf("insert reference %q: %v", ref, err)
			}
		}
		for _, ref := range []string{"sk-proj-abc123", "env:", "file:relative/key", ""} {
			if err := insert(database, "household-1", ref); err == nil {
				t.Errorf("accepted %q as an API key reference", ref)
			}
		}
	})

	t.Run("rejects a household that does not exist", func(t *testing.T) {
		database := newTestDatabase(t)
		if err := insert(database, "household-1", "env:KEY"); err == nil {
			t.Fatal("accepted a model provider for a household that does not exist")
		}
	})

	t.Run("deleting a household deletes its model provider", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		if err := insert(database, "household-1", "env:KEY"); err != nil {
			t.Fatalf("insert model provider: %v", err)
		}
		if _, err := database.Exec(`DELETE FROM household WHERE id = ?`, "household-1"); err != nil {
			t.Fatalf("delete household: %v", err)
		}

		var remaining int
		if err := database.QueryRow(`SELECT count(*) FROM model_provider`).Scan(&remaining); err != nil {
			t.Fatalf("count model providers: %v", err)
		}
		if remaining != 0 {
			t.Fatalf("model providers remaining: got %d, want 0", remaining)
		}
	})
}

func TestRecipeSchema(t *testing.T) {
	t.Run("rejects a household that does not exist", func(t *testing.T) {
		database := newTestDatabase(t)
		_, err := database.Exec(`
			INSERT INTO recipe (id, household_id, title, portions, source_type)
			VALUES ('r1', 'no-such-household', 'Soup', 2, 'manual')
		`)
		if err == nil {
			t.Fatal("accepted a recipe for a household that does not exist")
		}
	})

	t.Run("enforces recipe and child table constraints", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")

		badRecipes := []struct {
			name  string
			query string
		}{
			{"blank title", `INSERT INTO recipe (id, household_id, title, portions, source_type) VALUES ('r1', 'household-1', '', 2, 'manual')`},
			{"zero portions", `INSERT INTO recipe (id, household_id, title, portions, source_type) VALUES ('r1', 'household-1', 'Soup', 0, 'manual')`},
			{"unknown source_type", `INSERT INTO recipe (id, household_id, title, portions, source_type) VALUES ('r1', 'household-1', 'Soup', 2, 'scanned')`},
			{"manual with source_url", `INSERT INTO recipe (id, household_id, title, portions, source_type, source_url) VALUES ('r1', 'household-1', 'Soup', 2, 'manual', 'https://example.com')`},
			{"imported without source_url", `INSERT INTO recipe (id, household_id, title, portions, source_type) VALUES ('r1', 'household-1', 'Soup', 2, 'imported')`},
			{"generated without model", `INSERT INTO recipe (id, household_id, title, portions, source_type, source_generated_at) VALUES ('r1', 'household-1', 'Soup', 2, 'generated', '2026-12-15T00:00:00Z')`},
		}
		for _, tc := range badRecipes {
			if _, err := database.Exec(tc.query); err == nil {
				t.Errorf("%s: expected error, got nil", tc.name)
			}
		}

		if _, err := database.Exec(`
			INSERT INTO recipe (id, household_id, title, portions, source_type)
			VALUES ('r1', 'household-1', 'Soup', 2, 'manual')
		`); err != nil {
			t.Fatalf("insert valid recipe: %v", err)
		}

		badChildren := []struct {
			name  string
			query string
		}{
			{"ingredient zero quantity", `INSERT INTO recipe_ingredient (recipe_id, position, name, quantity) VALUES ('r1', 0, 'salt', 0)`},
			{"ingredient blank name", `INSERT INTO recipe_ingredient (recipe_id, position, name, quantity) VALUES ('r1', 0, '', 1)`},
			{"instruction blank step", `INSERT INTO recipe_instruction (recipe_id, position, step) VALUES ('r1', 0, '')`},
			{"tag unknown kind", `INSERT INTO recipe_tag (recipe_id, kind, value) VALUES ('r1', 'other', 'vegan')`},
			{"tag blank value", `INSERT INTO recipe_tag (recipe_id, kind, value) VALUES ('r1', 'satisfies', '')`},
		}
		for _, tc := range badChildren {
			if _, err := database.Exec(tc.query); err == nil {
				t.Errorf("%s: expected error, got nil", tc.name)
			}
		}
	})

	t.Run("deleting a household cascades to recipe and child tables", func(t *testing.T) {
		database := newTestDatabase(t)
		insertHousehold(t, database, "household-1", "member-1")
		insertHousehold(t, database, "household-2", "member-2")

		for _, pair := range [][2]string{{"r1", "household-1"}, {"r2", "household-2"}} {
			if _, err := database.Exec(`
				INSERT INTO recipe (id, household_id, title, portions, source_type)
				VALUES (?, ?, 'Soup', 2, 'manual')
			`, pair[0], pair[1]); err != nil {
				t.Fatalf("insert recipe %s: %v", pair[0], err)
			}
			if _, err := database.Exec(`
				INSERT INTO recipe_ingredient (recipe_id, position, name, quantity, unit)
				VALUES (?, 0, 'carrot', 2, '')
			`, pair[0]); err != nil {
				t.Fatalf("insert ingredient %s: %v", pair[0], err)
			}
			if _, err := database.Exec(`
				INSERT INTO recipe_instruction (recipe_id, position, step)
				VALUES (?, 0, 'Boil carrots.')
			`, pair[0]); err != nil {
				t.Fatalf("insert instruction %s: %v", pair[0], err)
			}
			if _, err := database.Exec(`
				INSERT INTO recipe_tag (recipe_id, kind, value)
				VALUES (?, 'satisfies', 'vegetarian')
			`, pair[0]); err != nil {
				t.Fatalf("insert tag %s: %v", pair[0], err)
			}
		}

		if _, err := database.Exec(`DELETE FROM household WHERE id = 'household-1'`); err != nil {
			t.Fatalf("delete household-1: %v", err)
		}

		for _, table := range []string{"recipe", "recipe_ingredient", "recipe_instruction", "recipe_tag"} {
			var remaining int
			if err := database.QueryRow(`SELECT count(*) FROM ` + table).Scan(&remaining); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			if remaining != 1 {
				t.Errorf("%s remaining rows: got %d, want 1", table, remaining)
			}
		}
	})
}

func TestApplySchemaUpgradesLegacyModelProviderTable(t *testing.T) {
	ctx := context.Background()
	database, err := sql.Open("sqlite", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	// Create a legacy model_provider table without the provider column.
	if _, err := database.ExecContext(ctx, `
		CREATE TABLE household (
			id TEXT PRIMARY KEY CHECK (id <> ''),
			name TEXT NOT NULL,
			timezone TEXT NOT NULL,
			created_by_member_id TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE model_provider (
			household_id TEXT NOT NULL PRIMARY KEY CHECK (household_id <> ''),
			base_url     TEXT NOT NULL CHECK (base_url = trim(base_url) AND base_url <> ''),
			model        TEXT NOT NULL CHECK (model = trim(model) AND model <> ''),
			api_key_ref  TEXT NOT NULL CHECK (api_key_ref GLOB 'env:?*' OR api_key_ref GLOB 'file:/?*'),
			updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
			FOREIGN KEY (household_id) REFERENCES household (id) ON DELETE CASCADE
		) WITHOUT ROWID;
		INSERT INTO household (id, name, timezone, created_by_member_id)
		VALUES ('hh-1', 'Legacy', 'UTC', 'm-1');
		INSERT INTO model_provider (household_id, base_url, model, api_key_ref)
		VALUES ('hh-1', 'https://api.openai.com/v1', 'gpt-4o-mini', 'env:OPENAI_API_KEY');
	`); err != nil {
		t.Fatalf("seed legacy tables: %v", err)
	}

	if err := mealdb.ApplySchema(ctx, database); err != nil {
		t.Fatalf("ApplySchema on legacy db: %v", err)
	}

	// Reapplying must be idempotent.
	if err := mealdb.ApplySchema(ctx, database); err != nil {
		t.Fatalf("reapply ApplySchema: %v", err)
	}

	var provider string
	if err := database.QueryRowContext(ctx, `SELECT provider FROM model_provider WHERE household_id = 'hh-1'`).Scan(&provider); err != nil {
		t.Fatalf("query upgraded provider column: %v", err)
	}
	if provider != "" {
		t.Fatalf("legacy row provider: got %q, want empty string", provider)
	}

	// CHECK constraint allows valid provider values and rejects invalid ones.
	if _, err := database.ExecContext(ctx, `UPDATE model_provider SET provider = 'anthropic' WHERE household_id = 'hh-1'`); err != nil {
		t.Fatalf("update to valid provider failed: %v", err)
	}
	if _, err := database.ExecContext(ctx, `UPDATE model_provider SET provider = 'invalid' WHERE household_id = 'hh-1'`); err == nil {
		t.Fatal("expected CHECK constraint error for invalid provider value")
	}
}

func TestApplySchemaUpgradesModelProviderOptionalAPIKeyRef(t *testing.T) {
	ctx := context.Background()
	database, err := sql.Open("sqlite", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	// Create a pre-migration model_provider table that has the provider column
	// but still requires api_key_ref to match env:* or file:/*.
	if _, err := database.ExecContext(ctx, `
		CREATE TABLE household (
			id TEXT PRIMARY KEY CHECK (id <> ''),
			name TEXT NOT NULL,
			timezone TEXT NOT NULL,
			created_by_member_id TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE model_provider (
			household_id TEXT NOT NULL PRIMARY KEY CHECK (household_id <> ''),
			provider     TEXT NOT NULL DEFAULT '' CHECK (provider IN ('', 'openai', 'openrouter', 'anthropic', 'custom')),
			base_url     TEXT NOT NULL CHECK (base_url = trim(base_url) AND base_url <> ''),
			model        TEXT NOT NULL CHECK (model = trim(model) AND model <> ''),
			api_key_ref  TEXT NOT NULL CHECK (api_key_ref GLOB 'env:?*' OR api_key_ref GLOB 'file:/?*'),
			updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
			FOREIGN KEY (household_id) REFERENCES household (id) ON DELETE CASCADE
		) WITHOUT ROWID;
		INSERT INTO household (id, name, timezone, created_by_member_id)
		VALUES ('hh-1', 'Existing', 'UTC', 'm-1'), ('hh-2', 'Local', 'UTC', 'm-2');
		INSERT INTO model_provider (household_id, provider, base_url, model, api_key_ref)
		VALUES ('hh-1', 'openai', 'https://api.openai.com/v1', 'gpt-4o-mini', 'env:OPENAI_API_KEY');
	`); err != nil {
		t.Fatalf("seed pre-migration tables: %v", err)
	}

	if err := mealdb.ApplySchema(ctx, database); err != nil {
		t.Fatalf("ApplySchema on pre-migration db: %v", err)
	}
	// Reapplying must be idempotent.
	if err := mealdb.ApplySchema(ctx, database); err != nil {
		t.Fatalf("reapply ApplySchema: %v", err)
	}

	// Existing row is preserved.
	var provider, baseURL, model, keyRef string
	if err := database.QueryRowContext(ctx, `
		SELECT provider, base_url, model, api_key_ref FROM model_provider WHERE household_id = 'hh-1'
	`).Scan(&provider, &baseURL, &model, &keyRef); err != nil {
		t.Fatalf("query preserved row: %v", err)
	}
	if provider != "openai" || baseURL != "https://api.openai.com/v1" || model != "gpt-4o-mini" || keyRef != "env:OPENAI_API_KEY" {
		t.Fatalf("preserved row = (%q, %q, %q, %q)", provider, baseURL, model, keyRef)
	}

	// Custom provider with blank api_key_ref is now allowed.
	if _, err := database.ExecContext(ctx, `
		INSERT INTO model_provider (household_id, provider, base_url, model, api_key_ref)
		VALUES ('hh-2', 'custom', 'http://localhost:8080/v1', 'chat', '')
	`); err != nil {
		t.Fatalf("insert custom provider with blank api_key_ref: %v", err)
	}

	// Non-custom provider with blank api_key_ref is still rejected.
	if _, err := database.ExecContext(ctx, `
		UPDATE model_provider SET api_key_ref = '' WHERE household_id = 'hh-1'
	`); err == nil {
		t.Fatal("expected CHECK constraint error for openai provider with blank api_key_ref")
	}

	// Custom provider with raw secret (not env:/file:) is still rejected.
	if _, err := database.ExecContext(ctx, `
		UPDATE model_provider SET api_key_ref = 'sk-raw-secret' WHERE household_id = 'hh-2'
	`); err == nil {
		t.Fatal("expected CHECK constraint error for custom provider with raw secret")
	}
}

func TestApplySchemaUpgradesChatAndShoppingListTables(t *testing.T) {
	// The fixture is the schema as released before chat history, shopping lists, and confirmed
	// plans were stored, so existing databases must gain those tables when the schema is
	// reapplied, and their existing data must survive.
	legacySchema, err := os.ReadFile("testdata/schema_before_chat_and_shopping_list.sql")
	if err != nil {
		t.Fatalf("read legacy schema: %v", err)
	}
	database := openTestDatabase(t)
	if _, err := database.Exec(string(legacySchema)); err != nil {
		t.Fatalf("apply legacy schema: %v", err)
	}
	if _, err := database.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatalf("enable foreign keys: %v", err)
	}
	insertHousehold(t, database, "household-1", "member-1")
	insertHousehold(t, database, "household-2", "member-2")

	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("upgrade schema: %v", err)
	}

	for _, hh := range []struct{ household, member string }{{"household-1", "member-1"}, {"household-2", "member-2"}} {
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO web_chat_message (id, household_id, member_id, role, content, created_at) VALUES (?, ?, ?, 'user', 'add milk', '2026-04-20T10:00:00.123456789Z')`,
				[]any{"msg-" + hh.household, hh.household, hh.member}},
			{`INSERT INTO web_chat_message (id, household_id, member_id, role, content, created_at) VALUES (?, ?, NULL, 'assistant', 'Added', '2026-04-20T10:00:00.2Z')`,
				[]any{"reply-" + hh.household, hh.household}},
			{`INSERT INTO shopping_list (id, household_id, week, status) VALUES (?, ?, '2026-04-20', 'open')`,
				[]any{"list-" + hh.household, hh.household}},
			{`INSERT INTO shopping_list_item (list_id, position, id, name, quantity, unit, checked, origin) VALUES (?, 0, ?, 'milk', 2.5, 'L', 1, 'manual')`,
				[]any{"list-" + hh.household, "item-" + hh.household}},
			{`INSERT INTO confirmed_plan (household_id, fingerprint) VALUES (?, 'abc')`,
				[]any{hh.household}},
		} {
			if _, err := database.Exec(statement.sql, statement.args...); err != nil {
				t.Fatalf("%s: %v", statement.sql, err)
			}
		}
	}

	// Reapplying the upgraded schema keeps the new rows.
	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("reapply schema: %v", err)
	}
	countRows := func(table, household string) int {
		t.Helper()
		query := `SELECT count(*) FROM ` + table + ` WHERE household_id = ?`
		if table == "shopping_list_item" {
			query = `SELECT count(*) FROM shopping_list_item i JOIN shopping_list l ON l.id = i.list_id WHERE l.household_id = ?`
		}
		var n int
		if err := database.QueryRow(query, household).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}
	want := map[string]int{"web_chat_message": 2, "shopping_list": 1, "shopping_list_item": 1, "confirmed_plan": 1}
	for table, n := range want {
		if got := countRows(table, "household-1"); got != n {
			t.Errorf("%s rows after reapply: got %d, want %d", table, got, n)
		}
	}

	if _, err := database.Exec(`DELETE FROM household WHERE id = 'household-1'`); err != nil {
		t.Fatalf("delete household: %v", err)
	}
	for table, n := range want {
		if got := countRows(table, "household-1"); got != 0 {
			t.Errorf("%s rows for deleted household: got %d, want 0", table, got)
		}
		if got := countRows(table, "household-2"); got != n {
			t.Errorf("%s rows for other household: got %d, want %d", table, got, n)
		}
	}
	var orphanItems int
	if err := database.QueryRow(`SELECT count(*) FROM shopping_list_item WHERE list_id = 'list-household-1'`).Scan(&orphanItems); err != nil {
		t.Fatalf("count orphan items: %v", err)
	}
	if orphanItems != 0 {
		t.Errorf("items of deleted list: got %d, want 0", orphanItems)
	}
}

func TestShoppingListSchema(t *testing.T) {
	database := newTestDatabase(t)
	if _, err := database.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatalf("enable foreign keys: %v", err)
	}
	insertHousehold(t, database, "household-1", "member-1")
	if _, err := database.Exec(`INSERT INTO shopping_list (id, household_id, week, status) VALUES ('list-1', 'household-1', '2026-04-20', 'open')`); err != nil {
		t.Fatalf("insert list: %v", err)
	}

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"second open list for a household", `INSERT INTO shopping_list (id, household_id, week, status) VALUES ('list-2', 'household-1', '2026-04-27', 'open')`},
		{"list for an unknown household", `INSERT INTO shopping_list (id, household_id, week, status) VALUES ('list-3', 'nobody', '2026-04-20', 'open')`},
		{"week that is not a date", `INSERT INTO shopping_list (id, household_id, week, status) VALUES ('list-4', 'household-1', '2026-02-30', 'archived')`},
		{"unknown status", `INSERT INTO shopping_list (id, household_id, week, status) VALUES ('list-5', 'household-1', '2026-05-04', 'done')`},
		{"non-positive quantity", `INSERT INTO shopping_list_item (list_id, position, id, name, quantity, checked, origin) VALUES ('list-1', 0, 'i1', 'milk', 0, 0, 'manual')`},
		{"blank name", `INSERT INTO shopping_list_item (list_id, position, id, name, quantity, checked, origin) VALUES ('list-1', 0, 'i2', '', 1, 0, 'manual')`},
		{"checked not a boolean", `INSERT INTO shopping_list_item (list_id, position, id, name, quantity, checked, origin) VALUES ('list-1', 0, 'i3', 'milk', 1, 2, 'manual')`},
		{"unknown origin", `INSERT INTO shopping_list_item (list_id, position, id, name, quantity, checked, origin) VALUES ('list-1', 0, 'i4', 'milk', 1, 0, 'magic')`},
		{"item on an unknown list", `INSERT INTO shopping_list_item (list_id, position, id, name, quantity, checked, origin) VALUES ('nope', 0, 'i5', 'milk', 1, 0, 'manual')`},
		{"chat message with unknown role", `INSERT INTO web_chat_message (id, household_id, role, content, created_at) VALUES ('m1', 'household-1', 'system', 'x', '2026-04-20T10:00:00Z')`},
		{"chat message for an unknown household", `INSERT INTO web_chat_message (id, household_id, role, content, created_at) VALUES ('m2', 'nobody', 'user', 'x', '2026-04-20T10:00:00Z')`},
	} {
		if _, err := database.Exec(tc.sql); err == nil {
			t.Errorf("%s: got nil error, want error", tc.name)
		}
	}

	// A second, archived list for the same household is allowed.
	if _, err := database.Exec(`INSERT INTO shopping_list (id, household_id, week, status) VALUES ('list-old', 'household-1', '2026-04-13', 'archived')`); err != nil {
		t.Errorf("insert archived list: %v", err)
	}
}

func TestApplySchemaAddsModelProviderTimeoutSeconds(t *testing.T) {
	ctx := context.Background()
	database, err := sql.Open("sqlite", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	// The model_provider table as it was before timeout_seconds existed.
	if _, err := database.ExecContext(ctx, `
		CREATE TABLE household (
			id TEXT PRIMARY KEY CHECK (id <> ''),
			name TEXT NOT NULL,
			timezone TEXT NOT NULL,
			created_by_member_id TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE model_provider (
			household_id TEXT NOT NULL PRIMARY KEY CHECK (household_id <> ''),
			provider     TEXT NOT NULL DEFAULT '' CHECK (provider IN ('', 'openai', 'openrouter', 'anthropic', 'custom')),
			base_url     TEXT NOT NULL CHECK (base_url = trim(base_url) AND base_url <> ''),
			model        TEXT NOT NULL CHECK (model = trim(model) AND model <> ''),
			api_key_ref  TEXT NOT NULL DEFAULT '',
			updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
			CHECK (
				api_key_ref GLOB 'env:?*'
				OR api_key_ref GLOB 'file:/?*'
				OR (provider = 'custom' AND api_key_ref = '')
			),
			FOREIGN KEY (household_id) REFERENCES household (id) ON DELETE CASCADE
		) WITHOUT ROWID;
		INSERT INTO household (id, name, timezone, created_by_member_id) VALUES ('hh-1', 'Local', 'UTC', 'm-1');
		INSERT INTO model_provider (household_id, provider, base_url, model, api_key_ref)
		VALUES ('hh-1', 'custom', 'http://localhost:8080/v1', 'chat', '');
	`); err != nil {
		t.Fatalf("seed pre-migration tables: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := mealdb.ApplySchema(ctx, database); err != nil {
			t.Fatalf("ApplySchema run %d: %v", i+1, err)
		}
	}

	var timeout int
	var model string
	if err := database.QueryRowContext(ctx, `SELECT model, timeout_seconds FROM model_provider WHERE household_id = 'hh-1'`).Scan(&model, &timeout); err != nil {
		t.Fatalf("query upgraded row: %v", err)
	}
	if model != "chat" || timeout != 0 {
		t.Fatalf("upgraded row = (model %q, timeout_seconds %d), want (chat, 0)", model, timeout)
	}
	if _, err := database.ExecContext(ctx, `UPDATE model_provider SET timeout_seconds = 180 WHERE household_id = 'hh-1'`); err != nil {
		t.Fatalf("set timeout_seconds = 180: %v", err)
	}
	if _, err := database.ExecContext(ctx, `UPDATE model_provider SET timeout_seconds = -1 WHERE household_id = 'hh-1'`); err == nil {
		t.Fatal("accepted a negative timeout_seconds")
	}
}
