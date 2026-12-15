package shoppinglist

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

func TestBuildCombinesRecipesAndMergesCompatibleUnits(t *testing.T) {
	recipes := []RecipeInput{
		{
			RecipeID:    "rec-1",
			Night:       "2026-12-14",
			DinnerTitle: "Spaghetti Bolognese",
			Ingredients: []Ingredient{
				{Name: "Onions", Quantity: 2, Unit: ""},
				{Name: "Beef mince", Quantity: 500, Unit: "g"},
				{Name: "Olive oil", Quantity: 1, Unit: "tbsp"},
				{Name: "Garlic", Quantity: 2, Unit: "cloves"},
				{Name: "Tomato passata", Quantity: 700, Unit: "ml"},
				{Name: "Salt", Quantity: 1, Unit: "tsp"},
			},
		},
		{
			RecipeID:    "rec-2",
			Night:       "2026-12-15",
			DinnerTitle: "Chilli Con Carne",
			Ingredients: []Ingredient{
				{Name: "onion", Quantity: 1, Unit: ""},
				{Name: "Beef mince", Quantity: 0.75, Unit: "kg"},
				{Name: "olive oil", Quantity: 2, Unit: "tsp"},
				{Name: "Garlic", Quantity: 3, Unit: "clove"},
				{Name: "Tomato passata", Quantity: 0.5, Unit: "L"},
				{Name: "Smoked paprika", Quantity: 1, Unit: "tsp"},
				{Name: "Smoked paprika", Quantity: 2, Unit: "teaspoons"},
				{Name: " salt ", Quantity: 1, Unit: "tsp"},
			},
		},
	}

	list, err := Build("  hh-1  ", " 2026-12-14 ", recipes, BuildOptions{
		Staples: []string{"salt"},
	})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}
	if err := list.Validate(); err != nil {
		t.Fatalf("generated list failed Validate(): %v", err)
	}

	if list.HouseholdID != "hh-1" {
		t.Errorf("HouseholdID = %q, want %q", list.HouseholdID, "hh-1")
	}
	if list.Week != "2026-12-14" {
		t.Errorf("Week = %q, want %q", list.Week, "2026-12-14")
	}
	if list.Status != ListOpen {
		t.Errorf("Status = %q, want %q", list.Status, ListOpen)
	}
	if list.ID == "" {
		t.Error("expected non-empty list ID")
	}

	type wantItem struct {
		qty     float64
		unit    string
		sources int
	}
	wants := map[string]wantItem{
		"Beef mince":     {qty: 1.25, unit: "kg", sources: 2},
		"Garlic":         {qty: 5, unit: "clove", sources: 2},
		"Olive oil":      {qty: 25, unit: "ml", sources: 2},
		"Onions":         {qty: 3, unit: "", sources: 2},
		"Smoked paprika": {qty: 3, unit: "tsp", sources: 1},
		"Tomato passata": {qty: 1.2, unit: "L", sources: 2},
	}

	if len(list.Items) != len(wants) {
		t.Fatalf("got %d items, want %d: %+v", len(list.Items), len(wants), list.Items)
	}

	for _, item := range list.Items {
		if item.ID == "" {
			t.Errorf("item %q has empty ID", item.Name)
		}
		if item.Checked {
			t.Errorf("item %q should start unchecked", item.Name)
		}
		if item.Origin != ItemGenerated {
			t.Errorf("item %q Origin = %q, want %q", item.Name, item.Origin, ItemGenerated)
		}
		w, ok := wants[item.Name]
		if !ok {
			t.Errorf("unexpected item %q in list", item.Name)
			continue
		}
		if item.Quantity != w.qty || item.Unit != w.unit {
			t.Errorf("item %q = %v %q, want %v %q", item.Name, item.Quantity, item.Unit, w.qty, w.unit)
		}
		if len(item.Sources) != w.sources {
			t.Errorf("item %q has %d sources, want %d", item.Name, len(item.Sources), w.sources)
		}
	}
}

func TestBuildPreservesSingleNonMetricUnitAbove1000Base(t *testing.T) {
	recipes := []RecipeInput{
		{
			RecipeID: "rec-1",
			Night:    "2026-12-14",
			Ingredients: []Ingredient{
				{Name: "Potatoes", Quantity: 1, Unit: "lb"},
				{Name: "Broth", Quantity: 2, Unit: "cup"},
			},
		},
		{
			RecipeID: "rec-2",
			Night:    "2026-12-15",
			Ingredients: []Ingredient{
				{Name: "Potatoes", Quantity: 2, Unit: "lbs"},
				{Name: "Broth", Quantity: 3, Unit: "cups"},
			},
		},
	}

	list, err := Build("hh-1", "2026-12-14", recipes, BuildOptions{})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}

	wants := map[string]struct {
		qty  float64
		unit string
	}{
		"Broth":    {qty: 5, unit: "cup"},
		"Potatoes": {qty: 3, unit: "lb"},
	}

	if len(list.Items) != len(wants) {
		t.Fatalf("got %d items, want %d: %+v", len(list.Items), len(wants), list.Items)
	}
	for _, item := range list.Items {
		w := wants[item.Name]
		if item.Quantity != w.qty || item.Unit != w.unit {
			t.Errorf("item %q = %v %q, want %v %q", item.Name, item.Quantity, item.Unit, w.qty, w.unit)
		}
	}
}

func TestBuildKeepsIncompatibleUnitsSeparate(t *testing.T) {
	recipes := []RecipeInput{
		{
			RecipeID:    "rec-1",
			Night:       "2026-12-14",
			DinnerTitle: "Soup",
			Ingredients: []Ingredient{
				{Name: "Onion", Quantity: 2, Unit: ""},
				{Name: "Flour", Quantity: 1, Unit: "cup"},
			},
		},
		{
			RecipeID:    "rec-2",
			Night:       "2026-12-15",
			DinnerTitle: "Curry",
			Ingredients: []Ingredient{
				{Name: "onion", Quantity: 200, Unit: "g"},
				{Name: "flour", Quantity: 150, Unit: "grams"},
			},
		},
	}

	list, err := Build("hh-1", "2026-12-14", recipes, BuildOptions{})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}

	if len(list.Items) != 4 {
		t.Fatalf("got %d items, want 4 separate lines for incompatible units: %+v", len(list.Items), list.Items)
	}
}

func TestBuildExcludesStaplesCaseInsensitive(t *testing.T) {
	recipes := []RecipeInput{
		{
			RecipeID: "rec-1",
			Night:    "2026-12-14",
			Ingredients: []Ingredient{
				{Name: "Black Pepper", Quantity: 1, Unit: "tsp"},
				{Name: "EXTRA VIRGIN OLIVE OIL", Quantity: 2, Unit: "tbsp"},
				{Name: "Chicken breast", Quantity: 600, Unit: "g"},
			},
		},
	}

	list, err := Build("hh-1", "2026-12-14", recipes, BuildOptions{
		Staples: []string{"black pepper", "  extra virgin olive oil "},
	})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}

	if len(list.Items) != 1 || list.Items[0].Name != "Chicken breast" {
		t.Fatalf("got items %+v, want only Chicken breast", list.Items)
	}
}

func TestBuildValidationErrors(t *testing.T) {
	cases := []struct {
		name        string
		householdID string
		week        string
		recipes     []RecipeInput
	}{
		{
			name:        "missing household",
			householdID: "",
			week:        "2026-12-14",
		},
		{
			name:        "missing week",
			householdID: "hh-1",
			week:        "   ",
		},
		{
			name:        "invalid week format",
			householdID: "hh-1",
			week:        "12/14/2026",
		},
		{
			name:        "empty ingredient name",
			householdID: "hh-1",
			week:        "2026-12-14",
			recipes: []RecipeInput{{
				Ingredients: []Ingredient{{Name: " ", Quantity: 1}},
			}},
		},
		{
			name:        "punctuation-only ingredient name",
			householdID: "hh-1",
			week:        "2026-12-14",
			recipes: []RecipeInput{{
				Ingredients: []Ingredient{{Name: "!!!", Quantity: 1}},
			}},
		},
		{
			name:        "zero quantity",
			householdID: "hh-1",
			week:        "2026-12-14",
			recipes: []RecipeInput{{
				Ingredients: []Ingredient{{Name: "Milk", Quantity: 0, Unit: "L"}},
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Build(tc.householdID, tc.week, tc.recipes, BuildOptions{})
			if !errors.Is(err, ErrInvalidInput) {
				t.Errorf("got err %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestOneOffItemsAndCheckOff(t *testing.T) {
	list, err := Build("hh-1", "2026-12-14", nil, BuildOptions{})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}

	item, err := list.AddOneOffItem("Dishwashing liquid", 0, "")
	if err != nil {
		t.Fatalf("AddOneOffItem returned error: %v", err)
	}
	if item.Origin != ItemManual || item.Quantity != 1 || item.Unit != "" {
		t.Errorf("got %+v, want Origin=manual Quantity=1 Unit=\"\"", item)
	}
	if err := list.Validate(); err != nil {
		t.Fatalf("list with one-off item failed Validate(): %v", err)
	}

	if err := list.CheckItem(item.ID); err != nil {
		t.Fatalf("CheckItem returned error: %v", err)
	}
	if !list.Items[0].Checked {
		t.Error("expected item to be checked")
	}

	if err := list.UncheckItem(item.ID); err != nil {
		t.Fatalf("UncheckItem returned error: %v", err)
	}
	if list.Items[0].Checked {
		t.Error("expected item to be unchecked")
	}

	if err := list.CheckItem("nonexistent"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got err %v, want ErrNotFound", err)
	}

	if _, err := list.AddOneOffItem("  ", 1, ""); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("got err %v, want ErrInvalidInput", err)
	}
	if _, err := list.AddOneOffItem("!!!", 1, ""); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("got err %v, want ErrInvalidInput", err)
	}
	if _, err := list.AddOneOffItem("Soap", -2, ""); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("got err %v, want ErrInvalidInput", err)
	}
}

func TestMemoryStore(t *testing.T) {
	store := NewMemoryStore()

	if _, err := store.Get("hh-1", "2026-12-14"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got err %v, want ErrNotFound", err)
	}

	list, err := Build("hh-1", "2026-12-14", []RecipeInput{
		{
			RecipeID: "rec-1",
			Night:    "2026-12-14",
			Ingredients: []Ingredient{
				{Name: "Milk", Quantity: 1, Unit: "L"},
			},
		},
	}, BuildOptions{})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}

	if err := store.Save(list); err != nil {
		t.Fatalf("Save returned error: %v", err)
	}

	added, err := store.AddOneOffItem(" hh-1 ", " 2026-12-14 ", "Paper towels", 2, "rolls")
	if err != nil {
		t.Fatalf("AddOneOffItem returned error: %v", err)
	}
	if added.Unit != "roll" || added.Quantity != 2 || added.Origin != ItemManual {
		t.Errorf("got %+v, want 2 \"roll\" manual", added)
	}

	if err := store.SetChecked("hh-1", "2026-12-14", added.ID, true); err != nil {
		t.Fatalf("SetChecked returned error: %v", err)
	}

	got, err := store.Get("hh-1", "2026-12-14")
	if err != nil {
		t.Fatalf("Get returned error: %v", err)
	}
	if len(got.Items) != 2 {
		t.Fatalf("got %d items, want 2", len(got.Items))
	}
	if !got.Items[1].Checked {
		t.Error("expected one-off item to be checked")
	}

	// Mutating the returned copy must not affect stored state.
	got.Items[1].Checked = false
	gotAgain, err := store.Get("hh-1", "2026-12-14")
	if err != nil {
		t.Fatalf("Get returned error: %v", err)
	}
	if !gotAgain.Items[1].Checked {
		t.Error("store state was mutated through returned copy")
	}
}

func TestMemoryStoreConcurrentAccess(t *testing.T) {
	store := NewMemoryStore()
	list, err := Build("hh-1", "2026-12-14", []RecipeInput{
		{
			RecipeID: "rec-1",
			Night:    "2026-12-14",
			Ingredients: []Ingredient{
				{Name: "Bread", Quantity: 1, Unit: "loaf"},
			},
		},
	}, BuildOptions{})
	if err != nil {
		t.Fatalf("Build returned error: %v", err)
	}
	if err := store.Save(list); err != nil {
		t.Fatalf("Save returned error: %v", err)
	}

	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			item, err := store.AddOneOffItem("hh-1", "2026-12-14", fmt.Sprintf("Item %d", i), 1, "")
			if err != nil {
				t.Errorf("AddOneOffItem %d: %v", i, err)
				return
			}
			if err := store.SetChecked("hh-1", "2026-12-14", item.ID, i%2 == 0); err != nil {
				t.Errorf("SetChecked %d: %v", i, err)
				return
			}
			if _, err := store.Get("hh-1", "2026-12-14"); err != nil {
				t.Errorf("Get %d: %v", i, err)
			}
		}()
	}
	wg.Wait()

	got, err := store.Get("hh-1", "2026-12-14")
	if err != nil {
		t.Fatalf("Get after concurrent writes: %v", err)
	}
	if len(got.Items) != 1+workers {
		t.Fatalf("got %d items, want %d", len(got.Items), 1+workers)
	}
}
