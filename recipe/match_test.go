package recipe_test

import (
	"errors"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/recipe"
)

func TestFindSuitable(t *testing.T) {
	padThaiPeanuts := recipe.Recipe{
		ID:        "r-peanuts",
		Title:     "Pad Thai",
		Satisfies: []string{"thai"},
		Conflicts: []string{"peanuts"},
	}
	padThaiSafe := recipe.Recipe{
		ID:        "r-safe",
		Title:     "Pad Thai",
		Satisfies: []string{"thai", "quick"},
		Conflicts: []string{"cilantro"},
	}
	padThaiNoCilantro := recipe.Recipe{
		ID:        "r-best",
		Title:     "Pad Thai",
		Satisfies: []string{"thai", "quick"},
	}
	beefStew := recipe.Recipe{
		ID:        "r-stew",
		Title:     "Beef Stew",
		Satisfies: []string{"comfort"},
	}

	t.Run("rejects recipes breaking hard constraints and prefers higher soft-preference score", func(t *testing.T) {
		got, err := recipe.FindSuitable(
			[]recipe.Recipe{beefStew, padThaiPeanuts, padThaiSafe, padThaiNoCilantro},
			recipe.MatchRequest{
				Dinner: household.DraftDinner{Night: "2026-10-05", Title: "pad thai"},
				HardConstraints: []household.Preference{
					{Category: household.Allergy, Kind: household.Hard, Value: "peanuts"},
				},
				SoftPreferences: []household.WeightedPreference{
					{Preference: household.Preference{Category: household.Dislike, Kind: household.Soft, Value: "cilantro"}, Weight: 4},
					{Preference: household.Preference{Category: household.Cuisine, Kind: household.Soft, Value: "thai"}, Weight: 3},
				},
			},
		)
		if err != nil {
			t.Fatalf("FindSuitable: got %v, want nil", err)
		}
		if got.ID != "r-best" {
			t.Fatalf("matched recipe: got %q, want %q", got.ID, "r-best")
		}
	})

	t.Run("avoids recent recipes and returns ErrNoSuitableRecipe when none qualify", func(t *testing.T) {
		_, err := recipe.FindSuitable(
			[]recipe.Recipe{padThaiPeanuts, padThaiSafe},
			recipe.MatchRequest{
				Dinner: household.DraftDinner{Night: "2026-10-05", Title: "Pad Thai"},
				HardConstraints: []household.Preference{
					{Category: household.Allergy, Kind: household.Hard, Value: "peanuts"},
				},
				RecentRecipeIDs: []string{"r-safe"},
			},
		)
		if !errors.Is(err, recipe.ErrNoSuitableRecipe) {
			t.Fatalf("FindSuitable: got %v, want ErrNoSuitableRecipe", err)
		}
	})
}
