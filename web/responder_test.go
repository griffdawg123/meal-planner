package web_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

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
		responder:  web.NewHouseholdResponder(database, households, planner, recipes),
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
	futureNight := time.Now().UTC().AddDate(0, 0, 7).Format(time.DateOnly)
	reply, err := f.responder.Respond(ctx, f.principal, "I'm away "+futureNight+"!")
	if err != nil {
		t.Fatalf("away error: %v", err)
	}
	if !strings.Contains(reply, "marked you away") || !strings.Contains(reply, futureNight) {
		t.Fatalf("away reply = %q, want confirmation for %s", reply, futureNight)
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
	f.responder.WithNow(func() time.Time {
		return time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC)
	})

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

func TestClearShoppingListCommands(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	// Clearing a never-created list is idempotent.
	reply, err := f.responder.Respond(ctx, f.principal, "clear shopping list")
	if err != nil {
		t.Fatalf("Respond(clear empty) error: %v", err)
	}
	if reply != "Your shopping list is already empty." {
		t.Fatalf("Respond(clear empty) = %q, want already empty reply", reply)
	}

	// Natural phrasing variants all clear a populated list.
	phrases := []string{
		"clear shopping list",
		"Clear the shopping list!",
		"CLEAR MY SHOPPING LIST?",
		"shopping list clear",
		"empty shopping list",
		"empty the shopping list",
		"empty my shopping list",
		"clear list",
		"clear the list",
		"clear my list",
		"empty list",
		"empty the list",
		"empty my list",
		"clear groceries",
		"empty groceries",
	}
	for _, phrase := range phrases {
		if _, err := f.responder.Respond(ctx, f.principal, "add eggs"); err != nil {
			t.Fatalf("add eggs before %q: %v", phrase, err)
		}
		reply, err := f.responder.Respond(ctx, f.principal, phrase)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", phrase, err)
		}
		if reply != "Cleared your shopping list." {
			t.Fatalf("Respond(%q) = %q, want %q", phrase, reply, "Cleared your shopping list.")
		}
		view, err := f.responder.Respond(ctx, f.principal, "shopping list")
		if err != nil || view != "Your shopping list is empty." {
			t.Fatalf("after %q, view = %q (%v), want empty list", phrase, view, err)
		}
	}

	// Clearing an already-cleared list returns the idempotent reply.
	reply, err = f.responder.Respond(ctx, f.principal, "clear shopping list")
	if err != nil || reply != "Your shopping list is already empty." {
		t.Fatalf("second clear = %q (%v), want already empty reply", reply, err)
	}

	// Help text advertises clearing.
	help, err := f.responder.Respond(ctx, f.principal, "help")
	if err != nil || !strings.Contains(help, "clear shopping list") {
		t.Fatalf("help = %q (%v), want mention of clear shopping list", help, err)
	}
}

func TestClearCheckedShoppingListCommands(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	// Missing list -> no checked items.
	reply, err := f.responder.Respond(ctx, f.principal, "clear checked")
	if err != nil || reply != "There are no checked items on your shopping list." {
		t.Fatalf("clear checked on missing list = %q (%v)", reply, err)
	}

	// Unchecked items only -> no checked items, list unchanged.
	_, _ = f.responder.Respond(ctx, f.principal, "add eggs")
	_, _ = f.responder.Respond(ctx, f.principal, "add milk")
	reply, err = f.responder.Respond(ctx, f.principal, "clear checked")
	if err != nil || reply != "There are no checked items on your shopping list." {
		t.Fatalf("clear checked with none checked = %q (%v)", reply, err)
	}

	// Check off one item and test all phrasing variants.
	phrases := []string{
		"clear checked",
		"Clear checked items!",
		"clear bought",
		"clear completed",
		"remove checked",
		"remove checked items",
		"shopping list clear checked",
	}
	for _, phrase := range phrases {
		_, _ = f.responder.Respond(ctx, f.principal, "add butter")
		_, _ = f.responder.Respond(ctx, f.principal, "check butter")
		reply, err := f.responder.Respond(ctx, f.principal, phrase)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", phrase, err)
		}
		if reply != "Cleared checked items from your shopping list." {
			t.Fatalf("Respond(%q) = %q, want cleared checked reply", phrase, reply)
		}
		view, err := f.responder.Respond(ctx, f.principal, "shopping list")
		if err != nil {
			t.Fatalf("view after %q: %v", phrase, err)
		}
		if strings.Contains(view, "butter") {
			t.Fatalf("after %q, checked item butter still present: %q", phrase, view)
		}
		if !strings.Contains(view, "eggs") || !strings.Contains(view, "milk") {
			t.Fatalf("after %q, unchecked items missing: %q", phrase, view)
		}
	}
}

func TestClearShoppingListIsolationAndAuthorization(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	otherHH, err := f.households.CreateHousehold(ctx, "Other", "UTC", "Sam")
	if err != nil {
		t.Fatalf("create other household: %v", err)
	}
	otherMembers, err := f.households.ListMembers(ctx, otherHH.ID)
	if err != nil || len(otherMembers) == 0 {
		t.Fatalf("list other members: %v", err)
	}
	otherPrincipal := auth.Principal{HouseholdID: otherHH.ID, MemberID: otherMembers[0].ID}

	_, _ = f.responder.Respond(ctx, f.principal, "add eggs")
	_, _ = f.responder.Respond(ctx, f.principal, "check eggs")
	_, _ = f.responder.Respond(ctx, otherPrincipal, "add rice")

	// Unauthorized member from another household cannot clear f.hh's list.
	unauth := auth.Principal{HouseholdID: f.hh.ID, MemberID: otherMembers[0].ID}
	for _, cmd := range []string{"clear shopping list", "clear checked"} {
		reply, err := f.responder.Respond(ctx, unauth, cmd)
		if err != nil {
			t.Fatalf("unauth %q error: %v", cmd, err)
		}
		if !strings.Contains(strings.ToLower(reply), "permission") {
			t.Fatalf("unauth %q reply = %q, want permission denied", cmd, reply)
		}
	}
	if view, _ := f.responder.Respond(ctx, f.principal, "shopping list"); !strings.Contains(view, "eggs") {
		t.Fatalf("unauthorized clear modified household A list: %q", view)
	}

	// Clearing household A does not affect household B.
	if reply, err := f.responder.Respond(ctx, f.principal, "clear shopping list"); err != nil || reply != "Cleared your shopping list." {
		t.Fatalf("authorized clear = %q (%v)", reply, err)
	}
	if view, _ := f.responder.Respond(ctx, otherPrincipal, "shopping list"); !strings.Contains(view, "rice") {
		t.Fatalf("clearing household A affected household B: %q", view)
	}
}

func TestLLMFallbackExposesActionableSecretSafeErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("household missing env secret includes actionable cause", func(t *testing.T) {
		f := newResponderFixture(t)
		configs := llm.NewProviderConfigs(f.db, nil)
		if err := configs.Save(ctx, f.hh.ID, llm.ProviderConfig{
			Provider: "custom",
			BaseURL:  "http://localhost:8080/v1",
			Model:    "chat",
			APIKey:   "env:UNSET_HOUSEHOLD_DUMMY_KEY",
		}); err != nil {
			t.Fatalf("save provider: %v", err)
		}
		f.responder.WithProviderConfigs(configs)

		reply, err := f.responder.Respond(ctx, f.principal, "plan dinners for this week")
		if err != nil {
			t.Fatalf("Respond: %v", err)
		}
		if !strings.Contains(reply, "API key secret is unavailable") || !strings.Contains(reply, "env:UNSET_HOUSEHOLD_DUMMY_KEY") {
			t.Fatalf("reply = %q, want actionable missing secret cause", reply)
		}
	})

	t.Run("deployment missing secret does not leak operator api_key_ref", func(t *testing.T) {
		f := newResponderFixture(t)
		dep := &llm.ProviderConfig{
			Provider: "openai",
			BaseURL:  "http://localhost:8080/v1",
			Model:    "gpt-4o-mini",
			APIKey:   "env:SECRET_OPERATOR_UNSET_KEY",
		}
		configs := llm.NewProviderConfigs(f.db, dep)
		f.responder.WithProviderConfigs(configs)

		reply, err := f.responder.Respond(ctx, f.principal, "plan dinners for this week")
		if err != nil {
			t.Fatalf("Respond: %v", err)
		}
		if !strings.Contains(reply, "deployment's API key secret is unavailable") {
			t.Fatalf("reply = %q, want generic deployment secret unavailable message", reply)
		}
		if strings.Contains(reply, "SECRET_OPERATOR_UNSET_KEY") {
			t.Fatalf("reply leaked deployment api_key_ref: %q", reply)
		}
	})
}

func TestConfirmPlanRequiresDraftAndPreventsDuplicateConfirmation(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	// Fresh household with no draft plan.
	emptyHH, err := f.households.CreateHousehold(ctx, "Empty Home", "UTC", "Taylor")
	if err != nil {
		t.Fatalf("create empty household: %v", err)
	}
	members, err := f.households.ListMembers(ctx, emptyHH.ID)
	if err != nil || len(members) == 0 {
		t.Fatalf("list members: %v", err)
	}
	emptyPrincipal := auth.Principal{HouseholdID: emptyHH.ID, MemberID: members[0].ID}

	reply, err := f.responder.Respond(ctx, emptyPrincipal, "confirm plan")
	if err != nil {
		t.Fatalf("confirm without draft error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "no draft plan") {
		t.Fatalf("confirm without draft reply = %q, want no draft plan explanation", reply)
	}

	// Household with a draft plan: first confirmation succeeds, second reports already confirmed.
	reply, err = f.responder.Respond(ctx, f.principal, "confirm plan")
	if err != nil {
		t.Fatalf("first confirm error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "plan is confirmed") {
		t.Fatalf("first confirm reply = %q, want plan is confirmed", reply)
	}

	reply, err = f.responder.Respond(ctx, f.principal, "confirm plan")
	if err != nil {
		t.Fatalf("second confirm error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "already confirmed") {
		t.Fatalf("second confirm reply = %q, want already confirmed", reply)
	}

	// Revising the draft allows confirming the updated plan.
	if _, err := f.responder.Respond(ctx, f.principal, "replace 2026-04-21 with Veggie Tacos"); err != nil {
		t.Fatalf("replace error: %v", err)
	}
	reply, err = f.responder.Respond(ctx, f.principal, "confirm plan")
	if err != nil {
		t.Fatalf("confirm after revise error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "plan is confirmed") {
		t.Fatalf("confirm after revise reply = %q, want plan is confirmed", reply)
	}
}

func TestAwayRejectsPastDatesAndHandlesDuplicates(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)
	f.responder.WithNow(func() time.Time {
		return time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	})

	// Past date is rejected and not persisted.
	reply, err := f.responder.Respond(ctx, f.principal, "away 2020-01-01")
	if err != nil {
		t.Fatalf("past away error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "past date") {
		t.Fatalf("past away reply = %q, want past date rejection", reply)
	}
	away, err := f.households.ListAwayNights(ctx, f.hh.ID, "2020-01-01", "2020-01-01")
	if err != nil || len(away) != 0 {
		t.Fatalf("past away persisted = %+v (err=%v), want none", away, err)
	}

	// Future date succeeds on first call and reports already marked on second call.
	reply, err = f.responder.Respond(ctx, f.principal, "away 2026-12-18")
	if err != nil {
		t.Fatalf("first away error: %v", err)
	}
	if !strings.Contains(reply, "marked you away on 2026-12-18") {
		t.Fatalf("first away reply = %q, want confirmation", reply)
	}

	reply, err = f.responder.Respond(ctx, f.principal, "away 2026-12-18")
	if err != nil {
		t.Fatalf("duplicate away error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "already marked away") {
		t.Fatalf("duplicate away reply = %q, want already marked away", reply)
	}

	// Past date via LLM mark_away fallback is also rejected and not persisted.
	f.responder.WithProvider(&fakeLLMProvider{
		classify: func(_ context.Context, req llm.IntentRequest) (llm.Intent, error) {
			return llm.Intent{
				Kind:     llm.IntentMarkAway,
				MemberID: req.Sender.ID,
				Nights:   []string{"2020-01-01"},
			}, nil
		},
	})
	reply, err = f.responder.Respond(ctx, f.principal, "I was away on New Year's Day 2020")
	if err != nil {
		t.Fatalf("llm past away error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "past date") {
		t.Fatalf("llm past away reply = %q, want past date rejection", reply)
	}
	away, err = f.households.ListAwayNights(ctx, f.hh.ID, "2020-01-01", "2020-01-01")
	if err != nil || len(away) != 0 {
		t.Fatalf("llm past away persisted = %+v (err=%v), want none", away, err)
	}
}

func TestShoppingListAddDedupesAndCheckHandlesAlreadyChecked(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	reply, err := f.responder.Respond(ctx, f.principal, "add milk")
	if err != nil || reply != `Added "milk" to your shopping list.` {
		t.Fatalf("first add milk = %q (%v)", reply, err)
	}

	reply, err = f.responder.Respond(ctx, f.principal, "add Milk")
	if err != nil || reply != `Updated "milk" on your shopping list (quantity: 2).` {
		t.Fatalf("second add Milk = %q (%v)", reply, err)
	}

	view, err := f.responder.Respond(ctx, f.principal, "shopping list")
	if err != nil {
		t.Fatalf("view list error: %v", err)
	}
	if strings.Count(strings.ToLower(view), "milk") != 1 || !strings.Contains(view, "(2)") {
		t.Fatalf("shopping list = %q, want single merged milk row with (2)", view)
	}

	reply, err = f.responder.Respond(ctx, f.principal, "check milk")
	if err != nil || reply != `Checked off "milk" on your shopping list.` {
		t.Fatalf("first check milk = %q (%v)", reply, err)
	}

	reply, err = f.responder.Respond(ctx, f.principal, "check milk")
	if err != nil || reply != `"milk" is already checked off on your shopping list.` {
		t.Fatalf("second check milk = %q (%v)", reply, err)
	}
}

func TestBareAddAndRecipeCommandsPromptSpecifically(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)

	for _, cmd := range []string{"add", "ADD", "shopping list add"} {
		reply, err := f.responder.Respond(ctx, f.principal, cmd)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", cmd, err)
		}
		if strings.Contains(reply, "I didn't understand") || !strings.Contains(strings.ToLower(reply), "what item to add") {
			t.Fatalf("Respond(%q) = %q, want targeted add prompt", cmd, reply)
		}
	}

	for _, cmd := range []string{"recipe", "RECIPE", "view recipe", "show recipe"} {
		reply, err := f.responder.Respond(ctx, f.principal, cmd)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", cmd, err)
		}
		if strings.Contains(reply, "I didn't understand") || !strings.Contains(strings.ToLower(reply), "name the recipe") {
			t.Fatalf("Respond(%q) = %q, want targeted recipe prompt", cmd, reply)
		}
	}
}

func TestDeterministicCreatePlanCommandsAndHardConstraints(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)
	fixedNow := time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC)
	f.responder.WithNow(func() time.Time { return fixedNow })

	// Add a hard allergy constraint (peanuts) for the member.
	if _, err := f.households.AddPreference(
		ctx, f.hh.ID, f.creator.ID, sql.NullInt16{}, "peanuts",
		household.Allergy, household.Hard,
	); err != nil {
		t.Fatalf("AddPreference: %v", err)
	}

	// Add a stored recipe that conflicts with peanuts (must be excluded) and one that is safe.
	if _, err := f.recipes.Create(ctx, f.hh.ID, recipe.Recipe{
		Title:        "Peanut Satay Noodles",
		Description:  "Spicy peanut sauce noodles",
		Portions:     2,
		Ingredients:  []recipe.Ingredient{{Name: "peanuts", Quantity: 100, Unit: "g"}},
		Instructions: []string{"Cook and toss."},
		Conflicts:    []string{"peanuts"},
		Source:       recipe.Source{Type: recipe.Manual},
	}); err != nil {
		t.Fatalf("Create peanut recipe: %v", err)
	}
	if _, err := f.recipes.Create(ctx, f.hh.ID, recipe.Recipe{
		Title:        "Household Lemon Chicken",
		Description:  "Stored household favorite",
		Portions:     2,
		Ingredients:  []recipe.Ingredient{{Name: "chicken", Quantity: 400, Unit: "g"}},
		Instructions: []string{"Roast with lemon."},
		Satisfies:    []string{"gluten-free"},
		Source:       recipe.Source{Type: recipe.Manual},
	}); err != nil {
		t.Fatalf("Create safe recipe: %v", err)
	}

	for _, cmd := range []string{"plan week", "generate plan", "new plan", "create plan"} {
		reply, err := f.responder.Respond(ctx, f.principal, cmd)
		if err != nil {
			t.Fatalf("Respond(%q) error: %v", cmd, err)
		}
		if !strings.Contains(reply, "Current draft plan:") {
			t.Fatalf("Respond(%q) = %q, want formatted draft plan", cmd, reply)
		}
		if !strings.Contains(reply, "2026-04-20") || !strings.Contains(reply, "2026-04-26") {
			t.Fatalf("Respond(%q) = %q, want 7-night range 2026-04-20..2026-04-26", cmd, reply)
		}
		if strings.Contains(reply, "Peanut Satay Noodles") {
			t.Fatalf("Respond(%q) included peanut-conflicting meal: %q", cmd, reply)
		}

		dinners, err := f.households.DraftDinners(ctx, f.hh.ID)
		if err != nil {
			t.Fatalf("DraftDinners after %q: %v", cmd, err)
		}
		if len(dinners) != 7 {
			t.Fatalf("DraftDinners after %q = %d, want 7", cmd, len(dinners))
		}
	}

	// Non-member is denied by AuthorizeMember.
	outsider := auth.Principal{HouseholdID: f.hh.ID, MemberID: "non-member-id"}
	reply, err := f.responder.Respond(ctx, outsider, "plan week")
	if err != nil {
		t.Fatalf("outsider plan week error: %v", err)
	}
	if !strings.Contains(strings.ToLower(reply), "couldn't find that person in your household") {
		t.Fatalf("outsider plan week reply = %q, want member-not-found denial", reply)
	}
}

func TestLLMFallbackCreatePlanIntent(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)
	fixedNow := time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC)
	f.responder.WithNow(func() time.Time { return fixedNow })

	var capturedReq llm.IntentRequest
	f.responder.WithProvider(&fakeLLMProvider{
		classify: func(_ context.Context, req llm.IntentRequest) (llm.Intent, error) {
			capturedReq = req
			return llm.Intent{
				Kind:    llm.IntentCreatePlan,
				Request: "for 2 people, vegetarian on weekdays",
			}, nil
		},
	})

	reply, err := f.responder.Respond(ctx, f.principal, "plan dinners for this week for 2 people, vegetarian on weekdays")
	if err != nil {
		t.Fatalf("Respond error: %v", err)
	}
	if capturedReq.Today != "2026-04-20" {
		t.Fatalf("captured Today = %q, want 2026-04-20", capturedReq.Today)
	}
	if !strings.Contains(reply, "Current draft plan:") {
		t.Fatalf("LLM create_plan reply = %q, want formatted draft plan", reply)
	}
	dinners, err := f.households.DraftDinners(ctx, f.hh.ID)
	if err != nil {
		t.Fatalf("DraftDinners: %v", err)
	}
	if len(dinners) != 7 {
		t.Fatalf("DraftDinners count = %d, want 7", len(dinners))
	}
}

func TestNoProviderNaturalLanguageOnboardingMessage(t *testing.T) {
	ctx := context.Background()
	f := newResponderFixture(t)
	// No provider configured (both nil resolver and ErrProviderNotConfigured).
	configs := llm.NewProviderConfigs(f.db, nil)
	f.responder.WithProviderConfigs(configs)

	reply, err := f.responder.Respond(ctx, f.principal, "plan dinners for this week for 2 people")
	if err != nil {
		t.Fatalf("Respond error: %v", err)
	}
	if !strings.Contains(reply, "Model") {
		t.Fatalf("no-provider reply = %q, want guidance pointing to Model settings", reply)
	}
	if !strings.Contains(reply, "plan week") {
		t.Fatalf("no-provider reply = %q, want guidance mentioning plan week", reply)
	}
}
