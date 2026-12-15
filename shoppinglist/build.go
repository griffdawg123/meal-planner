package shoppinglist

import (
	"fmt"
	"math"
	"strings"

	"github.com/griffdawg123/meal-planner/ingredient"
)

// Ingredient is one recipe ingredient passed to Build.
type Ingredient struct {
	Name     string
	Quantity float64
	Unit     string
}

// RecipeSource pairs a confirmed dinner's recipe reference with its ingredients so Build can
// combine ingredients across the week and track which recipes contributed each item.
type RecipeSource struct {
	Ref         RecipeReference
	Ingredients []Ingredient
}

type itemKey struct {
	name string
	unit string
}

// Build combines the ingredients of recipes into a single weekly shopping list for householdID and
// week (YYYY-MM-DD), merging ingredients with the same normalized name and unit, recording every
// contributing recipe in Item.Sources, and excluding any item matching staples.
func Build(householdID, week string, recipes []RecipeSource, staples []string) (List, error) {
	if strings.TrimSpace(householdID) == "" {
		return List{}, fmt.Errorf("%w: list has no household", ErrInvalidInput)
	}
	if err := validateWeek(week); err != nil {
		return List{}, err
	}

	excludedNorm := make(map[string]struct{}, len(staples))
	for _, s := range staples {
		if n := ingredient.Normalize(s); n != "" {
			excludedNorm[n] = struct{}{}
		}
	}

	order := make([]itemKey, 0)
	byKey := make(map[itemKey]*Item)
	seenSources := make(map[itemKey]map[string]struct{})

	for rIdx, src := range recipes {
		if err := src.Ref.Validate(); err != nil {
			return List{}, fmt.Errorf("%w: recipe %d: %w", ErrInvalidInput, rIdx, err)
		}
		sourceKey := src.Ref.RecipeID + "\x00" + src.Ref.Night
		for iIdx, ing := range src.Ingredients {
			trimmedName := strings.TrimSpace(ing.Name)
			if trimmedName == "" {
				return List{}, fmt.Errorf("%w: recipe %d ingredient %d has no name", ErrInvalidInput, rIdx, iIdx)
			}
			if !(ing.Quantity > 0) || math.IsInf(ing.Quantity, 1) {
				return List{}, fmt.Errorf("%w: recipe %d ingredient %q has quantity %v, want a positive, finite amount", ErrInvalidInput, rIdx, ing.Name, ing.Quantity)
			}

			normName := ingredient.Normalize(trimmedName)
			if _, skip := excludedNorm[normName]; skip {
				continue
			}

			unit := strings.ToLower(strings.TrimSpace(ing.Unit))
			key := itemKey{name: normName, unit: unit}
			existing, ok := byKey[key]
			if !ok {
				item := &Item{
					Name:     trimmedName,
					Quantity: ing.Quantity,
					Unit:     unit,
					Origin:   ItemGenerated,
					Sources:  []RecipeReference{src.Ref},
				}
				byKey[key] = item
				seenSources[key] = map[string]struct{}{sourceKey: {}}
				order = append(order, key)
				continue
			}
			existing.Quantity += ing.Quantity
			if _, dup := seenSources[key][sourceKey]; !dup {
				seenSources[key][sourceKey] = struct{}{}
				existing.Sources = append(existing.Sources, src.Ref)
			}
		}
	}

	items := make([]Item, 0, len(order))
	for _, key := range order {
		items = append(items, *byKey[key])
	}
	items = ExcludeStaples(items, staples)

	list := List{
		HouseholdID: householdID,
		Week:        week,
		Status:      ListOpen,
		Items:       items,
	}
	if err := list.Validate(); err != nil {
		return List{}, err
	}
	return list, nil
}
