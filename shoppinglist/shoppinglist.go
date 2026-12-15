// Package shoppinglist defines the weekly shopping-list data model: a household's combined list
// for one planning week, its line items, and the source recipes a generated item's ingredients
// came from.
//
// This package defines shapes only. Storage and CRUD, the logic that generates a list from a
// confirmed plan's recipes (#173), and archiving a past week's list when the next one is
// generated (#176) are implemented elsewhere and build on these types.
package shoppinglist

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// ErrInvalidInput identifies an error that callers can safely present to a user.
var ErrInvalidInput = errors.New("invalid shopping list input")

// weekLayout is the YYYY-MM-DD format a List's Week and a RecipeReference's Night are given in,
// matching household.DraftDinner.Night and the away_night table's date column.
const weekLayout = "2006-01-02"

// ListStatus distinguishes a household's current shopping list from one whose week has passed.
type ListStatus string

const (
	// ListOpen is the household's active list for its Week: members can still check off or add
	// items to it.
	ListOpen ListStatus = "open"
	// ListArchived is a past week's list, kept stored and readable but no longer the household's
	// active list.
	ListArchived ListStatus = "archived"
)

// ItemOrigin says how a line item was added to a list.
type ItemOrigin string

const (
	// ItemGenerated marks an item produced by combining ingredients from the week's confirmed
	// recipes. A generated item has at least one Item.Sources entry.
	ItemGenerated ItemOrigin = "generated"
	// ItemManual marks a one-off item a household member added by chat, as in "we are out of
	// dishwashing liquid". A manual item has no Item.Sources.
	ItemManual ItemOrigin = "manual"
)

// List is one household's combined shopping list for a single planning week. A household has at
// most one ListOpen list per Week; confirming a later week's plan archives the previous one
// (#176) rather than replacing it, so past weeks' lists remain stored and readable.
type List struct {
	ID          string
	HouseholdID string
	// Week identifies the planning week this list belongs to: the YYYY-MM-DD date of the week's
	// first planned night, in the household's timezone. Together with HouseholdID it identifies
	// the list.
	Week   string
	Status ListStatus
	Items  []Item
}

// Item is one line of a shopping list: an ingredient combined from the week's recipes, or a
// one-off item a household member added by chat.
type Item struct {
	ID string
	// Name is the ingredient or item name, such as "rice" or "dishwashing liquid".
	Name string
	// Quantity and Unit describe how much is needed, as household recipe ingredients do. Unit is
	// empty for counted items. A manual item added without a stated amount uses Quantity 1 and an
	// empty Unit.
	Quantity float64
	Unit     string
	// Checked records that a household member has checked the item off while shopping. A checked
	// item stays on the list until the list is archived, as an unchecked one does.
	Checked bool
	// Origin says whether the item was combined from recipe ingredients or added manually.
	Origin ItemOrigin
	// Sources lists the recipes whose ingredients were combined into this item, so a member can
	// see which dinner it came from. It is empty for a manual item and has at least one entry for
	// a generated item; normalizing the same ingredient across several recipes into one item
	// yields multiple entries.
	Sources []RecipeReference
}

// RecipeReference points back to one recipe that contributed an ingredient to a generated line
// item.
type RecipeReference struct {
	// RecipeID identifies the exact recipe generated for the dinner, as llm.Provider.GenerateRecipe
	// returns and the recipe book is expected to store it once that storage exists.
	RecipeID string
	// Night is the YYYY-MM-DD dinner night the recipe was generated for, matching
	// household.DraftDinner.Night.
	Night string
	// DinnerTitle is the dinner's title at the time the list was generated, shown alongside Night
	// so a member can recognize the source without looking up the recipe.
	DinnerTitle string
}

// Validate reports whether l is well formed: it wraps the first error from validating
// HouseholdID, Week, Status, and each of l.Items, in that order.
func (l List) Validate() error {
	if strings.TrimSpace(l.HouseholdID) == "" {
		return fmt.Errorf("%w: list has no household", ErrInvalidInput)
	}
	if err := validateWeek(l.Week); err != nil {
		return err
	}
	switch l.Status {
	case ListOpen, ListArchived:
	default:
		return fmt.Errorf("%w: list has unrecognized status %q", ErrInvalidInput, l.Status)
	}
	for i, item := range l.Items {
		if err := item.Validate(); err != nil {
			return fmt.Errorf("%w: item %d: %w", ErrInvalidInput, i, err)
		}
	}
	return nil
}

// Archive returns a copy of l with Status set to ListArchived, so a past week's list stays
// stored and readable once the next week's is generated. l is not modified. Archiving an
// already archived list returns an equivalent copy.
func (l List) Archive() List {
	archived := l
	archived.Status = ListArchived
	archived.Items = append([]Item(nil), l.Items...)
	return archived
}

// Clear returns a copy of l with all items removed, preserving ID, HouseholdID, Week, and Status.
// l is not modified. Clearing an already empty list returns an equivalent copy.
func (l List) Clear() List {
	cleared := l
	cleared.Items = nil
	return cleared
}

// CheckResult describes the outcome of checking off an item on a List.
type CheckResult int

const (
	// CheckNotFound means no item on the list matched the requested name.
	CheckNotFound CheckResult = iota
	// CheckChecked means an unchecked matching item was marked as checked.
	CheckChecked
	// CheckAlreadyChecked means matching item(s) exist on the list, but all are already checked.
	CheckAlreadyChecked
)

// ClearChecked returns a copy of l keeping only unchecked items in their original order,
// preserving ID, HouseholdID, Week, and Status. l is not modified.
func (l List) ClearChecked() List {
	cleared := l
	var kept []Item
	for _, item := range l.Items {
		if !item.Checked {
			kept = append(kept, item)
		}
	}
	cleared.Items = kept
	return cleared
}

// AddItem returns a copy of l with item added or merged into an existing matching item (matching
// by case-insensitive trimmed Name and Unit). If an unchecked matching item exists, its Quantity
// is increased by item.Quantity and merged is true. Otherwise, if a checked matching item exists,
// it is unchecked with Quantity set to item.Quantity and merged is true. Otherwise, item is
// appended and merged is false. l is not modified.
func (l List) AddItem(item Item) (updated List, result Item, merged bool) {
	updated = l
	updated.Items = append([]Item(nil), l.Items...)

	targetName := normalizeName(item.Name)
	targetUnit := normalizeName(item.Unit)

	for i := range updated.Items {
		if !updated.Items[i].Checked &&
			normalizeName(updated.Items[i].Name) == targetName &&
			normalizeName(updated.Items[i].Unit) == targetUnit {
			updated.Items[i].Quantity += item.Quantity
			return updated, updated.Items[i], true
		}
	}
	for i := range updated.Items {
		if updated.Items[i].Checked &&
			normalizeName(updated.Items[i].Name) == targetName &&
			normalizeName(updated.Items[i].Unit) == targetUnit {
			updated.Items[i].Checked = false
			updated.Items[i].Quantity = item.Quantity
			return updated, updated.Items[i], true
		}
	}

	updated.Items = append(updated.Items, item)
	return updated, item, false
}

// CheckOff returns a copy of l with the first unchecked item matching name (case-insensitive,
// trimmed) marked as Checked. If all matching items are already checked, it returns
// CheckAlreadyChecked with the first matching item and leaves l unchanged. If no item matches, it
// returns CheckNotFound. l is not modified.
func (l List) CheckOff(name string) (updated List, matched Item, result CheckResult) {
	updated = l
	updated.Items = append([]Item(nil), l.Items...)

	target := normalizeName(name)
	firstCheckedIdx := -1
	for i := range updated.Items {
		if normalizeName(updated.Items[i].Name) != target {
			continue
		}
		if !updated.Items[i].Checked {
			updated.Items[i].Checked = true
			return updated, updated.Items[i], CheckChecked
		}
		if firstCheckedIdx == -1 {
			firstCheckedIdx = i
		}
	}
	if firstCheckedIdx != -1 {
		return updated, updated.Items[firstCheckedIdx], CheckAlreadyChecked
	}
	return updated, Item{}, CheckNotFound
}

// Validate reports whether i is well formed: a non-blank Name, a positive finite Quantity, a
// recognized Origin, and Sources that are empty for a manual item, non-empty for a generated
// item, and each individually valid.
func (i Item) Validate() error {
	if strings.TrimSpace(i.Name) == "" {
		return fmt.Errorf("%w: item has no name", ErrInvalidInput)
	}
	if !(i.Quantity > 0) || math.IsInf(i.Quantity, 1) {
		return fmt.Errorf("%w: item %q has quantity %v, want a positive, finite amount", ErrInvalidInput, i.Name, i.Quantity)
	}
	switch i.Origin {
	case ItemGenerated:
		if len(i.Sources) == 0 {
			return fmt.Errorf("%w: generated item %q has no source recipe", ErrInvalidInput, i.Name)
		}
	case ItemManual:
		if len(i.Sources) != 0 {
			return fmt.Errorf("%w: manual item %q has source recipes", ErrInvalidInput, i.Name)
		}
	default:
		return fmt.Errorf("%w: item %q has unrecognized origin %q", ErrInvalidInput, i.Name, i.Origin)
	}
	for j, source := range i.Sources {
		if err := source.Validate(); err != nil {
			return fmt.Errorf("%w: item %q source %d: %w", ErrInvalidInput, i.Name, j, err)
		}
	}
	return nil
}

// Validate reports whether r is well formed: a non-blank RecipeID and a Night that is a
// YYYY-MM-DD date. DinnerTitle is informational and not validated.
func (r RecipeReference) Validate() error {
	if strings.TrimSpace(r.RecipeID) == "" {
		return fmt.Errorf("%w: source recipe reference has no recipe ID", ErrInvalidInput)
	}
	return validateWeek(r.Night)
}

// ExcludeStaples returns the items from items whose Name does not match any of staples, leaving
// items unmodified. Matching trims surrounding whitespace and ignores case, so "Salt" and " salt
// " both match a staples entry of "salt". staples is the household's configured staples list
// (a separate household-config feature); applying it here is how list generation (#173) is
// expected to omit staple ingredients from a generated list.
func ExcludeStaples(items []Item, staples []string) []Item {
	excluded := make(map[string]struct{}, len(staples))
	for _, staple := range staples {
		excluded[normalizeName(staple)] = struct{}{}
	}
	kept := make([]Item, 0, len(items))
	for _, item := range items {
		if _, skip := excluded[normalizeName(item.Name)]; skip {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func normalizeName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func validateWeek(week string) error {
	if _, err := time.Parse(weekLayout, week); err != nil {
		return fmt.Errorf("%w: date %q must be a YYYY-MM-DD date", ErrInvalidInput, week)
	}
	return nil
}
