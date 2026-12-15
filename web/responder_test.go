package web_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/griffdawg123/meal-planner/auth"
	mealdb "github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/web"
	_ "modernc.org/sqlite"
)

type fakeLLMProvider struct {
	classify func(ctx context.Context, req llm.IntentRequest) (llm.Intent, error)
	calls    int
	lastReq  llm.IntentRequest
}

func (f *fakeLLMProvider) GenerateRecipe(_ context.Context, _ llm.RecipeRequest) (llm.Recipe, error) {
	return llm.Recipe{}, errors.New("not implemented")
}

func (f *fakeLLMProvider) ClassifyIntent(ctx context.Context, req llm.IntentRequest) (llm.Intent, error) {
	f.calls++
	f.lastReq = req
	return f.classify(ctx, req)
}

type responderFixture struct {
	db         *sql.DB
	households *household.Service
	planner    *household.Planner
	recipes    *recipe.Service
	responder  *web.HouseholdResponder
	hh         household.Household
	creator    household.Member
	principal  auth.Principal
}

func newResponderFixture(t *testing.T) *responderFixture {
	t.Helper()
	ctx := context.Background()

	database, err := sql.Open("sqlite", "file::memory:?cache=shared&_foreign_keys=on")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })

	if err := mealdb.ApplySchema(ctx, database); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	households := household.NewService(database)
	events := &household.DraftPlanEvents{}
	planner := household.NewPlanner(households, events)
	recipes := recipe.NewService(database)

	hh, err := households.CreateHousehold(ctx, "Home", "UTC", "Alex")
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	members, err := households.ListMembers(ctx, hh.ID)
	if err != nil || len(members) == 0 {
		t.Fatalf("list members: %v", err)
	}
	creator := members[0]

	if err := households.SaveDraftDinners(ctx, hh.ID,
		household.DraftDinner{Night: "2026-04-20", Title: "Roast Chicken"},
		household.DraftDinner{Night: "2026-04-21", Title: "Pasta Marinara"},
	); err != nil {
		t.Fatalf("save draft dinners: %v", err)
	}

	return &responderFixture{
		db:         database,
		households: households,
		planner:    planner,
		recipes:    recipes,
		responder:  web.NewHouseholdResponder(households, planner, recipes),
		hh:         hh,
		creator:    creator,
		principal: auth.Principal{
			HouseholdID: hh.ID,
			MemberID:    creator.ID,
		},
	}
}

func TestDeterministicShoppingListAndCommandParsing(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	addCases := []struct {
		input string
		item  string
	}{
		{"shopping list add eggs", "eggs"},
		{"add milk to shopping list", "milk"},
		{"add bread to the list", "bread"},
		{"put butter on the shopping list", "butter"},
		{"we're out of olive oil!", "olive oil"},
		{"we are out of   coffee.", "coffee"},
		{"out of apples", "apples"},
		{"buy bananas?", "bananas"},
		{"need oats", "oats"},
	}
	for _, tc := range addCases {
		reply, err := f.responder.Respond(ctx, f.principal, tc.input)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", tc.input, err)
		}
		want := `Added "` + tc.item + `" to your shopping list.`
		if reply != want {
			t.Fatalf("Respond(%q) = %q, want %q", tc.input, reply, want)
		}
	}

	for _, viewCmd := range []string{
		"shopping list",
		"show my shopping list",
		"view the shopping list",
		"what's on the shopping list?",
		"groceries!",
		"list",
	} {
		reply, err := f.responder.Respond(ctx, f.principal, viewCmd)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", viewCmd, err)
		}
		if !strings.Contains(reply, "- [ ] eggs") || !strings.Contains(reply, "- [ ] butter") {
			t.Fatalf("Respond(%q) = %q, missing added items", viewCmd, reply)
		}
	}

	checkCases := []struct {
		input string
		item  string
	}{
		{"check eggs off the shopping list", "eggs"},
		{"shopping list check off milk", "milk"},
		{"shopping list check bread", "bread"},
		{"mark butter as bought!", "butter"},
		{"mark coffee done.", "coffee"},
		{"bought apples", "apples"},
		{"got bananas", "bananas"},
	}
	for _, tc := range checkCases {
		reply, err := f.responder.Respond(ctx, f.principal, tc.input)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", tc.input, err)
		}
		want := `Checked off "` + tc.item + `" on your shopping list.`
		if reply != want {
			t.Fatalf("Respond(%q) = %q, want %q", tc.input, reply, want)
		}
	}

	// Plan view with punctuation and extra whitespace.
	for _, planCmd := range []string{"what's for dinner?", "  show   current   plan! ", "plan?"} {
		reply, err := f.responder.Respond(ctx, f.principal, planCmd)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", planCmd, err)
		}
		if !strings.Contains(reply, "2026-04-20: Roast Chicken") {
			t.Fatalf("Respond(%q) = %q, want draft plan", planCmd, reply)
		}
	}

	// Deterministic away nights and dinner replacement with explicit YYYY-MM-DD.
	reply, err := f.responder.Respond(ctx, f.principal, "I'm away 2026-04-20!")
	if err != nil {
		t.Fatalf("away error: %v", err)
	}
	if !strings.Contains(reply, "2026-04-20") {
		t.Fatalf("away reply = %q, want 2026-04-20", reply)
	}

	reply, err = f.responder.Respond(ctx, f.principal, "swap 2026-04-21 to Veggie Tacos.")
	if err != nil {
		t.Fatalf("replace error: %v", err)
	}
	if reply != "Updated 2026-04-21 to Veggie Tacos." {
		t.Fatalf("replace reply = %q, want Updated 2026-04-21 to Veggie Tacos.", reply)
	}

	// Help with "?" still works after punctuation stripping.
	reply, err = f.responder.Respond(ctx, f.principal, "?")
	if err != nil || !strings.Contains(reply, "You can try:") {
		t.Fatalf("Respond(\"?\") = %q, %v", reply, err)
	}
}

func TestLLMFallbackMarkAwayAndPermissions(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	fake := &fakeLLMProvider{
		classify: func(_ context.Context, req llm.IntentRequest) (llm.Intent, error) {
			return llm.Intent{
				Kind:     llm.IntentMarkAway,
				MemberID: req.Sender.ID,
				Nights:   []string{"2026-04-21"},
			}, nil
		},
	}
	f.responder.WithProvider(fake)

	reply, err := f.responder.Respond(ctx, f.principal, "I'm away next Tuesday")
	if err != nil {
		t.Fatalf("Respond error: %v", err)
	}
	if fake.calls != 1 {
		t.Fatalf("ClassifyIntent calls = %d, want 1", fake.calls)
	}
	if !strings.Contains(reply, "2026-04-21") {
		t.Fatalf("reply = %q, want 2026-04-21", reply)
	}
	away, err := f.households.ListAwayNights(ctx, f.hh.ID, "2026-04-20", "2026-04-22")
	if err != nil || len(away) != 1 || away[0].Night != "2026-04-21" {
		t.Fatalf("away nights = %+v, err = %v", away, err)
	}

	// Member from another household is rejected by AuthorizeMember with ErrPermissionDenied.
	otherHH, err := f.households.CreateHousehold(ctx, "Other", "UTC", "Sam")
	if err != nil {
		t.Fatalf("create other household: %v", err)
	}
	otherMembers, err := f.households.ListMembers(ctx, otherHH.ID)
	if err != nil || len(otherMembers) == 0 {
		t.Fatalf("list other members: %v", err)
	}
	fake.classify = func(_ context.Context, _ llm.IntentRequest) (llm.Intent, error) {
		return llm.Intent{
			Kind:     llm.IntentMarkAway,
			MemberID: f.creator.ID,
			Nights:   []string{"2026-04-22"},
		}, nil
	}
	unauth := auth.Principal{HouseholdID: f.hh.ID, MemberID: otherMembers[0].ID}
	reply, err = f.responder.Respond(ctx, unauth, "Alex is away next Wednesday")
	if err != nil {
		t.Fatalf("unauth Respond error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "permission") {
		t.Fatalf("unauth reply = %q, want permission denied message", reply)
	}
}

func TestLLMFallbackReplaceDinnerAndHardConstraint(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	// Add a strict peanut allergy for the creator.
	if _, err := f.households.AddPreference(
		ctx, f.hh.ID, f.creator.ID, sql.NullInt16{}, "peanuts",
		household.Allergy, household.Hard,
	); err != nil {
		t.Fatalf("add allergy: %v", err)
	}

	var nextRequest string
	fake := &fakeLLMProvider{
		classify: func(_ context.Context, _ llm.IntentRequest) (llm.Intent, error) {
			return llm.Intent{
				Kind:    llm.IntentReplaceDinner,
				Nights:  []string{"2026-04-21"},
				Request: nextRequest,
			}, nil
		},
	}
	f.responder.WithProvider(fake)

	// Valid replacement succeeds.
	nextRequest = "Veggie Tacos"
	reply, err := f.responder.Respond(ctx, f.principal, "swap Thursday to Veggie Tacos")
	if err != nil {
		t.Fatalf("Respond error: %v", err)
	}
	if reply != "Updated 2026-04-21 to Veggie Tacos." {
		t.Fatalf("reply = %q, want Updated 2026-04-21 to Veggie Tacos.", reply)
	}

	// Replacement violating hard constraint is rejected without mutating the draft.
	nextRequest = "Peanut Noodles (peanuts)"
	reply, err = f.responder.Respond(ctx, f.principal, "how about Peanut Noodles on Tuesday")
	if err != nil {
		t.Fatalf("Respond error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "strict requirement") {
		t.Fatalf("hard constraint reply = %q, want strict requirement rejection", reply)
	}
	dinners, err := f.households.DraftDinners(ctx, f.hh.ID)
	if err != nil {
		t.Fatalf("DraftDinners: %v", err)
	}
	for _, d := range dinners {
		if d.Night == "2026-04-21" && d.Title != "Veggie Tacos" {
			t.Fatalf("draft dinner mutated to %q despite hard constraint", d.Title)
		}
	}

	// Member from another household is rejected by AuthorizeMember without mutating the draft.
	otherHH, err := f.households.CreateHousehold(ctx, "Other", "UTC", "Sam")
	if err != nil {
		t.Fatalf("create other household: %v", err)
	}
	otherMembers, err := f.households.ListMembers(ctx, otherHH.ID)
	if err != nil || len(otherMembers) == 0 {
		t.Fatalf("list other members: %v", err)
	}
	unauth := auth.Principal{HouseholdID: f.hh.ID, MemberID: otherMembers[0].ID}
	nextRequest = "Mushroom Risotto"
	reply, err = f.responder.Respond(ctx, unauth, "swap Thursday to Mushroom Risotto")
	if err != nil {
		t.Fatalf("unauth replace error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "permission") {
		t.Fatalf("unauth replace reply = %q, want permission denied", reply)
	}
	dinners, err = f.households.DraftDinners(ctx, f.hh.ID)
	if err != nil {
		t.Fatalf("DraftDinners: %v", err)
	}
	for _, d := range dinners {
		if d.Night == "2026-04-21" && d.Title != "Veggie Tacos" {
			t.Fatalf("draft dinner mutated to %q by unauthorized member", d.Title)
		}
	}
}

func TestLLMFallbackConfirmPlanAndPermissions(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	fake := &fakeLLMProvider{
		classify: func(_ context.Context, _ llm.IntentRequest) (llm.Intent, error) {
			return llm.Intent{Kind: llm.IntentConfirmPlan}, nil
		},
	}
	f.responder.WithProvider(fake)

	// Member from another household cannot confirm.
	otherHH, err := f.households.CreateHousehold(ctx, "Other", "UTC", "Sam")
	if err != nil {
		t.Fatalf("create other household: %v", err)
	}
	otherMembers, err := f.households.ListMembers(ctx, otherHH.ID)
	if err != nil || len(otherMembers) == 0 {
		t.Fatalf("list other members: %v", err)
	}
	unauth := auth.Principal{HouseholdID: f.hh.ID, MemberID: otherMembers[0].ID}
	reply, err := f.responder.Respond(ctx, unauth, "looks great, lock it in")
	if err != nil {
		t.Fatalf("unauth confirm error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "permission") {
		t.Fatalf("unauth confirm reply = %q, want permission denied", reply)
	}

	// Authorized member confirms.
	reply, err = f.responder.Respond(ctx, f.principal, "looks great, lock it in")
	if err != nil {
		t.Fatalf("confirm error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "confirmed") {
		t.Fatalf("confirm reply = %q, want confirmed", reply)
	}
}

func TestLLMFallbackErrorsInvalidAndUnconfigured(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	// 1. IntentUnknown -> help text, no mutation.
	f.responder.WithProvider(&fakeLLMProvider{
		classify: func(_ context.Context, _ llm.IntentRequest) (llm.Intent, error) {
			return llm.Intent{Kind: llm.IntentUnknown}, nil
		},
	})
	reply, err := f.responder.Respond(ctx, f.principal, "tell me a joke")
	if err != nil || !strings.Contains(reply, "I didn't understand that request.") {
		t.Fatalf("IntentUnknown reply = %q, %v", reply, err)
	}

	// 2. Invalid intent (bad date) -> safe fallback, no mutation.
	f.responder.WithProvider(&fakeLLMProvider{
		classify: func(_ context.Context, req llm.IntentRequest) (llm.Intent, error) {
			return llm.Intent{
				Kind:     llm.IntentMarkAway,
				MemberID: req.Sender.ID,
				Nights:   []string{"next-tuesday"},
			}, nil
		},
	})
	reply, err = f.responder.Respond(ctx, f.principal, "away sometime")
	if err != nil || !strings.Contains(reply, "I didn't understand that request.") {
		t.Fatalf("invalid intent reply = %q, %v", reply, err)
	}

	// 3. Provider error -> safe fallback without leaking secrets.
	f.responder.WithProvider(&fakeLLMProvider{
		classify: func(_ context.Context, _ llm.IntentRequest) (llm.Intent, error) {
			return llm.Intent{}, errors.New("upstream 401 with sk-super-secret-key")
		},
	})
	reply, err = f.responder.Respond(ctx, f.principal, "what should I cook")
	if err != nil {
		t.Fatalf("provider error Respond returned err: %v", err)
	}
	if strings.Contains(reply, "sk-super-secret-key") || strings.Contains(reply, "401") {
		t.Fatalf("provider error leaked internal details: %q", reply)
	}
	if !strings.Contains(reply, "You can try:") {
		t.Fatalf("provider error reply = %q, want help text", reply)
	}

	// 4. Unconfigured provider (ErrProviderNotConfigured) preserves deterministic behavior and help text.
	configs := llm.NewProviderConfigs(f.db, nil)
	f.responder.WithProviderConfigs(configs)

	reply, err = f.responder.Respond(ctx, f.principal, "shopping list add eggs")
	if err != nil || reply != `Added "eggs" to your shopping list.` {
		t.Fatalf("unconfigured deterministic reply = %q, %v", reply, err)
	}
	reply, err = f.responder.Respond(ctx, f.principal, "tell me a joke")
	if err != nil || !strings.Contains(reply, "I didn't understand that request.") {
		t.Fatalf("unconfigured unknown reply = %q, %v", reply, err)
	}
}
