package household_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
)

func TestDeleteHousehold(t *testing.T) {
	t.Run("cascades across all data types and leaves other households untouched", func(t *testing.T) {
		ctx := context.Background()
		database := newTestDatabase(t)
		service := household.NewService(database)

		type seededHousehold struct {
			created        household.Household
			secondMember   household.Member
			telegramUserID int64
			email          string
		}

		seed := func(name, creator, second, email string, telegramUserID int64, night string) seededHousehold {
			t.Helper()

			created, err := service.CreateHousehold(ctx, name, "Australia/Sydney", creator)
			if err != nil {
				t.Fatalf("create household %q: %v", name, err)
			}
			member2, err := service.AddMember(ctx, created.ID, second)
			if err != nil {
				t.Fatalf("add member %q: %v", second, err)
			}
			if _, err := service.AddPreference(
				ctx, created.ID, "", sql.NullInt16{}, "peanuts", household.Allergy, household.Hard,
			); err != nil {
				t.Fatalf("add household preference: %v", err)
			}
			if _, err := service.AddPreference(
				ctx, created.ID, member2.ID, sql.NullInt16{Int16: 4, Valid: true}, "thai", household.Cuisine, household.Soft,
			); err != nil {
				t.Fatalf("add member preference: %v", err)
			}
			if _, err := service.AddStaple(ctx, created.ID, "olive oil"); err != nil {
				t.Fatalf("add staple: %v", err)
			}
			if err := service.RecordAwayNights(ctx, created.ID, member2.ID, night); err != nil {
				t.Fatalf("record away night: %v", err)
			}
			if err := service.SaveDraftDinners(ctx, created.ID, household.DraftDinner{
				Night:       night,
				Title:       "Roast Chicken",
				Description: "Lemon and herbs",
			}); err != nil {
				t.Fatalf("save draft dinner: %v", err)
			}
			if _, err := database.ExecContext(ctx, `
				INSERT INTO model_provider (household_id, base_url, model, api_key_ref)
				VALUES (?, 'https://api.example.com/v1', 'gpt-4o', 'env:OPENAI_API_KEY')
			`, created.ID); err != nil {
				t.Fatalf("insert model_provider: %v", err)
			}
			if _, err := database.ExecContext(ctx, `
				INSERT INTO web_identity (email, member_id) VALUES (?, ?)
			`, email, created.CreatorID); err != nil {
				t.Fatalf("insert web_identity: %v", err)
			}
			magicHash := sha256.Sum256([]byte("magic-" + created.ID))
			if _, err := database.ExecContext(ctx, `
				INSERT INTO magic_link (token_hash, member_id, created_at, expires_at)
				VALUES (?, ?, 1000, 2000)
			`, magicHash[:], created.CreatorID); err != nil {
				t.Fatalf("insert magic_link: %v", err)
			}
			sessionHash := sha256.Sum256([]byte("session-" + created.ID))
			if _, err := database.ExecContext(ctx, `
				INSERT INTO web_session (token_hash, member_id, created_at, expires_at)
				VALUES (?, ?, 1000, 2000)
			`, sessionHash[:], created.CreatorID); err != nil {
				t.Fatalf("insert web_session: %v", err)
			}
			if _, err := database.ExecContext(ctx, `
				INSERT INTO telegram_identity (telegram_user_id, member_id, linked_at)
				VALUES (?, ?, 1000)
			`, telegramUserID, member2.ID); err != nil {
				t.Fatalf("insert telegram_identity: %v", err)
			}
			codeHash := sha256.Sum256([]byte("tgcode-" + created.ID))
			if _, err := database.ExecContext(ctx, `
				INSERT INTO telegram_link_code (code_hash, member_id, created_at, expires_at)
				VALUES (?, ?, 1000, 2000)
			`, codeHash[:], member2.ID); err != nil {
				t.Fatalf("insert telegram_link_code: %v", err)
			}
			if _, err := database.ExecContext(ctx, `
				INSERT INTO telegram_link_attempt (telegram_user_id, failed_attempts, window_started_at)
				VALUES (?, 2, 1000)
			`, telegramUserID); err != nil {
				t.Fatalf("insert telegram_link_attempt: %v", err)
			}

			return seededHousehold{
				created:        created,
				secondMember:   member2,
				telegramUserID: telegramUserID,
				email:          email,
			}
		}

		target := seed("Target Home", "Alice", "Bob", "alice@example.com", 1001, "2026-12-15")
		other := seed("Other Home", "Carol", "Dave", "carol@example.com", 2002, "2026-12-16")

		const unlinkedTelegramUserID int64 = 9999
		if _, err := database.ExecContext(ctx, `
			INSERT INTO telegram_link_attempt (telegram_user_id, failed_attempts, window_started_at)
			VALUES (?, 1, 1000)
		`, unlinkedTelegramUserID); err != nil {
			t.Fatalf("insert unlinked telegram_link_attempt: %v", err)
		}

		if err := service.DeleteHousehold(ctx, target.created.ID); err != nil {
			t.Fatalf("DeleteHousehold: %v", err)
		}

		expectedCounts := map[string]int{
			"household":             1,
			"member":                2,
			"preference":            2,
			"staple":                1,
			"away_night":            1,
			"draft_dinner":          1,
			"model_provider":        1,
			"web_identity":          1,
			"magic_link":            1,
			"web_session":           1,
			"telegram_identity":     1,
			"telegram_link_code":    1,
			"telegram_link_attempt": 2, // other's linked user + unlinked user
		}
		for table, want := range expectedCounts {
			var got int
			if err := database.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&got); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			if got != want {
				t.Errorf("table %s row count: got %d, want %d", table, got, want)
			}
		}

		// Verify the remaining telegram_link_attempt rows are other's and the unlinked user's, not target's.
		var targetAttemptCount int
		if err := database.QueryRowContext(ctx,
			`SELECT count(*) FROM telegram_link_attempt WHERE telegram_user_id = ?`,
			target.telegramUserID,
		).Scan(&targetAttemptCount); err != nil {
			t.Fatalf("check target telegram_link_attempt: %v", err)
		}
		if targetAttemptCount != 0 {
			t.Errorf("target telegram_link_attempt rows: got %d, want 0", targetAttemptCount)
		}

		// Verify the other household's data is intact through the service API.
		members, err := service.ListMembers(ctx, other.created.ID)
		if err != nil {
			t.Fatalf("ListMembers(other): %v", err)
		}
		if len(members) != 2 {
			t.Errorf("other members: got %d, want 2", len(members))
		}
		prefs, err := service.ListPreferences(ctx, other.created.ID, "", household.PreferenceFilter{})
		if err != nil {
			t.Fatalf("ListPreferences(other household): %v", err)
		}
		if len(prefs) != 1 {
			t.Errorf("other household preferences: got %d, want 1", len(prefs))
		}
		memberPrefs, err := service.ListPreferences(ctx, other.created.ID, other.secondMember.ID, household.PreferenceFilter{})
		if err != nil {
			t.Fatalf("ListPreferences(other member): %v", err)
		}
		if len(memberPrefs) != 2 {
			t.Errorf("other member preferences: got %d, want 2", len(memberPrefs))
		}
		staples, err := service.ListStaples(ctx, other.created.ID)
		if err != nil {
			t.Fatalf("ListStaples(other): %v", err)
		}
		if len(staples) != 1 {
			t.Errorf("other staples: got %d, want 1", len(staples))
		}
		awayNights, err := service.ListAwayNights(ctx, other.created.ID, "2026-12-01", "2026-12-31")
		if err != nil {
			t.Fatalf("ListAwayNights(other): %v", err)
		}
		if len(awayNights) != 1 {
			t.Errorf("other away nights: got %d, want 1", len(awayNights))
		}
		dinners, err := service.DraftDinners(ctx, other.created.ID)
		if err != nil {
			t.Fatalf("DraftDinners(other): %v", err)
		}
		if len(dinners) != 1 {
			t.Errorf("other draft dinners: got %d, want 1", len(dinners))
		}
	})

	t.Run("returns ErrHouseholdNotFound for unknown, empty, or already-deleted household", func(t *testing.T) {
		ctx := context.Background()
		database := newTestDatabase(t)
		service := household.NewService(database)

		if err := service.DeleteHousehold(ctx, "does-not-exist"); !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Errorf("unknown household: got %v, want ErrHouseholdNotFound", err)
		}
		if err := service.DeleteHousehold(ctx, ""); !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Errorf("empty household ID: got %v, want ErrHouseholdNotFound", err)
		}

		created, err := service.CreateHousehold(ctx, "Temporary", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("CreateHousehold: %v", err)
		}
		if err := service.DeleteHousehold(ctx, created.ID); err != nil {
			t.Fatalf("first DeleteHousehold: %v", err)
		}
		if err := service.DeleteHousehold(ctx, created.ID); !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Errorf("second DeleteHousehold: got %v, want ErrHouseholdNotFound", err)
		}
	})
}
