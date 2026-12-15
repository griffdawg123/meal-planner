package recipe_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/recipe"
	_ "modernc.org/sqlite"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })

	if err := db.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	return database
}

func seedHousehold(t *testing.T, database *sql.DB, name, founder string) household.Household {
	t.Helper()
	h, err := household.NewService(database).CreateHousehold(context.Background(), name, "Australia/Sydney", founder)
	if err != nil {
		t.Fatalf("create household %q: %v", name, err)
	}
	return h
}

func TestServiceCreateAndGet(t *testing.T) {
	ctx := context.Background()
	database := newTestDB(t)
	h := seedHousehold(t, database, "Home", "Alice")
	svc := recipe.NewService(database)

	tests := []struct {
		name  string
		input recipe.Recipe
		want  recipe.Recipe
	}{
		{
			name: "manual recipe with tags and description",
			input: recipe.Recipe{
				Title:       "  Fried rice  ",
				Description: "  Weeknight leftover rice stir-fry  ",
				Portions:    4,
				Ingredients: []recipe.Ingredient{
					{Name: "  rice ", Quantity: 400, Unit: " g "},
					{Name: "egg", Quantity: 2},
				},
				Instructions: []string{"  Cook the rice. ", "Fry the egg."},
				Satisfies:    []string{" quick ", "budget", "quick"},
				Conflicts:    []string{"egg"},
				Source:       recipe.Source{Type: recipe.Manual},
			},
			want: recipe.Recipe{
				HouseholdID: h.ID,
				Title:       "Fried rice",
				Description: "Weeknight leftover rice stir-fry",
				Portions:    4,
				Ingredients: []recipe.Ingredient{
					{Name: "rice", Quantity: 400, Unit: "g"},
					{Name: "egg", Quantity: 2},
				},
				Instructions: []string{"Cook the rice.", "Fry the egg."},
				Satisfies:    []string{"budget", "quick"},
				Conflicts:    []string{"egg"},
				Source:       recipe.Source{Type: recipe.Manual},
			},
		},
		{
			name: "imported recipe with author",
			input: recipe.Recipe{
				Title:        "Tomato pasta",
				Portions:     2,
				Ingredients:  []recipe.Ingredient{{Name: "pasta", Quantity: 200, Unit: "g"}},
				Instructions: []string{"Boil pasta."},
				Source: recipe.Source{
					Type:      recipe.Imported,
					SourceURL: "https://example.com/pasta",
					Author:    "Nonno",
				},
			},
			want: recipe.Recipe{
				HouseholdID:  h.ID,
				Title:        "Tomato pasta",
				Portions:     2,
				Ingredients:  []recipe.Ingredient{{Name: "pasta", Quantity: 200, Unit: "g"}},
				Instructions: []string{"Boil pasta."},
				Source: recipe.Source{
					Type:      recipe.Imported,
					SourceURL: "https://example.com/pasta",
					Author:    "Nonno",
				},
			},
		},
		{
			name: "generated recipe",
			input: recipe.Recipe{
				Title:        "Mushroom risotto",
				Portions:     3,
				Ingredients:  []recipe.Ingredient{{Name: "arborio rice", Quantity: 300, Unit: "g"}},
				Instructions: []string{"Simmer with stock."},
				Satisfies:    []string{"vegetarian"},
				Source: recipe.Source{
					Type:        recipe.Generated,
					Model:       "openai/gpt-4o",
					GeneratedAt: "2026-12-15T06:00:00Z",
				},
			},
			want: recipe.Recipe{
				HouseholdID:  h.ID,
				Title:        "Mushroom risotto",
				Portions:     3,
				Ingredients:  []recipe.Ingredient{{Name: "arborio rice", Quantity: 300, Unit: "g"}},
				Instructions: []string{"Simmer with stock."},
				Satisfies:    []string{"vegetarian"},
				Source: recipe.Source{
					Type:        recipe.Generated,
					Model:       "openai/gpt-4o",
					GeneratedAt: "2026-12-15T06:00:00Z",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			created, err := svc.Create(ctx, h.ID, tt.input)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if created.ID == "" {
				t.Fatal("Create returned empty ID")
			}
			if created.CreatedAt == "" || created.UpdatedAt == "" {
				t.Fatalf("expected non-empty timestamps, got created=%q updated=%q", created.CreatedAt, created.UpdatedAt)
			}

			got, err := svc.Get(ctx, h.ID, created.ID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			tt.want.ID = created.ID
			tt.want.CreatedAt = created.CreatedAt
			tt.want.UpdatedAt = created.UpdatedAt
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Get mismatch:\ngot:  %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

func TestServiceCreateValidationAndErrors(t *testing.T) {
	ctx := context.Background()
	database := newTestDB(t)
	h := seedHousehold(t, database, "Home", "Alice")
	svc := recipe.NewService(database)

	invalid := manualRecipe()
	invalid.Title = "   "
	if _, err := svc.Create(ctx, h.ID, invalid); !errors.Is(err, recipe.ErrInvalidInput) {
		t.Errorf("blank title: got %v, want ErrInvalidInput", err)
	}

	blankTag := manualRecipe()
	blankTag.Satisfies = []string{" "}
	if _, err := svc.Create(ctx, h.ID, blankTag); !errors.Is(err, recipe.ErrInvalidInput) {
		t.Errorf("blank satisfies tag: got %v, want ErrInvalidInput", err)
	}

	if _, err := svc.Create(ctx, "no-such-household", manualRecipe()); !errors.Is(err, recipe.ErrHouseholdNotFound) {
		t.Errorf("unknown household: got %v, want ErrHouseholdNotFound", err)
	}
}

func TestServiceList(t *testing.T) {
	ctx := context.Background()
	database := newTestDB(t)
	h := seedHousehold(t, database, "Home", "Alice")
	svc := recipe.NewService(database)

	empty, err := svc.List(ctx, h.ID)
	if err != nil {
		t.Fatalf("List empty: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("List empty: got %#v, want empty non-nil slice", empty)
	}

	first, err := svc.Create(ctx, h.ID, manualRecipe())
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	secondInput := manualRecipe()
	secondInput.Title = "Green curry"
	secondInput.Satisfies = []string{"Thai"}
	second, err := svc.Create(ctx, h.ID, secondInput)
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}

	listed, err := svc.List(ctx, h.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("List count: got %d, want 2", len(listed))
	}
	byID := map[string]recipe.Recipe{listed[0].ID: listed[0], listed[1].ID: listed[1]}
	if !reflect.DeepEqual(byID[first.ID], first) {
		t.Errorf("first recipe mismatch:\ngot:  %+v\nwant: %+v", byID[first.ID], first)
	}
	if !reflect.DeepEqual(byID[second.ID], second) {
		t.Errorf("second recipe mismatch:\ngot:  %+v\nwant: %+v", byID[second.ID], second)
	}

	if _, err := svc.List(ctx, "no-such-household"); !errors.Is(err, recipe.ErrHouseholdNotFound) {
		t.Errorf("List unknown household: got %v, want ErrHouseholdNotFound", err)
	}
}

func TestServiceUpdate(t *testing.T) {
	ctx := context.Background()
	database := newTestDB(t)
	h := seedHousehold(t, database, "Home", "Alice")
	svc := recipe.NewService(database)

	created, err := svc.Create(ctx, h.ID, manualRecipe())
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	updatedInput := recipe.Recipe{
		Title:        "Spicy fried rice",
		Description:  "With chilli oil",
		Portions:     6,
		Ingredients:  []recipe.Ingredient{{Name: "jasmine rice", Quantity: 600, Unit: "g"}},
		Instructions: []string{"Cook rice.", "Toss with chilli oil.", "Serve hot."},
		Satisfies:    []string{"spicy"},
		Conflicts:    []string{"mild"},
		Source: recipe.Source{
			Type:      recipe.Imported,
			SourceURL: "https://example.com/spicy-fried-rice",
		},
	}
	updated, err := svc.Update(ctx, h.ID, created.ID, updatedInput)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.ID != created.ID || updated.HouseholdID != h.ID {
		t.Errorf("Update changed identity: got id=%q household=%q", updated.ID, updated.HouseholdID)
	}
	if updated.CreatedAt != created.CreatedAt {
		t.Errorf("Update changed CreatedAt: got %q, want %q", updated.CreatedAt, created.CreatedAt)
	}
	if updated.Title != "Spicy fried rice" || updated.Description != "With chilli oil" || updated.Portions != 6 {
		t.Errorf("Update scalar fields mismatch: %+v", updated)
	}
	if !reflect.DeepEqual(updated.Ingredients, updatedInput.Ingredients) {
		t.Errorf("Update ingredients: got %+v, want %+v", updated.Ingredients, updatedInput.Ingredients)
	}
	if !reflect.DeepEqual(updated.Instructions, updatedInput.Instructions) {
		t.Errorf("Update instructions: got %+v, want %+v", updated.Instructions, updatedInput.Instructions)
	}
	if !reflect.DeepEqual(updated.Satisfies, []string{"spicy"}) || !reflect.DeepEqual(updated.Conflicts, []string{"mild"}) {
		t.Errorf("Update tags: got satisfies=%v conflicts=%v", updated.Satisfies, updated.Conflicts)
	}

	if _, err := svc.Update(ctx, h.ID, "missing-id", updatedInput); !errors.Is(err, recipe.ErrNotFound) {
		t.Errorf("Update missing recipe: got %v, want ErrNotFound", err)
	}
	bad := updatedInput
	bad.Portions = 0
	if _, err := svc.Update(ctx, h.ID, created.ID, bad); !errors.Is(err, recipe.ErrInvalidInput) {
		t.Errorf("Update invalid recipe: got %v, want ErrInvalidInput", err)
	}
}

func TestServiceDelete(t *testing.T) {
	ctx := context.Background()
	database := newTestDB(t)
	h := seedHousehold(t, database, "Home", "Alice")
	svc := recipe.NewService(database)

	r := manualRecipe()
	r.Satisfies = []string{"quick"}
	created, err := svc.Create(ctx, h.ID, r)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := svc.Delete(ctx, h.ID, created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := svc.Get(ctx, h.ID, created.ID); !errors.Is(err, recipe.ErrNotFound) {
		t.Errorf("Get after Delete: got %v, want ErrNotFound", err)
	}
	if err := svc.Delete(ctx, h.ID, created.ID); !errors.Is(err, recipe.ErrNotFound) {
		t.Errorf("second Delete: got %v, want ErrNotFound", err)
	}

	for _, table := range []string{"recipe", "recipe_ingredient", "recipe_instruction", "recipe_tag"} {
		var count int
		if err := database.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Errorf("table %s remaining rows after Delete: got %d, want 0", table, count)
		}
	}
}

func TestServiceCrossHouseholdIsolation(t *testing.T) {
	ctx := context.Background()
	database := newTestDB(t)
	h1 := seedHousehold(t, database, "Household A", "Alice")
	h2 := seedHousehold(t, database, "Household B", "Bob")
	svc := recipe.NewService(database)

	created, err := svc.Create(ctx, h1.ID, manualRecipe())
	if err != nil {
		t.Fatalf("Create in h1: %v", err)
	}

	if _, err := svc.Get(ctx, h2.ID, created.ID); !errors.Is(err, recipe.ErrNotFound) {
		t.Errorf("cross-household Get: got %v, want ErrNotFound", err)
	}

	h2Recipes, err := svc.List(ctx, h2.ID)
	if err != nil {
		t.Fatalf("List h2: %v", err)
	}
	if len(h2Recipes) != 0 {
		t.Errorf("cross-household List: got %d recipes, want 0", len(h2Recipes))
	}

	hijack := manualRecipe()
	hijack.Title = "Hijacked"
	if _, err := svc.Update(ctx, h2.ID, created.ID, hijack); !errors.Is(err, recipe.ErrNotFound) {
		t.Errorf("cross-household Update: got %v, want ErrNotFound", err)
	}

	if err := svc.Delete(ctx, h2.ID, created.ID); !errors.Is(err, recipe.ErrNotFound) {
		t.Errorf("cross-household Delete: got %v, want ErrNotFound", err)
	}

	stillThere, err := svc.Get(ctx, h1.ID, created.ID)
	if err != nil {
		t.Fatalf("Get from h1 after cross-household attempts: %v", err)
	}
	if stillThere.Title != created.Title {
		t.Errorf("h1 recipe was modified: got %q, want %q", stillThere.Title, created.Title)
	}
}

func TestDeleteHouseholdCascadesRecipes(t *testing.T) {
	ctx := context.Background()
	database := newTestDB(t)
	hSvc := household.NewService(database)
	rSvc := recipe.NewService(database)

	h1 := seedHousehold(t, database, "Target", "Alice")
	h2 := seedHousehold(t, database, "Keep", "Bob")

	r := manualRecipe()
	r.Satisfies = []string{"quick"}
	r.Conflicts = []string{"egg"}
	if _, err := rSvc.Create(ctx, h1.ID, r); err != nil {
		t.Fatalf("Create in h1: %v", err)
	}
	kept, err := rSvc.Create(ctx, h2.ID, r)
	if err != nil {
		t.Fatalf("Create in h2: %v", err)
	}

	if err := hSvc.DeleteHousehold(ctx, h1.ID); err != nil {
		t.Fatalf("DeleteHousehold(h1): %v", err)
	}

	got, err := rSvc.Get(ctx, h2.ID, kept.ID)
	if err != nil {
		t.Fatalf("Get h2 recipe after deleting h1: %v", err)
	}
	if !reflect.DeepEqual(got, kept) {
		t.Errorf("h2 recipe changed:\ngot:  %+v\nwant: %+v", got, kept)
	}

	var count int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM recipe WHERE household_id = ?`, h1.ID).Scan(&count); err != nil {
		t.Fatalf("count h1 recipes: %v", err)
	}
	if count != 0 {
		t.Errorf("h1 recipes remaining: got %d, want 0", count)
	}
}
