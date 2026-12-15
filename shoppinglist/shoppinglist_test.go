package shoppinglist

import (
	"errors"
	"math"
	"testing"
)

func validItem() Item {
	return Item{
		ID:       "item-1",
		Name:     "rice",
		Quantity: 400,
		Unit:     "g",
		Origin:   ItemGenerated,
		Sources:  []RecipeReference{{RecipeID: "recipe-1", Night: "2026-01-05", DinnerTitle: "Stir fry"}},
	}
}

func validList() List {
	return List{
		ID:          "list-1",
		HouseholdID: "household-1",
		Week:        "2026-01-05",
		Status:      ListOpen,
		Items:       []Item{validItem()},
	}
}

func TestListValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(List) List
		wantErr bool
	}{
		{name: "valid", mutate: func(l List) List { return l }},
		{name: "blank household", mutate: func(l List) List { l.HouseholdID = "  "; return l }, wantErr: true},
		{name: "bad week", mutate: func(l List) List { l.Week = "5 Jan 2026"; return l }, wantErr: true},
		{name: "bad status", mutate: func(l List) List { l.Status = "pending"; return l }, wantErr: true},
		{
			name: "invalid item propagates",
			mutate: func(l List) List {
				l.Items = []Item{{Name: ""}}
				return l
			},
			wantErr: true,
		},
		{name: "archived is valid", mutate: func(l List) List { l.Status = ListArchived; return l }},
		{name: "no items is valid", mutate: func(l List) List { l.Items = nil; return l }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.mutate(validList()).Validate()
			if tt.wantErr && !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("Validate() = %v, want an error wrapping ErrInvalidInput", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestListArchive(t *testing.T) {
	original := validList()
	archived := original.Archive()

	if archived.Status != ListArchived {
		t.Fatalf("Archive().Status = %q, want %q", archived.Status, ListArchived)
	}
	if original.Status != ListOpen {
		t.Fatalf("Archive() mutated the receiver's Status to %q", original.Status)
	}

	archived.Items[0].Name = "changed"
	if original.Items[0].Name == "changed" {
		t.Fatalf("Archive() shares Items storage with the receiver")
	}

	twiceArchived := archived.Archive()
	if twiceArchived.Status != ListArchived {
		t.Fatalf("archiving an already archived list gave status %q, want %q", twiceArchived.Status, ListArchived)
	}
}

func TestItemValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(Item) Item
		wantErr bool
	}{
		{name: "valid generated", mutate: func(i Item) Item { return i }},
		{
			name: "valid manual",
			mutate: func(i Item) Item {
				i.Origin = ItemManual
				i.Sources = nil
				return i
			},
		},
		{name: "blank name", mutate: func(i Item) Item { i.Name = "  "; return i }, wantErr: true},
		{name: "zero quantity", mutate: func(i Item) Item { i.Quantity = 0; return i }, wantErr: true},
		{name: "negative quantity", mutate: func(i Item) Item { i.Quantity = -1; return i }, wantErr: true},
		{name: "infinite quantity", mutate: func(i Item) Item { i.Quantity = math.Inf(1); return i }, wantErr: true},
		{name: "unrecognized origin", mutate: func(i Item) Item { i.Origin = "other"; return i }, wantErr: true},
		{
			name: "generated without sources",
			mutate: func(i Item) Item {
				i.Sources = nil
				return i
			},
			wantErr: true,
		},
		{
			name: "manual with sources",
			mutate: func(i Item) Item {
				i.Origin = ItemManual
				return i
			},
			wantErr: true,
		},
		{
			name: "invalid source propagates",
			mutate: func(i Item) Item {
				i.Sources = []RecipeReference{{RecipeID: ""}}
				return i
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.mutate(validItem()).Validate()
			if tt.wantErr && !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("Validate() = %v, want an error wrapping ErrInvalidInput", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestRecipeReferenceValidate(t *testing.T) {
	tests := []struct {
		name    string
		ref     RecipeReference
		wantErr bool
	}{
		{name: "valid", ref: RecipeReference{RecipeID: "recipe-1", Night: "2026-01-05"}},
		{name: "blank recipe ID", ref: RecipeReference{RecipeID: "  ", Night: "2026-01-05"}, wantErr: true},
		{name: "bad night", ref: RecipeReference{RecipeID: "recipe-1", Night: "not-a-date"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.ref.Validate()
			if tt.wantErr && !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("Validate() = %v, want an error wrapping ErrInvalidInput", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestExcludeStaples(t *testing.T) {
	items := []Item{
		{Name: "Salt", Quantity: 1, Origin: ItemManual},
		{Name: " olive oil ", Quantity: 1, Origin: ItemManual},
		{Name: "rice", Quantity: 400, Unit: "g", Origin: ItemManual},
	}
	staples := []string{"salt", " Olive Oil"}

	kept := ExcludeStaples(items, staples)

	if len(kept) != 1 || kept[0].Name != "rice" {
		t.Fatalf("ExcludeStaples() = %+v, want only the rice item", kept)
	}
	if len(items) != 3 {
		t.Fatalf("ExcludeStaples() mutated its input slice: got %d items, want 3", len(items))
	}
}

func TestExcludeStaplesNoMatch(t *testing.T) {
	items := []Item{{Name: "rice", Quantity: 400, Unit: "g", Origin: ItemManual}}

	kept := ExcludeStaples(items, []string{"salt"})

	if len(kept) != 1 || kept[0].Name != "rice" {
		t.Fatalf("ExcludeStaples() = %+v, want the rice item kept", kept)
	}
}

func TestExcludeStaplesEmptyStaples(t *testing.T) {
	items := []Item{{Name: "rice", Quantity: 400, Unit: "g", Origin: ItemManual}}

	kept := ExcludeStaples(items, nil)

	if len(kept) != 1 {
		t.Fatalf("ExcludeStaples() = %+v, want the item kept when there are no staples", kept)
	}
}

func TestListClear(t *testing.T) {
	orig := List{
		ID:          "list-1",
		HouseholdID: "hh-1",
		Week:        "2026-04-20",
		Status:      ListOpen,
		Items: []Item{
			{ID: "i1", Name: "eggs", Quantity: 1, Origin: ItemManual},
			{ID: "i2", Name: "milk", Quantity: 2, Unit: "L", Checked: true, Origin: ItemManual},
		},
	}

	cleared := orig.Clear()

	if len(cleared.Items) != 0 {
		t.Fatalf("Clear().Items = %+v, want empty", cleared.Items)
	}
	if cleared.ID != orig.ID || cleared.HouseholdID != orig.HouseholdID || cleared.Week != orig.Week || cleared.Status != orig.Status {
		t.Fatalf("Clear() did not preserve metadata: got %+v, want metadata from %+v", cleared, orig)
	}
	if len(orig.Items) != 2 {
		t.Fatalf("Clear() mutated original list: got %d items, want 2", len(orig.Items))
	}

	// Idempotent on an already empty list.
	again := cleared.Clear()
	if len(again.Items) != 0 || again.ID != orig.ID || again.HouseholdID != orig.HouseholdID || again.Week != orig.Week || again.Status != orig.Status {
		t.Fatalf("second Clear() = %+v, want equivalent empty list", again)
	}
}

func TestListClearChecked(t *testing.T) {
	orig := List{
		ID:          "list-2",
		HouseholdID: "hh-1",
		Week:        "2026-04-20",
		Status:      ListOpen,
		Items: []Item{
			{ID: "i1", Name: "eggs", Quantity: 1, Checked: false, Origin: ItemManual},
			{ID: "i2", Name: "milk", Quantity: 1, Checked: true, Origin: ItemManual},
			{ID: "i3", Name: "bread", Quantity: 1, Checked: false, Origin: ItemManual},
			{ID: "i4", Name: "butter", Quantity: 1, Checked: true, Origin: ItemManual},
		},
	}

	cleared := orig.ClearChecked()

	if len(cleared.Items) != 2 || cleared.Items[0].Name != "eggs" || cleared.Items[1].Name != "bread" {
		t.Fatalf("ClearChecked().Items = %+v, want [eggs, bread] in order", cleared.Items)
	}
	if cleared.ID != orig.ID || cleared.HouseholdID != orig.HouseholdID || cleared.Week != orig.Week || cleared.Status != orig.Status {
		t.Fatalf("ClearChecked() did not preserve metadata: got %+v", cleared)
	}
	if len(orig.Items) != 4 {
		t.Fatalf("ClearChecked() mutated original list: got %d items, want 4", len(orig.Items))
	}

	// Idempotent when no items are checked.
	again := cleared.ClearChecked()
	if len(again.Items) != 2 || again.Items[0].Name != "eggs" || again.Items[1].Name != "bread" {
		t.Fatalf("second ClearChecked().Items = %+v, want [eggs, bread]", again.Items)
	}
}

func TestListAddItemAndCheckOff(t *testing.T) {
	list := List{
		ID:          "list-1",
		HouseholdID: "hh-1",
		Week:        "2026-12-15",
		Status:      ListOpen,
	}

	// Adding a new item appends it.
	list, item, merged := list.AddItem(Item{
		ID: "1", Name: "milk", Quantity: 1, Origin: ItemManual,
	})
	if merged || len(list.Items) != 1 || item.Quantity != 1 {
		t.Fatalf("first AddItem = (len=%d, qty=%v, merged=%v), want (1, 1, false)", len(list.Items), item.Quantity, merged)
	}

	// Adding the same item (different case/whitespace) merges into the existing unchecked row.
	list, item, merged = list.AddItem(Item{
		ID: "2", Name: " Milk ", Quantity: 1, Origin: ItemManual,
	})
	if !merged || len(list.Items) != 1 || item.Quantity != 2 {
		t.Fatalf("second AddItem = (len=%d, qty=%v, merged=%v), want (1, 2, true)", len(list.Items), item.Quantity, merged)
	}

	// Checking off marks the unchecked item.
	list, matched, res := list.CheckOff("MILK")
	if res != CheckChecked || matched.Name != "milk" || !list.Items[0].Checked {
		t.Fatalf("first CheckOff = (%v, %+v), want CheckChecked", res, matched)
	}

	// Checking off again reports CheckAlreadyChecked.
	list, matched, res = list.CheckOff("milk")
	if res != CheckAlreadyChecked || matched.Name != "milk" {
		t.Fatalf("second CheckOff = (%v, %+v), want CheckAlreadyChecked", res, matched)
	}

	// Adding an item that is currently checked re-opens it without creating a duplicate row.
	list, item, merged = list.AddItem(Item{
		ID: "3", Name: "milk", Quantity: 1, Origin: ItemManual,
	})
	if !merged || len(list.Items) != 1 || list.Items[0].Checked || item.Quantity != 1 {
		t.Fatalf("re-add checked = (len=%d, checked=%v, qty=%v, merged=%v), want (1, false, 1, true)", len(list.Items), list.Items[0].Checked, item.Quantity, merged)
	}

	// CheckOff skips an already-checked row and checks the next unchecked matching row.
	list.Items = []Item{
		{ID: "a", Name: "milk", Quantity: 1, Unit: "L", Checked: true, Origin: ItemManual},
		{ID: "b", Name: "milk", Quantity: 1, Unit: "carton", Checked: false, Origin: ItemManual},
	}
	list, matched, res = list.CheckOff("milk")
	if res != CheckChecked || matched.ID != "b" || !list.Items[1].Checked {
		t.Fatalf("CheckOff with mixed rows = (%v, %+v), want CheckChecked on item b", res, matched)
	}

	// CheckOff on missing item returns CheckNotFound.
	_, _, res = list.CheckOff("bread")
	if res != CheckNotFound {
		t.Fatalf("CheckOff missing = %v, want CheckNotFound", res)
	}
}
