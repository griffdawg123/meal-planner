package household_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/griffdawg123/meal-planner/household"
)

func TestExportHousehold(t *testing.T) {
	t.Run("exports all household data types, isolates other households, and excludes secrets", func(t *testing.T) {
		ctx := context.Background()
		database := newTestDatabase(t)
		service := household.NewService(database)

		// Seed target household with every currently implemented data type.
		target, err := service.CreateHousehold(ctx, "Home", "Australia/Sydney", "Alice")
		if err != nil {
			t.Fatalf("create target household: %v", err)
		}
		bob, err := service.AddMember(ctx, target.ID, "Bob")
		if err != nil {
			t.Fatalf("add member Bob: %v", err)
		}
		hardPref, err := service.AddPreference(
			ctx, target.ID, "", sql.NullInt16{}, "peanuts", household.Allergy, household.Hard,
		)
		if err != nil {
			t.Fatalf("add hard preference: %v", err)
		}
		softPref, err := service.AddPreference(
			ctx, target.ID, bob.ID, sql.NullInt16{Int16: 4, Valid: true}, "thai", household.Cuisine, household.Soft,
		)
		if err != nil {
			t.Fatalf("add soft preference: %v", err)
		}
		staple1, err := service.AddStaple(ctx, target.ID, "olive oil")
		if err != nil {
			t.Fatalf("add staple olive oil: %v", err)
		}
		staple2, err := service.AddStaple(ctx, target.ID, "kosher salt")
		if err != nil {
			t.Fatalf("add staple kosher salt: %v", err)
		}
		if err := service.RecordAwayNights(ctx, target.ID, bob.ID, "2026-04-15", "2026-04-17"); err != nil {
			t.Fatalf("record away nights: %v", err)
		}
		if err := service.SaveDraftDinners(ctx, target.ID,
			household.DraftDinner{Night: "2026-04-14", Title: "Roast Chicken", Description: "Lemon and thyme"},
			household.DraftDinner{Night: "2026-04-15", Title: "Pad Thai", Description: "Tofu and lime"},
		); err != nil {
			t.Fatalf("save draft dinners: %v", err)
		}

		// Seed sensitive / credential / auth records for the target household that must never be exported.
		const (
			secretKeyRef   = "env:SUPER_SECRET_OPENAI_KEY"
			secretBaseURL  = "https://private-llm.internal.example/v1"
			secretModel    = "private-model-v9"
			secretEmail    = "alice-private@example.com"
			telegramUserID = int64(987654321)
		)
		if _, err := database.ExecContext(ctx, `
			INSERT INTO model_provider (household_id, base_url, model, api_key_ref)
			VALUES (?, ?, ?, ?)
		`, target.ID, secretBaseURL, secretModel, secretKeyRef); err != nil {
			t.Fatalf("insert model_provider: %v", err)
		}
		if _, err := database.ExecContext(ctx, `
			INSERT INTO web_identity (email, member_id) VALUES (?, ?)
		`, secretEmail, target.CreatorID); err != nil {
			t.Fatalf("insert web_identity: %v", err)
		}
		magicHash := sha256.Sum256([]byte("magic-secret-token"))
		if _, err := database.ExecContext(ctx, `
			INSERT INTO magic_link (token_hash, member_id, created_at, expires_at)
			VALUES (?, ?, 1000, 2000)
		`, magicHash[:], target.CreatorID); err != nil {
			t.Fatalf("insert magic_link: %v", err)
		}
		sessionHash := sha256.Sum256([]byte("session-secret-token"))
		if _, err := database.ExecContext(ctx, `
			INSERT INTO web_session (token_hash, member_id, created_at, expires_at)
			VALUES (?, ?, 1000, 2000)
		`, sessionHash[:], target.CreatorID); err != nil {
			t.Fatalf("insert web_session: %v", err)
		}
		if _, err := database.ExecContext(ctx, `
			INSERT INTO telegram_identity (telegram_user_id, member_id, linked_at)
			VALUES (?, ?, 1000)
		`, telegramUserID, bob.ID); err != nil {
			t.Fatalf("insert telegram_identity: %v", err)
		}
		codeHash := sha256.Sum256([]byte("tg-link-secret-code"))
		if _, err := database.ExecContext(ctx, `
			INSERT INTO telegram_link_code (code_hash, member_id, created_at, expires_at)
			VALUES (?, ?, 1000, 2000)
		`, codeHash[:], bob.ID); err != nil {
			t.Fatalf("insert telegram_link_code: %v", err)
		}
		if _, err := database.ExecContext(ctx, `
			INSERT INTO telegram_link_attempt (telegram_user_id, failed_attempts, window_started_at)
			VALUES (?, 3, 1000)
		`, telegramUserID); err != nil {
			t.Fatalf("insert telegram_link_attempt: %v", err)
		}

		// Seed a second household to verify strict cross-household isolation.
		other, err := service.CreateHousehold(ctx, "Neighbors", "America/New_York", "Mallory")
		if err != nil {
			t.Fatalf("create other household: %v", err)
		}
		if _, err := service.AddPreference(
			ctx, other.ID, "", sql.NullInt16{}, "shellfish", household.Allergy, household.Hard,
		); err != nil {
			t.Fatalf("add other preference: %v", err)
		}
		if _, err := service.AddStaple(ctx, other.ID, "fish sauce"); err != nil {
			t.Fatalf("add other staple: %v", err)
		}
		if err := service.RecordAwayNights(ctx, other.ID, other.CreatorID, "2026-04-20"); err != nil {
			t.Fatalf("record other away night: %v", err)
		}
		if err := service.SaveDraftDinners(ctx, other.ID, household.DraftDinner{
			Night: "2026-04-20", Title: "Secret Neighbor Stew", Description: "Must not leak",
		}); err != nil {
			t.Fatalf("save other draft dinner: %v", err)
		}

		rawJSON, err := service.ExportHouseholdJSON(ctx, target.ID)
		if err != nil {
			t.Fatalf("ExportHouseholdJSON: %v", err)
		}

		var got household.Export
		if err := json.Unmarshal(rawJSON, &got); err != nil {
			t.Fatalf("unmarshal export JSON: %v", err)
		}

		if got.Version != household.ExportFormatVersion {
			t.Fatalf("version = %d, want %d", got.Version, household.ExportFormatVersion)
		}
		if _, err := time.Parse(time.RFC3339Nano, got.ExportedAt); err != nil {
			t.Fatalf("exported_at %q is not valid RFC3339Nano: %v", got.ExportedAt, err)
		}

		// Verify household metadata.
		if got.Household.ID != target.ID || got.Household.Name != "Home" ||
			got.Household.Timezone != "Australia/Sydney" || got.Household.CreatedByMemberID != target.CreatorID {
			t.Fatalf("unexpected household metadata: %+v", got.Household)
		}
		if got.Household.CreatedAt == "" {
			t.Fatal("expected household created_at to be populated")
		}

		// Verify members.
		if len(got.Members) != 2 {
			t.Fatalf("members count = %d, want 2: %+v", len(got.Members), got.Members)
		}
		membersByID := make(map[string]household.ExportedMember, len(got.Members))
		for _, m := range got.Members {
			membersByID[m.ID] = m
		}
		if membersByID[target.CreatorID].Name != "Alice" || membersByID[bob.ID].Name != "Bob" {
			t.Fatalf("unexpected members: %+v", got.Members)
		}

		// Verify preferences.
		if len(got.Preferences) != 2 {
			t.Fatalf("preferences count = %d, want 2: %+v", len(got.Preferences), got.Preferences)
		}
		prefsByID := make(map[string]household.ExportedPreference, len(got.Preferences))
		for _, p := range got.Preferences {
			prefsByID[p.ID] = p
		}
		gotHard := prefsByID[hardPref.ID]
		if gotHard.ID != hardPref.ID || gotHard.MemberID != "" ||
			gotHard.Kind != household.Hard || gotHard.Category != household.Allergy ||
			gotHard.Value != "peanuts" || gotHard.Strength != nil {
			t.Fatalf("unexpected hard preference: %+v", gotHard)
		}
		gotSoft := prefsByID[softPref.ID]
		if gotSoft.ID != softPref.ID || gotSoft.MemberID != bob.ID ||
			gotSoft.Kind != household.Soft || gotSoft.Category != household.Cuisine ||
			gotSoft.Value != "thai" || gotSoft.Strength == nil || *gotSoft.Strength != 4 {
			t.Fatalf("unexpected soft preference: %+v", gotSoft)
		}

		// Verify staples.
		if len(got.Staples) != 2 {
			t.Fatalf("staples count = %d, want 2: %+v", len(got.Staples), got.Staples)
		}
		staplesByID := make(map[string]household.ExportedStaple, len(got.Staples))
		for _, st := range got.Staples {
			staplesByID[st.ID] = st
		}
		if staplesByID[staple1.ID].Name != "olive oil" || staplesByID[staple2.ID].Name != "kosher salt" {
			t.Fatalf("unexpected staples: %+v", got.Staples)
		}

		// Verify away nights.
		if len(got.AwayNights) != 2 {
			t.Fatalf("away_nights count = %d, want 2: %+v", len(got.AwayNights), got.AwayNights)
		}
		if got.AwayNights[0].MemberID != bob.ID || got.AwayNights[0].Night != "2026-04-15" ||
			got.AwayNights[1].MemberID != bob.ID || got.AwayNights[1].Night != "2026-04-17" {
			t.Fatalf("unexpected away nights: %+v", got.AwayNights)
		}

		// Verify draft dinners.
		if len(got.DraftDinners) != 2 {
			t.Fatalf("draft_dinners count = %d, want 2: %+v", len(got.DraftDinners), got.DraftDinners)
		}
		if got.DraftDinners[0].Night != "2026-04-14" || got.DraftDinners[0].Title != "Roast Chicken" ||
			got.DraftDinners[0].Description != "Lemon and thyme" || got.DraftDinners[0].UpdatedAt == "" {
			t.Fatalf("unexpected first draft dinner: %+v", got.DraftDinners[0])
		}
		if got.DraftDinners[1].Night != "2026-04-15" || got.DraftDinners[1].Title != "Pad Thai" ||
			got.DraftDinners[1].Description != "Tofu and lime" || got.DraftDinners[1].UpdatedAt == "" {
			t.Fatalf("unexpected second draft dinner: %+v", got.DraftDinners[1])
		}

		// Verify no other-household data and no secrets/credentials/auth material appear in the JSON.
		jsonText := string(rawJSON)
		forbidden := []string{
			// Other household data
			other.ID, "Neighbors", "Mallory", "shellfish", "fish sauce", "Secret Neighbor Stew",
			// Model provider & secret references
			secretKeyRef, secretBaseURL, secretModel, "api_key_ref", "model_provider",
			// Auth identities, tokens, hashes
			secretEmail, "987654321", "token_hash", "code_hash",
			hex.EncodeToString(magicHash[:]), base64.StdEncoding.EncodeToString(magicHash[:]),
			hex.EncodeToString(sessionHash[:]), base64.StdEncoding.EncodeToString(sessionHash[:]),
			hex.EncodeToString(codeHash[:]), base64.StdEncoding.EncodeToString(codeHash[:]),
		}
		for _, needle := range forbidden {
			if strings.Contains(jsonText, needle) {
				t.Errorf("export JSON unexpectedly contains %q", needle)
			}
		}
	})

	t.Run("serializes empty collections as JSON arrays rather than null", func(t *testing.T) {
		ctx := context.Background()
		database := newTestDatabase(t)
		service := household.NewService(database)

		created, err := service.CreateHousehold(ctx, "Minimal", "UTC", "Solo")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}

		rawJSON, err := service.ExportHouseholdJSON(ctx, created.ID)
		if err != nil {
			t.Fatalf("ExportHouseholdJSON: %v", err)
		}

		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal(rawJSON, &rawMap); err != nil {
			t.Fatalf("unmarshal raw map: %v", err)
		}
		for _, key := range []string{"preferences", "staples", "away_nights", "draft_dinners"} {
			if got := strings.TrimSpace(string(rawMap[key])); got != "[]" {
				t.Errorf("key %q = %s, want []", key, got)
			}
		}
	})

	t.Run("returns ErrHouseholdNotFound for unknown household", func(t *testing.T) {
		ctx := context.Background()
		database := newTestDatabase(t)
		service := household.NewService(database)

		if _, err := service.ExportHousehold(ctx, "does-not-exist"); !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Fatalf("ExportHousehold error = %v, want %v", err, household.ErrHouseholdNotFound)
		}
		if _, err := service.ExportHouseholdJSON(ctx, "does-not-exist"); !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Fatalf("ExportHouseholdJSON error = %v, want %v", err, household.ErrHouseholdNotFound)
		}
	})
}
