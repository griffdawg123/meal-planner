package household_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
)

func TestPlannerCreateDraftPlan(t *testing.T) {
	candidates := []household.Meal{
		{Title: "Satay chicken", Description: "Chicken skewers with peanut sauce.", Conflicts: []string{"peanuts"}},
		{Title: "Pad thai", Description: "Rice noodles with tofu and lime."},
	}

	t.Run("publishes the draft with the household's dinners to subscribers", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(context.Background(), "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if _, err := service.AddPreference(context.Background(), created.ID, "", sql.NullInt16{}, "peanuts", household.Allergy, household.Hard); err != nil {
			t.Fatalf("add household allergy: %v", err)
		}
		var events household.DraftPlanEvents
		var published []household.DraftPlanCreated
		events.Subscribe(func(_ context.Context, event household.DraftPlanCreated) error {
			published = append(published, event)
			return nil
		})

		dinners, err := household.NewPlanner(service, &events).CreateDraftPlan(
			context.Background(), created.ID, []string{"2026-10-05", "2026-10-06"}, candidates, nil,
		)
		if err != nil {
			t.Fatalf("create draft plan: got %v, want nil", err)
		}

		if want := []household.Meal{candidates[1], candidates[1]}; !reflect.DeepEqual(dinners, want) {
			t.Errorf("dinners: got %+v, want %+v", dinners, want)
		}
		want := []household.DraftPlanCreated{{
			HouseholdID: created.ID,
			Dinners: []household.DraftDinner{
				{Night: "2026-10-05", Title: "Pad thai", Description: "Rice noodles with tofu and lime."},
				{Night: "2026-10-06", Title: "Pad thai", Description: "Rice noodles with tofu and lime."},
			},
		}}
		if !reflect.DeepEqual(published, want) {
			t.Errorf("published events: got %+v, want %+v", published, want)
		}
		stored, err := service.DraftDinners(context.Background(), created.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if !reflect.DeepEqual(stored, want[0].Dinners) {
			t.Errorf("stored dinners: got %+v, want %+v", stored, want[0].Dinners)
		}
	})

	t.Run("replaces dinners left over from an earlier, larger draft", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(context.Background(), "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		planner := household.NewPlanner(service, &household.DraftPlanEvents{})
		week := []string{"2026-10-05", "2026-10-06", "2026-10-07", "2026-10-08", "2026-10-09", "2026-10-10", "2026-10-11"}
		if _, err := planner.CreateDraftPlan(context.Background(), created.ID, week, candidates[1:], nil); err != nil {
			t.Fatalf("create first draft plan: %v", err)
		}

		if _, err := planner.CreateDraftPlan(context.Background(), created.ID, []string{"2026-10-12", "2026-10-13", "2026-10-07"}, candidates[:1], nil); err != nil {
			t.Fatalf("create second draft plan: %v", err)
		}

		stored, err := service.DraftDinners(context.Background(), created.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		satay := func(night string) household.DraftDinner {
			return household.DraftDinner{Night: night, Title: "Satay chicken", Description: "Chicken skewers with peanut sauce."}
		}
		want := []household.DraftDinner{satay("2026-10-07"), satay("2026-10-12"), satay("2026-10-13")}
		if !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want %+v", stored, want)
		}
	})

	t.Run("keeps other households' drafts", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		first, err := service.CreateHousehold(context.Background(), "First", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		second, err := service.CreateHousehold(context.Background(), "Second", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		planner := household.NewPlanner(service, &household.DraftPlanEvents{})
		for _, id := range []string{first.ID, second.ID} {
			if _, err := planner.CreateDraftPlan(context.Background(), id, []string{"2026-10-05", "2026-10-06"}, candidates[1:], nil); err != nil {
				t.Fatalf("create draft plan: %v", err)
			}
		}

		if _, err := planner.CreateDraftPlan(context.Background(), first.ID, []string{"2026-10-12"}, candidates[1:], nil); err != nil {
			t.Fatalf("create second draft plan: %v", err)
		}

		stored, err := service.DraftDinners(context.Background(), second.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if len(stored) != 2 {
			t.Errorf("other household's dinners: got %+v, want its 2 original nights", stored)
		}
	})

	t.Run("rejects duplicate nights without storing or publishing", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(context.Background(), "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		var events household.DraftPlanEvents
		var published []household.DraftPlanCreated
		events.Subscribe(func(_ context.Context, event household.DraftPlanCreated) error {
			published = append(published, event)
			return nil
		})

		dinners, err := household.NewPlanner(service, &events).CreateDraftPlan(
			context.Background(), created.ID, []string{"2026-10-05", "2026-10-05"}, candidates[1:], nil,
		)
		if !errors.Is(err, household.ErrInvalidInput) {
			t.Fatalf("create draft plan: got %v, want it to wrap %v", err, household.ErrInvalidInput)
		}
		if dinners != nil {
			t.Errorf("dinners: got %+v, want nil", dinners)
		}
		if len(published) != 0 {
			t.Errorf("published events: got %+v, want none", published)
		}
		stored, err := service.DraftDinners(context.Background(), created.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if len(stored) != 0 {
			t.Errorf("stored dinners: got %+v, want none", stored)
		}
	})

	t.Run("publishes nothing when no draft can be planned", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(context.Background(), "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if _, err := service.AddPreference(context.Background(), created.ID, "", sql.NullInt16{}, "peanuts", household.Allergy, household.Hard); err != nil {
			t.Fatalf("add household allergy: %v", err)
		}
		var events household.DraftPlanEvents
		published := 0
		events.Subscribe(func(context.Context, household.DraftPlanCreated) error {
			published++
			return nil
		})

		_, err = household.NewPlanner(service, &events).CreateDraftPlan(
			context.Background(), created.ID, []string{"2026-10-05"}, candidates[:1], nil,
		)
		if !errors.Is(err, household.ErrNoSuitableMeal) {
			t.Errorf("create draft plan: got %v, want it to wrap %v", err, household.ErrNoSuitableMeal)
		}
		if published != 0 {
			t.Errorf("published events: got %d, want 0", published)
		}
	})

	t.Run("returns the draft and reports a subscriber failure", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(context.Background(), "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		var events household.DraftPlanEvents
		subscriberErr := errors.New("telegram unavailable")
		events.Subscribe(func(context.Context, household.DraftPlanCreated) error { return subscriberErr })

		dinners, err := household.NewPlanner(service, &events).CreateDraftPlan(
			context.Background(), created.ID, []string{"2026-10-05"}, candidates[1:], nil,
		)
		if !errors.Is(err, subscriberErr) {
			t.Errorf("create draft plan: got %v, want it to wrap %v", err, subscriberErr)
		}
		if want := candidates[1:]; !reflect.DeepEqual(dinners, want) {
			t.Errorf("dinners: got %+v, want %+v", dinners, want)
		}
	})
}

func TestPlannerReviseDinner(t *testing.T) {
	satay := household.Meal{Title: "Satay chicken", Description: "Chicken skewers with peanut sauce.", Conflicts: []string{"peanuts"}}
	padThai := household.Meal{Title: "Pad thai", Description: "Rice noodles with tofu and lime."}
	minestrone := household.Meal{Title: "Minestrone", Description: "Vegetable soup with pasta."}

	// newAllergicHousehold creates a household whose founder is allergic to peanuts and a planner that
	// records every revision and every draft plan it publishes.
	newAllergicHousehold := func(t *testing.T) (*household.Service, household.Household, *household.Planner, *[]household.DraftDinnerRevised, *[]household.DraftPlanCreated) {
		t.Helper()
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(context.Background(), "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if _, err := service.AddPreference(context.Background(), created.ID, created.CreatorID, sql.NullInt16{}, "peanuts", household.Allergy, household.Hard); err != nil {
			t.Fatalf("add founder allergy: %v", err)
		}
		var events household.DraftPlanEvents
		drafts := &[]household.DraftPlanCreated{}
		events.Subscribe(func(_ context.Context, event household.DraftPlanCreated) error {
			*drafts = append(*drafts, event)
			return nil
		})
		planner := household.NewPlanner(service, &events)
		// Rejects what a formatter would: no description, or one that is too long.
		planner.ValidateRevisionsWith(func(dinner household.DraftDinner) error {
			if strings.TrimSpace(dinner.Description) == "" {
				return errors.New("no description")
			}
			if len(dinner.Description) > 200 {
				return errors.New("description too long")
			}
			return nil
		})
		revisions := &[]household.DraftDinnerRevised{}
		planner.DraftDinnerRevisedEvents().Subscribe(func(_ context.Context, event household.DraftDinnerRevised) error {
			*revisions = append(*revisions, event)
			return nil
		})
		// The original draft has one dinner, on 2026-10-05, for the revisions below to replace.
		if err := service.ReplaceDraftDinners(context.Background(), created.ID, household.DraftDinner{Night: "2026-10-05", Title: "Original", Description: "The first draft."}); err != nil {
			t.Fatalf("seed draft: %v", err)
		}
		return service, created, planner, revisions, drafts
	}

	t.Run("stores the revised dinner and publishes a revision, not a draft plan", func(t *testing.T) {
		service, created, planner, revisions, drafts := newAllergicHousehold(t)

		if err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", padThai); err != nil {
			t.Fatalf("revise dinner: got %v, want nil", err)
		}

		wantDinner := household.DraftDinner{Night: "2026-10-05", Title: "Pad thai", Description: "Rice noodles with tofu and lime."}
		want := []household.DraftDinnerRevised{{HouseholdID: created.ID, Dinner: wantDinner}}
		if !reflect.DeepEqual(*revisions, want) {
			t.Errorf("published revisions: got %+v, want %+v", *revisions, want)
		}
		if len(*drafts) != 0 {
			t.Errorf("published draft plans: got %+v, want none", *drafts)
		}
		stored, err := service.DraftDinners(context.Background(), created.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if want := []household.DraftDinner{wantDinner}; !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want %+v", stored, want)
		}
	})

	t.Run("replaces the dinner a draft plan stored for that night and keeps the other nights", func(t *testing.T) {
		service, created, planner, _, _ := newAllergicHousehold(t)
		candidates := []household.Meal{padThai}
		if _, err := planner.CreateDraftPlan(context.Background(), created.ID, []string{"2026-10-05", "2026-10-06"}, candidates, nil); err != nil {
			t.Fatalf("create draft plan: %v", err)
		}

		if err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-06", minestrone); err != nil {
			t.Fatalf("revise dinner: got %v, want nil", err)
		}

		stored, err := service.DraftDinners(context.Background(), created.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		want := []household.DraftDinner{
			{Night: "2026-10-05", Title: "Pad thai", Description: "Rice noodles with tofu and lime."},
			{Night: "2026-10-06", Title: "Minestrone", Description: "Vegetable soup with pasta."},
		}
		if !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want %+v", stored, want)
		}
	})

	t.Run("rejects a night that is not in the current draft, storing and publishing nothing", func(t *testing.T) {
		service, created, planner, revisions, drafts := newAllergicHousehold(t)

		err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-09", padThai)
		if !errors.Is(err, household.ErrNightNotDrafted) {
			t.Errorf("revise dinner: got %v, want it to wrap %v", err, household.ErrNightNotDrafted)
		}
		if len(*revisions) != 0 || len(*drafts) != 0 {
			t.Errorf("published: got revisions %+v and drafts %+v, want none", *revisions, *drafts)
		}
		stored, err := service.DraftDinners(context.Background(), created.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if want := []household.DraftDinner{{Night: "2026-10-05", Title: "Original", Description: "The first draft."}}; !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want %+v", stored, want)
		}
	})

	t.Run("rejects a dinner the formatter could not publish before storing it", func(t *testing.T) {
		cases := map[string]household.Meal{
			"empty description":     {Title: "Pad thai", Description: "  "},
			"oversized description": {Title: "Pad thai", Description: strings.Repeat("x", 201)},
		}
		for name, meal := range cases {
			t.Run(name, func(t *testing.T) {
				service, created, planner, revisions, drafts := newAllergicHousehold(t)

				err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", meal)
				if !errors.Is(err, household.ErrInvalidInput) {
					t.Errorf("revise dinner: got %v, want it to wrap %v", err, household.ErrInvalidInput)
				}
				if len(*revisions) != 0 || len(*drafts) != 0 {
					t.Errorf("published: got revisions %+v and drafts %+v, want none", *revisions, *drafts)
				}
				stored, err := service.DraftDinners(context.Background(), created.ID)
				if err != nil {
					t.Fatalf("read draft dinners: %v", err)
				}
				if want := []household.DraftDinner{{Night: "2026-10-05", Title: "Original", Description: "The first draft."}}; !reflect.DeepEqual(stored, want) {
					t.Errorf("stored dinners: got %+v, want the original kept %+v", stored, want)
				}
			})
		}
	})

	t.Run("rejects a malformed night as invalid input, not as an undrafted night", func(t *testing.T) {
		service, created, planner, revisions, _ := newAllergicHousehold(t)

		for _, night := range []string{"garbage", "", "2026-13-40", "10/05/2026"} {
			err := planner.ReviseDinner(context.Background(), created.ID, night, padThai)
			if !errors.Is(err, household.ErrInvalidInput) {
				t.Errorf("revise night %q: got %v, want it to wrap %v", night, err, household.ErrInvalidInput)
			}
			if errors.Is(err, household.ErrNightNotDrafted) {
				t.Errorf("revise night %q: got %v, must not report the night as undrafted", night, err)
			}
		}
		if len(*revisions) != 0 {
			t.Errorf("published revisions: got %+v, want none", *revisions)
		}
		stored, _ := service.DraftDinners(context.Background(), created.ID)
		if len(stored) != 1 || stored[0].Title != "Original" {
			t.Errorf("stored dinners: got %+v, want only the original", stored)
		}
	})

	t.Run("error precedence: malformed night, unknown household, hard constraint, validator, then undrafted night", func(t *testing.T) {
		service, created, planner, revisions, _ := newAllergicHousehold(t)
		undrafted := "2026-10-09"
		badMeal := household.Meal{Title: "Pad thai", Description: " "}

		cases := []struct {
			name        string
			householdID string
			night       string
			meal        household.Meal
			want        error
		}{
			{"malformed night beats unknown household", "no-such-household", "garbage", satay, household.ErrInvalidInput},
			{"unknown household beats undrafted night", "no-such-household", undrafted, satay, household.ErrHouseholdNotFound},
			{"hard constraint beats undrafted night", created.ID, undrafted, satay, household.ErrHardConstraint},
			{"validator beats undrafted night", created.ID, undrafted, badMeal, household.ErrInvalidInput},
			{"undrafted night is reported last", created.ID, undrafted, padThai, household.ErrNightNotDrafted},
		}
		for _, c := range cases {
			err := planner.ReviseDinner(context.Background(), c.householdID, c.night, c.meal)
			if !errors.Is(err, c.want) {
				t.Errorf("%s: got %v, want it to wrap %v", c.name, err, c.want)
			}
		}
		if err := planner.ReviseDinner(context.Background(), created.ID, undrafted, satay); errors.Is(err, household.ErrNightNotDrafted) {
			t.Errorf("allergen meal on undrafted night: got %v, must not be masked as undrafted", err)
		}
		if len(*revisions) != 0 {
			t.Errorf("published revisions: got %+v, want none", *revisions)
		}
		stored, _ := service.DraftDinners(context.Background(), created.ID)
		if len(stored) != 1 || stored[0].Title != "Original" {
			t.Errorf("stored dinners: got %+v, want only the original", stored)
		}
	})

	t.Run("does not re-create a night removed from the draft after the checks but before the save", func(t *testing.T) {
		service, created, planner, revisions, _ := newAllergicHousehold(t)
		// The validator runs after the preference checks and just before the save, so replacing the
		// draft from inside it stands in for a concurrent CreateDraftPlan landing in that window.
		planner.ValidateRevisionsWith(func(household.DraftDinner) error {
			return service.ReplaceDraftDinners(context.Background(), created.ID, household.DraftDinner{Night: "2026-10-06", Title: "New plan", Description: "Replaced."})
		})

		err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", padThai)
		if !errors.Is(err, household.ErrNightNotDrafted) {
			t.Errorf("revise dinner: got %v, want it to wrap %v", err, household.ErrNightNotDrafted)
		}
		if len(*revisions) != 0 {
			t.Errorf("published revisions: got %+v, want none", *revisions)
		}
		stored, _ := service.DraftDinners(context.Background(), created.ID)
		want := []household.DraftDinner{{Night: "2026-10-06", Title: "New plan", Description: "Replaced."}}
		if !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want %+v (the removed night must stay removed)", stored, want)
		}
	})

	t.Run("stores the title and description with surrounding whitespace trimmed", func(t *testing.T) {
		service, created, planner, _, _ := newAllergicHousehold(t)

		if err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", household.Meal{Title: "  Pad thai ", Description: "\tNoodles.\n"}); err != nil {
			t.Fatalf("revise dinner: %v", err)
		}
		stored, _ := service.DraftDinners(context.Background(), created.ID)
		want := []household.DraftDinner{{Night: "2026-10-05", Title: "Pad thai", Description: "Noodles."}}
		if !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want %+v", stored, want)
		}
	})

	t.Run("revising the same night twice succeeds both times and the second revision wins", func(t *testing.T) {
		service, created, planner, revisions, _ := newAllergicHousehold(t)

		for _, meal := range []household.Meal{padThai, minestrone} {
			if err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", meal); err != nil {
				t.Fatalf("revise dinner to %q: got %v, want nil", meal.Title, err)
			}
		}

		second := household.DraftDinner{Night: "2026-10-05", Title: "Minestrone", Description: "Vegetable soup with pasta."}
		want := []household.DraftDinnerRevised{
			{HouseholdID: created.ID, Dinner: household.DraftDinner{Night: "2026-10-05", Title: "Pad thai", Description: "Rice noodles with tofu and lime."}},
			{HouseholdID: created.ID, Dinner: second},
		}
		if !reflect.DeepEqual(*revisions, want) {
			t.Errorf("published revisions: got %+v, want %+v", *revisions, want)
		}
		stored, err := service.DraftDinners(context.Background(), created.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if want := []household.DraftDinner{second}; !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want one row holding the second revision %+v", stored, want)
		}
	})

	t.Run("rejects a revision when nothing has been drafted for the household, storing and publishing nothing", func(t *testing.T) {
		service, _, planner, revisions, drafts := newAllergicHousehold(t)
		// A second household with no draft at all, as opposed to the seeded one above.
		empty, err := service.CreateHousehold(context.Background(), "Empty Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}

		err = planner.ReviseDinner(context.Background(), empty.ID, "2026-10-05", padThai)
		if !errors.Is(err, household.ErrNightNotDrafted) {
			t.Errorf("revise dinner: got %v, want it to wrap %v", err, household.ErrNightNotDrafted)
		}
		if len(*revisions) != 0 || len(*drafts) != 0 {
			t.Errorf("published: got revisions %+v and drafts %+v, want none", *revisions, *drafts)
		}
		stored, err := service.DraftDinners(context.Background(), empty.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if len(stored) != 0 {
			t.Errorf("stored dinners: got %+v, want none", stored)
		}
	})

	t.Run("blocks a dinner that breaks a present member's allergy, changing and publishing nothing", func(t *testing.T) {
		service, created, planner, revisions, drafts := newAllergicHousehold(t)
		if err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", padThai); err != nil {
			t.Fatalf("revise dinner: %v", err)
		}
		*revisions = nil

		err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", satay)
		if !errors.Is(err, household.ErrHardConstraint) {
			t.Errorf("revise dinner: got %v, want it to wrap %v", err, household.ErrHardConstraint)
		}
		if len(*revisions) != 0 || len(*drafts) != 0 {
			t.Errorf("published: got revisions %+v and drafts %+v, want none", *revisions, *drafts)
		}
		stored, err := service.DraftDinners(context.Background(), created.ID)
		if err != nil {
			t.Fatalf("read draft dinners: %v", err)
		}
		if want := []household.DraftDinner{{Night: "2026-10-05", Title: "Pad thai", Description: "Rice noodles with tofu and lime."}}; !reflect.DeepEqual(stored, want) {
			t.Errorf("stored dinners: got %+v, want %+v", stored, want)
		}
	})

	t.Run("allows a dinner that only breaks the allergy of a member who is away that night", func(t *testing.T) {
		service, created, planner, revisions, _ := newAllergicHousehold(t)
		if err := service.RecordAwayNights(context.Background(), created.ID, created.CreatorID, "2026-10-05"); err != nil {
			t.Fatalf("record away night: %v", err)
		}

		if err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", satay); err != nil {
			t.Fatalf("revise dinner: got %v, want nil", err)
		}
		if len(*revisions) != 1 {
			t.Errorf("published revisions: got %d, want 1", len(*revisions))
		}
	})

	t.Run("reports an unknown household, storing and publishing nothing", func(t *testing.T) {
		_, _, planner, revisions, _ := newAllergicHousehold(t)

		err := planner.ReviseDinner(context.Background(), "no-such-household", "2026-10-05", padThai)
		if !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Errorf("revise dinner: got %v, want it to wrap %v", err, household.ErrHouseholdNotFound)
		}
		if len(*revisions) != 0 {
			t.Errorf("published revisions: got %+v, want none", *revisions)
		}
	})

	t.Run("keeps the stored revision and reports a subscriber failure", func(t *testing.T) {
		service, created, planner, _, _ := newAllergicHousehold(t)
		subscriberErr := errors.New("telegram unavailable")
		planner.DraftDinnerRevisedEvents().Subscribe(func(context.Context, household.DraftDinnerRevised) error { return subscriberErr })

		err := planner.ReviseDinner(context.Background(), created.ID, "2026-10-05", padThai)
		if !errors.Is(err, subscriberErr) {
			t.Errorf("revise dinner: got %v, want it to wrap %v", err, subscriberErr)
		}
		stored, _ := service.DraftDinners(context.Background(), created.ID)
		if len(stored) != 1 {
			t.Errorf("stored dinners: got %+v, want the revision kept", stored)
		}
	})
}

func TestPlannerConfirmPlan(t *testing.T) {
	setup := func(t *testing.T) (*household.Planner, household.Household, household.Household, *[]household.PlanConfirmed) {
		t.Helper()
		service := household.NewService(newTestDatabase(t))
		created, err := service.CreateHousehold(context.Background(), "Household", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		other, err := service.CreateHousehold(context.Background(), "Other", "Australia/Sydney", "Other Founder")
		if err != nil {
			t.Fatalf("create other household: %v", err)
		}
		planner := household.NewPlanner(service, &household.DraftPlanEvents{})
		var published []household.PlanConfirmed
		planner.PlanConfirmedEvents().Subscribe(func(_ context.Context, event household.PlanConfirmed) error {
			published = append(published, event)
			return nil
		})
		return planner, created, other, &published
	}

	t.Run("publishes the confirmation of a member of the household", func(t *testing.T) {
		planner, created, _, published := setup(t)

		if err := planner.ConfirmPlan(context.Background(), created.ID, created.CreatorID); err != nil {
			t.Fatalf("confirm plan: got %v, want nil", err)
		}

		want := []household.PlanConfirmed{{HouseholdID: created.ID, MemberID: created.CreatorID}}
		if !reflect.DeepEqual(*published, want) {
			t.Errorf("published events: got %+v, want %+v", *published, want)
		}
	})

	t.Run("publishes nothing for a member of another household", func(t *testing.T) {
		planner, created, other, published := setup(t)

		err := planner.ConfirmPlan(context.Background(), created.ID, other.CreatorID)
		if !errors.Is(err, household.ErrPermissionDenied) {
			t.Errorf("confirm plan: got %v, want it to wrap %v", err, household.ErrPermissionDenied)
		}
		if len(*published) != 0 {
			t.Errorf("published events: got %+v, want none", *published)
		}
	})
}

func TestPlannerApplyDraftPlan(t *testing.T) {
	ctx := context.Background()
	service := household.NewService(newTestDatabase(t))
	created, err := service.CreateHousehold(ctx, "Home", "Australia/Melbourne", "Alex")
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	if _, err := service.AddPreference(ctx, created.ID, "", sql.NullInt16{}, "peanuts", household.Allergy, household.Hard); err != nil {
		t.Fatalf("add allergy: %v", err)
	}

	var published []household.DraftPlanCreated
	var events household.DraftPlanEvents
	events.Subscribe(func(_ context.Context, ev household.DraftPlanCreated) error {
		published = append(published, ev)
		return nil
	})
	planner := household.NewPlanner(service, &events)

	// Rejects hard-constraint violation without storing or publishing anything.
	_, err = planner.ApplyDraftPlan(ctx, created.ID,
		[]string{"2026-12-23", "2026-12-24"},
		[]household.Meal{
			{Title: "Tomato Pasta", Description: "Safe"},
			{Title: "Peanut Satay", Description: "Unsafe", Conflicts: []string{"peanuts"}},
		},
	)
	if !errors.Is(err, household.ErrHardConstraint) {
		t.Fatalf("ApplyDraftPlan unsafe: got %v, want ErrHardConstraint", err)
	}
	if len(published) != 0 {
		t.Fatalf("published events after rejected plan = %d, want 0", len(published))
	}

	// Stores and publishes valid meals.
	saved, err := planner.ApplyDraftPlan(ctx, created.ID,
		[]string{"2026-12-23", "2026-12-24"},
		[]household.Meal{
			{Title: "Tomato Pasta", Description: "Simple pasta"},
			{Title: "Black Bean Tacos", Description: "Warm tacos"},
		},
	)
	if err != nil {
		t.Fatalf("ApplyDraftPlan valid: %v", err)
	}
	if len(saved) != 2 || len(published) != 1 {
		t.Fatalf("saved=%d published=%d, want 2 and 1", len(saved), len(published))
	}
	stored, err := service.DraftDinners(ctx, created.ID)
	if err != nil || len(stored) != 2 || stored[0].Title != "Tomato Pasta" || stored[1].Title != "Black Bean Tacos" {
		t.Fatalf("stored draft dinners = %+v, err = %v", stored, err)
	}
}
