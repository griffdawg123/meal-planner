package shoppinglist

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/griffdawg123/meal-planner/ingredient"
)

// ErrNotFound is returned when a requested list or item does not exist.
var ErrNotFound = errors.New("shopping list or item not found")

// Ingredient is a single ingredient line from a recipe.
type Ingredient struct {
	Name     string
	Quantity float64
	Unit     string
}

// RecipeInput provides the ingredients from one planned recipe for a week.
type RecipeInput struct {
	RecipeID    string
	Night       string
	DinnerTitle string
	Ingredients []Ingredient
}

// BuildOptions configures how Build generates a weekly shopping list.
type BuildOptions struct {
	// Staples lists household staple ingredient names to exclude (case-insensitive).
	Staples []string
}

type unitFamily int

const (
	unitFamilyOther unitFamily = iota
	unitFamilyMass
	unitFamilyVolume
	unitFamilyCount
)

type normalizedUnit struct {
	family    unitFamily
	canonical string  // e.g. "g", "kg", "ml", "L", "tsp", "tbsp", "cup", or normalized custom unit
	toBase    float64 // multiplier to convert to family base ("g" for mass, "ml" for volume)
}

var unitTable = map[string]normalizedUnit{
	// Mass (base: g)
	"mg":         {family: unitFamilyMass, canonical: "mg", toBase: 0.001},
	"milligram":  {family: unitFamilyMass, canonical: "mg", toBase: 0.001},
	"milligrams": {family: unitFamilyMass, canonical: "mg", toBase: 0.001},
	"g":          {family: unitFamilyMass, canonical: "g", toBase: 1},
	"gram":       {family: unitFamilyMass, canonical: "g", toBase: 1},
	"grams":      {family: unitFamilyMass, canonical: "g", toBase: 1},
	"kg":         {family: unitFamilyMass, canonical: "kg", toBase: 1000},
	"kilogram":   {family: unitFamilyMass, canonical: "kg", toBase: 1000},
	"kilograms":  {family: unitFamilyMass, canonical: "kg", toBase: 1000},
	"oz":         {family: unitFamilyMass, canonical: "oz", toBase: 28.349523125},
	"ounce":      {family: unitFamilyMass, canonical: "oz", toBase: 28.349523125},
	"ounces":     {family: unitFamilyMass, canonical: "oz", toBase: 28.349523125},
	"lb":         {family: unitFamilyMass, canonical: "lb", toBase: 453.59237},
	"lbs":        {family: unitFamilyMass, canonical: "lb", toBase: 453.59237},
	"pound":      {family: unitFamilyMass, canonical: "lb", toBase: 453.59237},
	"pounds":     {family: unitFamilyMass, canonical: "lb", toBase: 453.59237},

	// Volume (base: ml)
	"ml":          {family: unitFamilyVolume, canonical: "ml", toBase: 1},
	"milliliter":  {family: unitFamilyVolume, canonical: "ml", toBase: 1},
	"milliliters": {family: unitFamilyVolume, canonical: "ml", toBase: 1},
	"millilitre":  {family: unitFamilyVolume, canonical: "ml", toBase: 1},
	"millilitres": {family: unitFamilyVolume, canonical: "ml", toBase: 1},
	"l":           {family: unitFamilyVolume, canonical: "L", toBase: 1000},
	"liter":       {family: unitFamilyVolume, canonical: "L", toBase: 1000},
	"liters":      {family: unitFamilyVolume, canonical: "L", toBase: 1000},
	"litre":       {family: unitFamilyVolume, canonical: "L", toBase: 1000},
	"litres":      {family: unitFamilyVolume, canonical: "L", toBase: 1000},
	"tsp":         {family: unitFamilyVolume, canonical: "tsp", toBase: 5},
	"teaspoon":    {family: unitFamilyVolume, canonical: "tsp", toBase: 5},
	"teaspoons":   {family: unitFamilyVolume, canonical: "tsp", toBase: 5},
	"tbsp":        {family: unitFamilyVolume, canonical: "tbsp", toBase: 15},
	"tablespoon":  {family: unitFamilyVolume, canonical: "tbsp", toBase: 15},
	"tablespoons": {family: unitFamilyVolume, canonical: "tbsp", toBase: 15},
	"cup":         {family: unitFamilyVolume, canonical: "cup", toBase: 240},
	"cups":        {family: unitFamilyVolume, canonical: "cup", toBase: 240},
}

// normalizeUnit maps a raw unit string to its canonical form and dimension family.
func normalizeUnit(raw string) normalizedUnit {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return normalizedUnit{family: unitFamilyCount, canonical: "", toBase: 1}
	}
	lower := strings.ToLower(strings.TrimSuffix(trimmed, "."))
	if u, ok := unitTable[lower]; ok {
		return u
	}
	norm := ingredient.Normalize(lower)
	return normalizedUnit{family: unitFamilyOther, canonical: norm, toBase: 1}
}

type mergeKey struct {
	name   string
	family unitFamily
	unit   string // populated only for unitFamilyOther
}

type accumulator struct {
	displayName string
	family      unitFamily
	baseQty     float64
	singleUnit  string // non-empty if all merged entries shared the same canonical unit
	mixedUnits  bool
	sources     []RecipeReference
	seenSources map[string]struct{}
}

// Build combines ingredients from recipes into a single open weekly shopping
// list for householdID and week (YYYY-MM-DD). Duplicate ingredients with
// compatible units are merged and summed; incompatible units for the same
// ingredient are kept as separate lines. Ingredients matching opts.Staples
// (case-insensitive) are excluded.
func Build(householdID, week string, recipes []RecipeInput, opts BuildOptions) (*List, error) {
	householdID = strings.TrimSpace(householdID)
	week = strings.TrimSpace(week)
	if householdID == "" {
		return nil, fmt.Errorf("%w: list has no household", ErrInvalidInput)
	}
	if err := validateWeek(week); err != nil {
		return nil, err
	}

	staples := buildStapleSet(opts.Staples)
	groups := make(map[mergeKey]*accumulator)
	order := make([]mergeKey, 0)

	for _, rec := range recipes {
		src := RecipeReference{
			RecipeID:    strings.TrimSpace(rec.RecipeID),
			Night:       strings.TrimSpace(rec.Night),
			DinnerTitle: strings.TrimSpace(rec.DinnerTitle),
		}
		for _, ing := range rec.Ingredients {
			rawName := strings.TrimSpace(ing.Name)
			normName := ingredient.Normalize(rawName)
			if rawName == "" || normName == "" {
				return nil, fmt.Errorf("%w: ingredient has empty name", ErrInvalidInput)
			}
			if !(ing.Quantity > 0) || math.IsInf(ing.Quantity, 1) {
				return nil, fmt.Errorf("%w: ingredient %q has invalid quantity %v", ErrInvalidInput, rawName, ing.Quantity)
			}

			if isStaple(rawName, normName, staples) {
				continue
			}

			u := normalizeUnit(ing.Unit)
			key := mergeKey{
				name:   normName,
				family: u.family,
			}
			if u.family == unitFamilyOther {
				key.unit = u.canonical
			}

			acc, exists := groups[key]
			if !exists {
				acc = &accumulator{
					displayName: rawName,
					family:      u.family,
					singleUnit:  u.canonical,
					seenSources: make(map[string]struct{}),
				}
				groups[key] = acc
				order = append(order, key)
			} else if acc.singleUnit != u.canonical {
				acc.mixedUnits = true
			}

			acc.baseQty += ing.Quantity * u.toBase

			if src.RecipeID != "" || src.Night != "" || src.DinnerTitle != "" {
				srcKey := src.RecipeID + "\x00" + src.Night + "\x00" + src.DinnerTitle
				if _, dup := acc.seenSources[srcKey]; !dup {
					acc.seenSources[srcKey] = struct{}{}
					acc.sources = append(acc.sources, src)
				}
			}
		}
	}

	// Deterministic ordering: alphabetical by normalized name, then by unit family and unit.
	sort.Slice(order, func(i, j int) bool {
		if order[i].name != order[j].name {
			return order[i].name < order[j].name
		}
		if order[i].family != order[j].family {
			return order[i].family < order[j].family
		}
		return order[i].unit < order[j].unit
	})

	items := make([]Item, 0, len(order))
	for _, key := range order {
		acc := groups[key]
		qty, unit := formatQuantityAndUnit(acc)
		items = append(items, Item{
			ID:       uuid.NewString(),
			Name:     acc.displayName,
			Quantity: roundQty(qty),
			Unit:     unit,
			Origin:   ItemGenerated,
			Sources:  acc.sources,
		})
	}

	return &List{
		ID:          uuid.NewString(),
		HouseholdID: householdID,
		Week:        week,
		Status:      ListOpen,
		Items:       items,
	}, nil
}

func formatQuantityAndUnit(acc *accumulator) (float64, string) {
	switch acc.family {
	case unitFamilyMass:
		if !acc.mixedUnits && acc.singleUnit != "" && acc.singleUnit != "g" && acc.singleUnit != "kg" {
			// Preserve single non-metric-gram unit (e.g. lb, oz, mg) when all inputs used it.
			u := unitTable[strings.ToLower(acc.singleUnit)]
			if u.toBase > 0 {
				return acc.baseQty / u.toBase, acc.singleUnit
			}
		}
		if acc.baseQty >= 1000 {
			return acc.baseQty / 1000, "kg"
		}
		return acc.baseQty, "g"

	case unitFamilyVolume:
		if !acc.mixedUnits && acc.singleUnit != "" && acc.singleUnit != "ml" && acc.singleUnit != "L" {
			// Preserve single culinary unit (e.g. tsp, tbsp, cup) when all inputs used it.
			u := unitTable[strings.ToLower(acc.singleUnit)]
			if u.toBase > 0 {
				return acc.baseQty / u.toBase, acc.singleUnit
			}
		}
		if acc.baseQty >= 1000 {
			return acc.baseQty / 1000, "L"
		}
		return acc.baseQty, "ml"

	default:
		return acc.baseQty, acc.singleUnit
	}
}

func roundQty(q float64) float64 {
	return math.Round(q*1000) / 1000
}

func buildStapleSet(staples []string) map[string]struct{} {
	set := make(map[string]struct{}, len(staples)*2)
	for _, s := range staples {
		lower := strings.ToLower(strings.TrimSpace(s))
		if lower == "" {
			continue
		}
		set[lower] = struct{}{}
		if norm := ingredient.Normalize(s); norm != "" {
			set[norm] = struct{}{}
		}
	}
	return set
}

func isStaple(rawName, normName string, staples map[string]struct{}) bool {
	if _, ok := staples[strings.ToLower(strings.TrimSpace(rawName))]; ok {
		return true
	}
	_, ok := staples[normName]
	return ok
}

// AddOneOffItem appends a manual one-off item to the list. A quantity of 0
// defaults to 1; negative, NaN, or infinite quantities return ErrInvalidInput.
// Returns the created item.
func (l *List) AddOneOffItem(name string, quantity float64, unit string) (Item, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || ingredient.Normalize(trimmed) == "" {
		return Item{}, fmt.Errorf("%w: item name is required", ErrInvalidInput)
	}
	if math.IsNaN(quantity) || math.IsInf(quantity, 0) || quantity < 0 {
		return Item{}, fmt.Errorf("%w: invalid quantity %v", ErrInvalidInput, quantity)
	}
	if quantity == 0 {
		quantity = 1
	}
	u := normalizeUnit(unit)
	item := Item{
		ID:       uuid.NewString(),
		Name:     trimmed,
		Quantity: roundQty(quantity),
		Unit:     u.canonical,
		Origin:   ItemManual,
	}
	l.Items = append(l.Items, item)
	return item, nil
}

// SetChecked marks the item with itemID as checked or unchecked.
func (l *List) SetChecked(itemID string, checked bool) error {
	for i := range l.Items {
		if l.Items[i].ID == itemID {
			l.Items[i].Checked = checked
			return nil
		}
	}
	return fmt.Errorf("%w: item %q", ErrNotFound, itemID)
}

// CheckItem marks the item with itemID as checked off.
func (l *List) CheckItem(itemID string) error {
	return l.SetChecked(itemID, true)
}

// UncheckItem marks the item with itemID as not checked off.
func (l *List) UncheckItem(itemID string) error {
	return l.SetChecked(itemID, false)
}

// Store defines persistence operations for weekly household shopping lists.
type Store interface {
	Save(list *List) error
	Get(householdID, week string) (*List, error)
	AddOneOffItem(householdID, week, name string, quantity float64, unit string) (Item, error)
	SetChecked(householdID, week, itemID string, checked bool) error
}

// MemoryStore is a thread-safe in-memory implementation of Store.
type MemoryStore struct {
	mu    sync.RWMutex
	lists map[string]*List
}

// NewMemoryStore returns an empty in-memory shopping list store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		lists: make(map[string]*List),
	}
}

func storeKey(householdID, week string) string {
	return strings.TrimSpace(householdID) + "\x00" + strings.TrimSpace(week)
}

func cloneList(l *List) *List {
	cp := *l
	cp.Items = make([]Item, len(l.Items))
	for i, it := range l.Items {
		itCopy := it
		if len(it.Sources) > 0 {
			itCopy.Sources = append([]RecipeReference(nil), it.Sources...)
		}
		cp.Items[i] = itCopy
	}
	return &cp
}

// Save stores or replaces the shopping list for its household and week.
func (s *MemoryStore) Save(list *List) error {
	if list == nil {
		return fmt.Errorf("%w: list is nil", ErrInvalidInput)
	}
	cp := cloneList(list)
	cp.HouseholdID = strings.TrimSpace(cp.HouseholdID)
	cp.Week = strings.TrimSpace(cp.Week)
	if cp.HouseholdID == "" || cp.Week == "" {
		return fmt.Errorf("%w: list requires household ID and week", ErrInvalidInput)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists[storeKey(cp.HouseholdID, cp.Week)] = cp
	return nil
}

// Get returns a copy of the shopping list for householdID and week.
func (s *MemoryStore) Get(householdID, week string) (*List, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	l, ok := s.lists[storeKey(householdID, week)]
	if !ok {
		return nil, fmt.Errorf("%w: household %q week %q", ErrNotFound, householdID, week)
	}
	return cloneList(l), nil
}

// AddOneOffItem adds a one-off item to the stored list for householdID and week.
func (s *MemoryStore) AddOneOffItem(householdID, week, name string, quantity float64, unit string) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.lists[storeKey(householdID, week)]
	if !ok {
		return Item{}, fmt.Errorf("%w: household %q week %q", ErrNotFound, householdID, week)
	}
	return l.AddOneOffItem(name, quantity, unit)
}

// SetChecked updates the checked state of an item on the stored list.
func (s *MemoryStore) SetChecked(householdID, week, itemID string, checked bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.lists[storeKey(householdID, week)]
	if !ok {
		return fmt.Errorf("%w: household %q week %q", ErrNotFound, householdID, week)
	}
	return l.SetChecked(itemID, checked)
}
