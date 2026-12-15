package shoppinglist_test

import (
	"errors"
	"testing"

	"github.com/griffdawg123/meal-planner/shoppinglist"
)

func TestBuild(t *testing.T) {
	t.Run("combines normalized ingredients with matching units, preserves distinct units, and excludes staples", func(t *testing.T) {
		recipes := []shoppinglist.RecipeSource{
			{
				Ref: shoppinglist.RecipeReference{RecipeID: "r1", Night: "2026-10-05", DinnerTitle: "Pasta"},
				Ingredients: []shoppinglist.Ingredient{
					{Name: "Tomatoes", Quantity: 2, Unit: "cans"},
					{Name: "Olive Oil", Quantity: 2, Unit: "tbsp"},
					{Name: "Garlic", Quantity: 3, Unit: "cloves"},
					{Name: "Salt", Quantity: 1, Unit: "tsp"},
				},
			},
			{
				Ref: shoppinglist.RecipeReference{RecipeID: "r2", Night: "2026-10-06", DinnerTitle: "Shakshuka"},
				Ingredients: []shoppinglist.Ingredient{
					{Name: "tomato", Quantity: 1, Unit: "CANS"},
					{Name: "Tomatoes", Quantity: 200, Unit: "g"},
					{Name: "Eggs", Quantity: 4, Unit: ""},
					{Name: "olive oil", Quantity: 1, Unit: "tbsp"},
				},
			},
		}

		list, err := shoppinglist.Build("hh-1", "2026-10-05", recipes, []string{"salt", "Olive oil"})
		if err != nil {
			t.Fatalf("Build: got %v, want nil", err)
		}
		if list.HouseholdID != "hh-1" || list.Week != "2026-10-05" || list.Status != shoppinglist.ListOpen {
			t.Fatalf("list metadata: got %+v", list)
		}
		if len(list.Items) != 4 {
			t.Fatalf("items count: got %d (%+v), want 4", len(list.Items), list.Items)
		}

		// Item 0: combined tomatoes (cans) from r1 and r2.
		if list.Items[0].Quantity != 3 || list.Items[0].Unit != "cans" || len(list.Items[0].Sources) != 2 {
			t.Errorf("item 0: got %+v, want quantity 3 cans with 2 sources", list.Items[0])
		}
		// Item 1: garlic (cloves) from r1.
		if list.Items[1].Name != "Garlic" || list.Items[1].Quantity != 3 || len(list.Items[1].Sources) != 1 {
			t.Errorf("item 1: got %+v, want Garlic 3 cloves with 1 source", list.Items[1])
		}
		// Item 2: tomatoes (g) kept separate from cans.
		if list.Items[2].Quantity != 200 || list.Items[2].Unit != "g" || len(list.Items[2].Sources) != 1 {
			t.Errorf("item 2: got %+v, want 200 g with 1 source", list.Items[2])
		}
		// Item 3: eggs (counted).
		if list.Items[3].Name != "Eggs" || list.Items[3].Quantity != 4 || list.Items[3].Unit != "" {
			t.Errorf("item 3: got %+v, want Eggs 4", list.Items[3])
		}
	})

	t.Run("rejects invalid week or household", func(t *testing.T) {
		if _, err := shoppinglist.Build("", "2026-10-05", nil, nil); !errors.Is(err, shoppinglist.ErrInvalidInput) {
			t.Errorf("blank household: got %v, want ErrInvalidInput", err)
		}
		if _, err := shoppinglist.Build("hh-1", "not-a-date", nil, nil); !errors.Is(err, shoppinglist.ErrInvalidInput) {
			t.Errorf("bad week: got %v, want ErrInvalidInput", err)
		}
	})
}
