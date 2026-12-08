package household_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
)

func TestSaveDraftDinners(t *testing.T) {
	ctx := context.Background()
	original := household.DraftDinner{Night: "2026-10-05", Title: "Original", Description: "The first draft."}

	newSeededHousehold := func(t *testing.T) (*household.Service, household.Household) {
		t.Helper()
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(ctx, "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if err := service.SaveDraftDinners(ctx, created.ID, original); err != nil {
			t.Fatalf("seed draft dinner: %v", err)
		}
		return service, created
	}
	assertStored := func(t *testing.T, service *household.Service, householdID string, want []household.DraftDinner) {
		t.Helper()
		stored, err := service.DraftDinners(ctx, householdID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want %+v", stored, want)
		}
	}

	t.Run("stores dinners earliest night first and replaces a night already stored", func(t *testing.T) {
		service, created := newSeededHousehold(t)

		err := service.SaveDraftDinners(ctx, created.ID,
			household.DraftDinner{Night: "2026-10-07", Title: "Soup", Description: "Warm."},
			household.DraftDinner{Night: "2026-10-05", Title: "Pad thai", Description: "Noodles."},
		)
		if err != nil {
			t.Fatalf("save draft dinners: %v", err)
		}

		assertStored(t, service, created.ID, []household.DraftDinner{
			{Night: "2026-10-05", Title: "Pad thai", Description: "Noodles."},
			{Night: "2026-10-07", Title: "Soup", Description: "Warm."},
		})
	})

	t.Run("stores none of the dinners when one insert fails partway through", func(t *testing.T) {
		database := newTestDatabase(t)
		service := household.NewService(database)
		created, err := service.CreateHousehold(ctx, "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if err := service.SaveDraftDinners(ctx, created.ID, original); err != nil {
			t.Fatalf("seed draft dinner: %v", err)
		}
		if _, err := database.Exec(`
			CREATE TRIGGER reject_dinner
			BEFORE INSERT ON draft_dinner
			WHEN NEW.title = 'Poison'
			BEGIN
				SELECT RAISE(ABORT, 'draft dinner insert rejected');
			END;
		`); err != nil {
			t.Fatalf("create failure trigger: %v", err)
		}

		err = service.SaveDraftDinners(ctx, created.ID,
			household.DraftDinner{Night: "2026-10-05", Title: "Revised", Description: "Overwrites the original."},
			household.DraftDinner{Night: "2026-10-06", Title: "New night", Description: "Inserted before the failure."},
			household.DraftDinner{Night: "2026-10-07", Title: "Poison", Description: "Fails."},
		)
		if !errors.Is(err, household.ErrInternal) {
			t.Fatalf("save draft dinners: got %v, want it to wrap %v", err, household.ErrInternal)
		}

		assertStored(t, service, created.ID, []household.DraftDinner{original})
	})

	t.Run("reports an unknown household and stores nothing", func(t *testing.T) {
		service, created := newSeededHousehold(t)

		err := service.SaveDraftDinners(ctx, "no-such-household", household.DraftDinner{Night: "2026-10-05", Title: "Pad thai", Description: "Noodles."})
		if !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Errorf("save draft dinners: got %v, want it to wrap %v", err, household.ErrHouseholdNotFound)
		}
		if _, err := service.DraftDinners(ctx, "no-such-household"); !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Errorf("draft dinners: got %v, want it to wrap %v", err, household.ErrHouseholdNotFound)
		}
		assertStored(t, service, created.ID, []household.DraftDinner{original})
	})

	for _, test := range []struct {
		name   string
		dinner household.DraftDinner
	}{
		{name: "an invalid night", dinner: household.DraftDinner{Night: "next tuesday", Title: "Pad thai", Description: "Noodles."}},
		{name: "a night that is not a real date", dinner: household.DraftDinner{Night: "2026-02-30", Title: "Pad thai", Description: "Noodles."}},
		{name: "an empty title", dinner: household.DraftDinner{Night: "2026-10-06", Title: "", Description: "Noodles."}},
		{name: "a blank title", dinner: household.DraftDinner{Night: "2026-10-06", Title: " \t", Description: "Noodles."}},
	} {
		t.Run("rejects "+test.name+", storing none of the dinners", func(t *testing.T) {
			service, created := newSeededHousehold(t)

			err := service.SaveDraftDinners(ctx, created.ID,
				household.DraftDinner{Night: "2026-10-07", Title: "Valid", Description: "Would be stored."},
				test.dinner,
			)
			if !errors.Is(err, household.ErrInvalidInput) {
				t.Errorf("save draft dinners: got %v, want it to wrap %v", err, household.ErrInvalidInput)
			}
			assertStored(t, service, created.ID, []household.DraftDinner{original})
		})
	}

	t.Run("lists no dinners for a household with none stored", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(ctx, "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}

		assertStored(t, service, created.ID, []household.DraftDinner{})
	})
}
