package llm_test

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
)

func TestValidateRecipe(t *testing.T) {
	request := llm.RecipeRequest{
		Dinner:   household.DraftDinner{Night: "2026-10-05", Title: "Fried rice"},
		Portions: 3,
		HardConstraints: []household.Preference{
			{Value: "peanuts", Category: household.Allergy, Kind: household.Hard},
			{Value: "under 30 minutes", Category: household.CookingTime, Kind: household.Hard},
		},
	}
	valid := func() llm.Recipe {
		return llm.Recipe{
			Title:    "Fried rice",
			Portions: 3,
			Ingredients: []llm.Ingredient{
				{Name: "rice", Quantity: 400, Unit: "g"},
				{Name: "eggs", Quantity: 2},
			},
			Steps:     []string{"Cook the rice.", "Fry it with the eggs."},
			Satisfies: []string{"Under 30 Minutes"},
			// Dairy is not a hard constraint here, so conflicting with it is allowed.
			Conflicts: []string{"dairy"},
		}
	}

	if err := llm.ValidateRecipe(request, valid()); err != nil {
		t.Fatalf("complete recipe that honors every hard constraint: got %v, want nil", err)
	}

	tests := []struct {
		name   string
		change func(*llm.Recipe)
	}{
		{"blank title", func(r *llm.Recipe) { r.Title = "  " }},
		{"fewer portions than requested", func(r *llm.Recipe) { r.Portions = 2 }},
		{"more portions than requested", func(r *llm.Recipe) { r.Portions = 4 }},
		{"no ingredients", func(r *llm.Recipe) { r.Ingredients = nil }},
		{"unnamed ingredient", func(r *llm.Recipe) { r.Ingredients[1].Name = "" }},
		{"zero quantity", func(r *llm.Recipe) { r.Ingredients[1].Quantity = 0 }},
		{"negative quantity", func(r *llm.Recipe) { r.Ingredients[0].Quantity = -1 }},
		{"NaN quantity", func(r *llm.Recipe) { r.Ingredients[0].Quantity = math.NaN() }},
		{"infinite quantity", func(r *llm.Recipe) { r.Ingredients[0].Quantity = math.Inf(1) }},
		{"no steps", func(r *llm.Recipe) { r.Steps = nil }},
		{"blank step", func(r *llm.Recipe) { r.Steps[1] = "\n" }},
		{"conflicts with a hard allergy in another letter case", func(r *llm.Recipe) { r.Conflicts = append(r.Conflicts, "Peanuts") }},
		{"misses a hard cooking time", func(r *llm.Recipe) { r.Satisfies = nil }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recipe := valid()
			test.change(&recipe)
			if err := llm.ValidateRecipe(request, recipe); !errors.Is(err, llm.ErrInvalidResponse) {
				t.Fatalf("got %v, want ErrInvalidResponse", err)
			}
		})
	}

	t.Run("zero portions even when requested", func(t *testing.T) {
		zero := request
		zero.Portions = 0
		recipe := valid()
		recipe.Portions = 0
		if err := llm.ValidateRecipe(zero, recipe); !errors.Is(err, llm.ErrInvalidResponse) {
			t.Fatalf("got %v, want ErrInvalidResponse", err)
		}
	})
}

func TestValidateIntent(t *testing.T) {
	sam := household.Member{ID: "member-sam", HouseholdID: "household-1", Name: "Sam"}
	alex := household.Member{ID: "member-alex", HouseholdID: "household-1", Name: "Alex"}
	request := llm.IntentRequest{Message: "Alex is away Tuesday", Sender: sam, Members: []household.Member{sam, alex}, Today: "2026-10-03"}

	valid := []struct {
		name   string
		intent llm.Intent
	}{
		{"another member away on several nights", llm.Intent{Kind: llm.IntentMarkAway, MemberID: alex.ID, Nights: []string{"2026-10-06", "2026-10-07"}}},
		{"replace one night", llm.Intent{Kind: llm.IntentReplaceDinner, Nights: []string{"2026-10-09"}, Request: "something vegetarian"}},
		{"create plan", llm.Intent{Kind: llm.IntentCreatePlan}},
		{"create plan with request", llm.Intent{Kind: llm.IntentCreatePlan, Request: "for 2 people, vegetarian on weekdays"}},
		{"confirm plan", llm.Intent{Kind: llm.IntentConfirmPlan}},
		{"unknown", llm.Intent{Kind: llm.IntentUnknown}},
	}
	for _, test := range valid {
		t.Run("accepts "+test.name, func(t *testing.T) {
			if err := llm.ValidateIntent(request, test.intent); err != nil {
				t.Fatalf("got %v, want nil", err)
			}
		})
	}

	invalid := []struct {
		name   string
		intent llm.Intent
	}{
		{"empty kind", llm.Intent{}},
		{"unrecognized kind", llm.Intent{Kind: "add_shopping_item"}},
		{"away member outside the household", llm.Intent{Kind: llm.IntentMarkAway, MemberID: "member-other", Nights: []string{"2026-10-06"}}},
		{"away member given by name instead of ID", llm.Intent{Kind: llm.IntentMarkAway, MemberID: "Alex", Nights: []string{"2026-10-06"}}},
		{"away with no nights", llm.Intent{Kind: llm.IntentMarkAway, MemberID: alex.ID}},
		{"away night given as a weekday", llm.Intent{Kind: llm.IntentMarkAway, MemberID: alex.ID, Nights: []string{"2026-10-06", "Tuesday"}}},
		{"away night that is not a calendar date", llm.Intent{Kind: llm.IntentMarkAway, MemberID: alex.ID, Nights: []string{"2026-02-30"}}},
		{"replace with no night", llm.Intent{Kind: llm.IntentReplaceDinner, Request: "something vegetarian"}},
		{"replace two nights", llm.Intent{Kind: llm.IntentReplaceDinner, Nights: []string{"2026-10-09", "2026-10-10"}, Request: "something vegetarian"}},
		{"replace with a blank request", llm.Intent{Kind: llm.IntentReplaceDinner, Nights: []string{"2026-10-09"}, Request: " "}},
		{"replace night in another format", llm.Intent{Kind: llm.IntentReplaceDinner, Nights: []string{"09/10/2026"}, Request: "pasta"}},
		{"create plan with invalid night", llm.Intent{Kind: llm.IntentCreatePlan, Nights: []string{"next-week"}}},
	}
	for _, test := range invalid {
		t.Run("rejects "+test.name, func(t *testing.T) {
			if err := llm.ValidateIntent(request, test.intent); !errors.Is(err, llm.ErrInvalidResponse) {
				t.Fatalf("got %v, want ErrInvalidResponse", err)
			}
		})
	}
}

func TestChangeFor(t *testing.T) {
	sam := household.Member{ID: "member-sam", HouseholdID: "household-1", Name: "Sam"}
	alex := household.Member{ID: "member-alex", HouseholdID: "household-1", Name: "Alex"}
	request := llm.IntentRequest{Message: "Alex is away Tuesday and Thursday", Sender: sam, Members: []household.Member{sam, alex}, Today: "2026-10-03"}

	changes := []struct {
		name   string
		intent llm.Intent
		want   household.Change
	}{
		{
			"another member away on several nights, in the order given",
			llm.Intent{Kind: llm.IntentMarkAway, MemberID: alex.ID, Nights: []string{"2026-10-08", "2026-10-06"}},
			household.AwayNightChange{MemberID: alex.ID, Nights: []string{"2026-10-08", "2026-10-06"}},
		},
		{
			"the sender away on one night",
			llm.Intent{Kind: llm.IntentMarkAway, MemberID: sam.ID, Nights: []string{"2026-10-06"}},
			household.AwayNightChange{MemberID: sam.ID, Nights: []string{"2026-10-06"}},
		},
		{
			"a dinner replaced with what the member asked for",
			llm.Intent{Kind: llm.IntentReplaceDinner, Nights: []string{"2026-10-09"}, Request: "something vegetarian"},
			household.ReplacementChange{Night: "2026-10-09", Request: "something vegetarian"},
		},
	}
	for _, test := range changes {
		t.Run("maps "+test.name, func(t *testing.T) {
			got, err := llm.ChangeFor(request, test.intent)
			if err != nil {
				t.Fatalf("got error %v, want %+v", err, test.want)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %#v, want %#v", got, test.want)
			}
			if err := got.Validate(); err != nil {
				t.Fatalf("change %+v is not well formed: %v", got, err)
			}
		})
	}

	for _, kind := range []llm.IntentKind{llm.IntentConfirmPlan, llm.IntentUnknown} {
		t.Run("returns no change for "+string(kind), func(t *testing.T) {
			got, err := llm.ChangeFor(request, llm.Intent{Kind: kind})
			if !errors.Is(err, llm.ErrNoChange) || errors.Is(err, llm.ErrInvalidResponse) {
				t.Fatalf("got error %v, want ErrNoChange only", err)
			}
			if got != nil {
				t.Fatalf("got change %#v, want none", got)
			}
		})
	}

	invalid := []struct {
		name   string
		intent llm.Intent
	}{
		{"empty kind", llm.Intent{}},
		{"unrecognized kind", llm.Intent{Kind: "add_shopping_item"}},
		{"away member outside the household", llm.Intent{Kind: llm.IntentMarkAway, MemberID: "member-other", Nights: []string{"2026-10-06"}}},
		{"away with no nights", llm.Intent{Kind: llm.IntentMarkAway, MemberID: alex.ID}},
		{"away night given as a weekday", llm.Intent{Kind: llm.IntentMarkAway, MemberID: alex.ID, Nights: []string{"2026-10-06", "Tuesday"}}},
		{"replace two nights", llm.Intent{Kind: llm.IntentReplaceDinner, Nights: []string{"2026-10-09", "2026-10-10"}, Request: "something vegetarian"}},
		{"replace with a blank request", llm.Intent{Kind: llm.IntentReplaceDinner, Nights: []string{"2026-10-09"}, Request: " "}},
		{"replace night that is not a calendar date", llm.Intent{Kind: llm.IntentReplaceDinner, Nights: []string{"2026-02-30"}, Request: "pasta"}},
	}
	for _, test := range invalid {
		t.Run("rejects "+test.name, func(t *testing.T) {
			got, err := llm.ChangeFor(request, test.intent)
			if !errors.Is(err, llm.ErrInvalidResponse) || errors.Is(err, llm.ErrNoChange) {
				t.Fatalf("got error %v, want ErrInvalidResponse only", err)
			}
			if got != nil {
				t.Fatalf("got change %#v, want none", got)
			}
		})
	}

	t.Run("leaves its inputs unchanged and shares no memory with them", func(t *testing.T) {
		intent := llm.Intent{Kind: llm.IntentMarkAway, MemberID: alex.ID, Nights: []string{"2026-10-06", "2026-10-08"}}
		requestBefore := llm.IntentRequest{Message: request.Message, Sender: request.Sender, Members: slices.Clone(request.Members), Today: request.Today}
		intentBefore := llm.Intent{Kind: intent.Kind, MemberID: intent.MemberID, Nights: slices.Clone(intent.Nights)}

		got, err := llm.ChangeFor(request, intent)
		if err != nil {
			t.Fatalf("got error %v", err)
		}
		if !reflect.DeepEqual(request, requestBefore) || !reflect.DeepEqual(intent, intentBefore) {
			t.Fatalf("inputs changed: request %+v, intent %+v", request, intent)
		}

		away := got.(household.AwayNightChange)
		intent.Nights[0] = "2026-10-20"
		if away.Nights[0] != "2026-10-06" {
			t.Fatalf("editing the intent's nights changed the change to %v", away.Nights)
		}
		away.Nights[1] = "2026-10-21"
		if intent.Nights[1] != "2026-10-08" {
			t.Fatalf("editing the change's nights changed the intent to %v", intent.Nights)
		}
	})
}
