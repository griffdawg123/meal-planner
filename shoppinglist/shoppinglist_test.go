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
