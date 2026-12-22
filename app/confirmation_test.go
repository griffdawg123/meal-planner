package app_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"

	"github.com/griffdawg123/meal-planner/app"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/shoppinglist"
)

type stubLLMProvider struct {
	mu       sync.Mutex
	requests []llm.RecipeRequest
	fn       func(ctx context.Context, req llm.RecipeRequest) (llm.Recipe, error)
}

func (s *stubLLMProvider) GenerateRecipe(ctx context.Context, req llm.RecipeRequest) (llm.Recipe, error) {
	s.mu.Lock()
	s.requests = append(s.requests, req)
	fn := s.fn
	s.mu.Unlock()
	return fn(ctx, req)
}

func (s *stubLLMProvider) ClassifyIntent(_ context.Context, _ llm.IntentRequest) (llm.Intent, error) {
	return llm.Intent{Kind: llm.IntentUnknown}, nil
}

func (s *stubLLMProvider) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func TestPlanConfirmationEndToEnd(t *testing.T) {
	t.Run("reuses suitable stored recipe, falls back to LLM with away-adjusted portions, builds combined shopping list excluding staples, and avoids double-generation", func(t *testing.T) {
		ctx := context.Background()
		provider := &stubLLMProvider{
			fn: func(_ context.Context, req llm.RecipeRequest) (llm.Recipe, error) {
				return llm.Recipe{
					Title:    req.Dinner.Title,
					Portions: req.Portions,
					Ingredients: []llm.Ingredient{
						{Name: "tomato", Quantity: 2, Unit: "cans"},
						{Name: "Chickpeas", Quantity: 400, Unit: "g"},
						{Name: "Salt", Quantity: 1, Unit: "tsp"},
					},
					Steps:     []string{"Simmer chickpeas and tomatoes for 20 minutes."},
					Satisfies: []string{"vegan"},
				}, nil
			},
		}
		application := app.NewWithLLM(newTestDatabase(t), &recordingSender{}, provider)

		hh, err := application.Households.CreateHousehold(ctx, "Home", "Australia/Sydney", "Alice")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		bob, err := application.Households.AddMember(ctx, hh.ID, "Bob")
		if err != nil {
			t.Fatalf("add member: %v", err)
		}
		// Bob is away on night 2, so night 2 should request 1 portion.
		if err := application.Households.RecordAwayNights(ctx, hh.ID, bob.ID, "2026-10-06"); err != nil {
			t.Fatalf("record away nights: %v", err)
		}
		if _, err := application.Households.AddStaple(ctx, hh.ID, "salt"); err != nil {
			t.Fatalf("add staple salt: %v", err)
		}
		if _, err := application.Households.AddStaple(ctx, hh.ID, "Olive Oil"); err != nil {
			t.Fatalf("add staple olive oil: %v", err)
		}

		// Store a reusable recipe for night 1 ("Pasta").
		storedPasta, err := application.Recipes.Create(ctx, hh.ID, recipe.Recipe{
			Title:    "Pasta",
			Portions: 2,
			Ingredients: []recipe.Ingredient{
				{Name: "Tomatoes", Quantity: 1, Unit: "cans"},
				{Name: "Spaghetti", Quantity: 250, Unit: "g"},
				{Name: "olive oil", Quantity: 2, Unit: "tbsp"},
			},
			Instructions: []string{"Boil pasta and toss with tomato sauce."},
			Source:       recipe.Source{Type: recipe.Manual},
		})
		if err != nil {
			t.Fatalf("create stored recipe: %v", err)
		}

		// Draft a 2-night plan: night 1 matches stored Pasta, night 2 needs LLM generation.
		err = application.Households.ReplaceDraftDinners(ctx, hh.ID,
			household.DraftDinner{Night: "2026-10-05", Title: "Pasta", Description: "Quick weeknight pasta."},
			household.DraftDinner{Night: "2026-10-06", Title: "Chickpea Curry", Description: "Warm spiced curry."},
		)
		if err != nil {
			t.Fatalf("replace draft dinners: %v", err)
		}

		// Confirm via Planner.ConfirmPlan so the wired PlanConfirmedEvents subscriber runs.
		if err := application.Planner.ConfirmPlan(ctx, hh.ID, hh.CreatorID); err != nil {
			t.Fatalf("ConfirmPlan: got %v, want nil", err)
		}

		plan, ok := application.Confirmations.Latest(hh.ID)
		if !ok {
			t.Fatalf("expected Latest confirmed plan to be stored")
		}
		if plan.Week != "2026-10-05" || len(plan.Dinners) != 2 {
			t.Fatalf("confirmed plan summary: week=%q dinners=%d", plan.Week, len(plan.Dinners))
		}
		if plan.Dinners[0].Resolution != app.RecipeReused || plan.Dinners[0].Recipe.ID != storedPasta.ID {
			t.Errorf("night 1: got resolution=%q id=%q, want reused %q", plan.Dinners[0].Resolution, plan.Dinners[0].Recipe.ID, storedPasta.ID)
		}
		if plan.Dinners[1].Resolution != app.RecipeGenerated || plan.Dinners[1].Recipe.ID == "" {
			t.Errorf("night 2: got resolution=%q id=%q, want generated with ID", plan.Dinners[1].Resolution, plan.Dinners[1].Recipe.ID)
		}
		if provider.callCount() != 1 || provider.requests[0].Portions != 1 {
			t.Errorf("LLM requests: count=%d portions=%v, want count=1 portions=1", provider.callCount(), provider.requests)
		}

		// Verify combined shopping list:
		// - Tomatoes combined across both nights: 1 + 2 = 3 cans with 2 sources.
		// - Spaghetti: 250 g (1 source).
		// - Chickpeas: 400 g (1 source).
		// - Salt and Olive Oil excluded as staples.
		if plan.ShoppingList.Status != shoppinglist.ListOpen || plan.ShoppingList.Week != "2026-10-05" {
			t.Fatalf("shopping list header: got %+v", plan.ShoppingList)
		}
		if len(plan.ShoppingList.Items) != 3 {
			t.Fatalf("shopping list items: got %d (%+v), want 3", len(plan.ShoppingList.Items), plan.ShoppingList.Items)
		}
		var tomatoes *shoppinglist.Item
		for i := range plan.ShoppingList.Items {
			if plan.ShoppingList.Items[i].Name == "Tomatoes" || plan.ShoppingList.Items[i].Name == "tomato" {
				tomatoes = &plan.ShoppingList.Items[i]
				break
			}
		}
		if tomatoes == nil || tomatoes.Quantity != 3 || tomatoes.Unit != "can" || len(tomatoes.Sources) != 2 {
			t.Errorf("combined tomatoes item: got %+v, want 3 can with 2 sources (all items: %+v)", tomatoes, plan.ShoppingList.Items)
		}

		// Confirming the same draft again must not double-generate.
		if err := application.Planner.ConfirmPlan(ctx, hh.ID, hh.CreatorID); err != nil {
			t.Fatalf("second ConfirmPlan: got %v, want nil", err)
		}
		if provider.callCount() != 1 {
			t.Errorf("LLM call count after second confirmation: got %d, want 1", provider.callCount())
		}
	})

	t.Run("enforces hard constraints for both stored recipe matching and LLM validation", func(t *testing.T) {
		ctx := context.Background()
		var generatedConflicts []string
		provider := &stubLLMProvider{
			fn: func(_ context.Context, req llm.RecipeRequest) (llm.Recipe, error) {
				return llm.Recipe{
					Title:    req.Dinner.Title,
					Portions: req.Portions,
					Ingredients: []llm.Ingredient{
						{Name: "Rice noodles", Quantity: 200, Unit: "g"},
					},
					Steps:     []string{"Stir-fry noodles."},
					Conflicts: generatedConflicts,
				}, nil
			},
		}
		application := app.NewWithLLM(newTestDatabase(t), &recordingSender{}, provider)

		hh, err := application.Households.CreateHousehold(ctx, "Home", "Australia/Sydney", "Alice")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if _, err := application.Households.AddPreference(ctx, hh.ID, hh.CreatorID, sql.NullInt16{}, "peanuts", household.Allergy, household.Hard); err != nil {
			t.Fatalf("add hard allergy: %v", err)
		}

		// Stored Pad Thai conflicts with peanuts, so it must NOT be reused.
		if _, err := application.Recipes.Create(ctx, hh.ID, recipe.Recipe{
			Title:        "Pad Thai",
			Portions:     1,
			Ingredients:  []recipe.Ingredient{{Name: "Peanuts", Quantity: 50, Unit: "g"}},
			Instructions: []string{"Top with crushed peanuts."},
			Conflicts:    []string{"peanuts"},
			Source:       recipe.Source{Type: recipe.Manual},
		}); err != nil {
			t.Fatalf("create conflicting stored recipe: %v", err)
		}
		if err := application.Households.ReplaceDraftDinners(ctx, hh.ID, household.DraftDinner{
			Night: "2026-10-05", Title: "Pad Thai", Description: "Noodles.",
		}); err != nil {
			t.Fatalf("replace draft dinners: %v", err)
		}

		// First: LLM also returns a peanut-conflicting recipe -> ValidateRecipe must reject it.
		generatedConflicts = []string{"peanuts"}
		if _, err := application.Confirmations.Confirm(ctx, hh.ID, hh.CreatorID); !errors.Is(err, llm.ErrInvalidResponse) {
			t.Fatalf("Confirm with unsafe LLM recipe: got %v, want ErrInvalidResponse", err)
		}

		// Second: LLM returns a peanut-free recipe -> confirmation succeeds with generated recipe.
		generatedConflicts = nil
		plan, err := application.Confirmations.Confirm(ctx, hh.ID, hh.CreatorID)
		if err != nil {
			t.Fatalf("Confirm with safe LLM recipe: got %v, want nil", err)
		}
		if plan.Dinners[0].Resolution != app.RecipeGenerated {
			t.Errorf("resolution: got %q, want %q", plan.Dinners[0].Resolution, app.RecipeGenerated)
		}
	})

	t.Run("fails cleanly when no stored recipe matches and no LLM provider is configured", func(t *testing.T) {
		ctx := context.Background()
		application := app.New(newTestDatabase(t), &recordingSender{})

		hh, err := application.Households.CreateHousehold(ctx, "Home", "Australia/Sydney", "Alice")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if err := application.Households.ReplaceDraftDinners(ctx, hh.ID, household.DraftDinner{
			Night: "2026-10-05", Title: "Ramen", Description: "Broth and noodles.",
		}); err != nil {
			t.Fatalf("replace draft dinners: %v", err)
		}

		_, err = application.Confirmations.Confirm(ctx, hh.ID, hh.CreatorID)
		if !errors.Is(err, recipe.ErrNoSuitableRecipe) || !errors.Is(err, llm.ErrProviderNotConfigured) {
			t.Fatalf("Confirm without LLM: got %v, want wrapping ErrNoSuitableRecipe and ErrProviderNotConfigured", err)
		}
	})

	t.Run("resolves per-household provider and records model name on generated recipe", func(t *testing.T) {
		ctx := context.Background()
		provider := &stubLLMProvider{
			fn: func(_ context.Context, req llm.RecipeRequest) (llm.Recipe, error) {
				return llm.Recipe{
					Title:    req.Dinner.Title,
					Portions: req.Portions,
					Ingredients: []llm.Ingredient{
						{Name: "Noodles", Quantity: 200, Unit: "g"},
					},
					Steps: []string{"Boil noodles and serve in broth."},
				}, nil
			},
		}
		database := newTestDatabase(t)
		households := household.NewService(database)
		recipes := recipe.NewService(database)
		workflow := app.NewConfirmationWorkflow(households, recipes, nil).
			WithProviderResolver(func(_ context.Context, _ string) (llm.Provider, string, error) {
				return provider, "custom-model-v1", nil
			})

		hh, err := households.CreateHousehold(ctx, "Home", "Australia/Sydney", "Alice")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if err := households.ReplaceDraftDinners(ctx, hh.ID, household.DraftDinner{
			Night: "2026-10-05", Title: "Ramen", Description: "Broth and noodles.",
		}); err != nil {
			t.Fatalf("replace draft dinners: %v", err)
		}

		plan, err := workflow.Confirm(ctx, hh.ID, hh.CreatorID)
		if err != nil {
			t.Fatalf("Confirm with resolver: %v", err)
		}
		if plan.Dinners[0].Resolution != app.RecipeGenerated {
			t.Fatalf("resolution = %q, want %q", plan.Dinners[0].Resolution, app.RecipeGenerated)
		}
		if plan.Dinners[0].Recipe.Source.Model != "custom-model-v1" {
			t.Errorf("generated recipe source model = %q, want %q", plan.Dinners[0].Recipe.Source.Model, "custom-model-v1")
		}
	})

	t.Run("rejects confirmation by a member of another household", func(t *testing.T) {
		ctx := context.Background()
		application := app.New(newTestDatabase(t), &recordingSender{})

		hh, err := application.Households.CreateHousehold(ctx, "Home", "Australia/Sydney", "Alice")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		other, err := application.Households.CreateHousehold(ctx, "Other", "Australia/Sydney", "Eve")
		if err != nil {
			t.Fatalf("create other household: %v", err)
		}

		if _, err := application.Confirmations.Confirm(ctx, hh.ID, other.CreatorID); !errors.Is(err, household.ErrPermissionDenied) {
			t.Fatalf("Confirm by outsider: got %v, want ErrPermissionDenied", err)
		}
	})
}
