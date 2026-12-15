// Package recipe defines the household recipe book's data model and SQLite storage service:
// a stored recipe's title, description, ingredients, portions, instructions, preference tags,
// and provenance.
package recipe

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// ErrInvalidInput identifies an error that callers can safely present to a user.
var ErrInvalidInput = errors.New("invalid recipe input")

// SourceType names how a recipe entered the household's recipe book.
type SourceType string

const (
	// Manual is a recipe a household member typed in themselves.
	Manual SourceType = "manual"
	// Imported is a recipe brought in from a website, as described by docs/product-spec.md's
	// recipe book section: it retains the source URL and, when available, author attribution.
	Imported SourceType = "imported"
	// Generated is a recipe an LLM wrote, such as llm.Provider.GenerateRecipe's result once a
	// household member saves it.
	Generated SourceType = "generated"
)

// Ingredient is one line of a recipe's ingredient list, such as 400 g of rice or 2 eggs. Unit is
// empty for counted ingredients.
type Ingredient struct {
	Name     string
	Quantity float64
	Unit     string
}

// Validate requires a non-blank name and a positive, finite quantity.
func (i Ingredient) Validate() error {
	if strings.TrimSpace(i.Name) == "" {
		return errors.New("name is required")
	}
	if !(i.Quantity > 0) || math.IsInf(i.Quantity, 1) {
		return fmt.Errorf("quantity %v must be a positive, finite amount", i.Quantity)
	}
	return nil
}

// Source records how a recipe entered the recipe book and the provenance that goes with that
// source. Which fields are set depends on Type: a Manual source has none of the rest; an Imported
// source requires SourceURL and may have Author; a Generated source requires Model and
// GeneratedAt.
type Source struct {
	Type SourceType

	// SourceURL is the page an Imported recipe was imported from. Import should prefer
	// machine-readable recipe metadata such as Schema.org Recipe data, per docs/product-spec.md.
	SourceURL string
	// Author is attribution for an Imported recipe's original author, when the source website
	// provides it.
	Author string

	// Model identifies the language model that produced a Generated recipe, such as a provider
	// and model name (for example "openai/gpt-4o").
	Model string
	// GeneratedAt is when a Generated recipe was produced, an RFC 3339 timestamp.
	GeneratedAt string
}

// Validate requires Type to be one of the SourceType constants, with the provenance fields that
// type requires and none that belong only to another type.
func (s Source) Validate() error {
	switch s.Type {
	case Manual:
		if s.SourceURL != "" || s.Author != "" {
			return fmt.Errorf("%w: a manual source cannot have import provenance", ErrInvalidInput)
		}
		if s.Model != "" || s.GeneratedAt != "" {
			return fmt.Errorf("%w: a manual source cannot have generation provenance", ErrInvalidInput)
		}
	case Imported:
		if strings.TrimSpace(s.SourceURL) == "" {
			return fmt.Errorf("%w: an imported source requires a source URL", ErrInvalidInput)
		}
		if s.Model != "" || s.GeneratedAt != "" {
			return fmt.Errorf("%w: an imported source cannot have generation provenance", ErrInvalidInput)
		}
	case Generated:
		if strings.TrimSpace(s.Model) == "" {
			return fmt.Errorf("%w: a generated source requires a model", ErrInvalidInput)
		}
		if s.GeneratedAt == "" {
			return fmt.Errorf("%w: a generated source requires a generation time", ErrInvalidInput)
		}
		if _, err := time.Parse(time.RFC3339, s.GeneratedAt); err != nil {
			return fmt.Errorf("%w: generated at %q is not an RFC 3339 timestamp", ErrInvalidInput, s.GeneratedAt)
		}
		if s.SourceURL != "" || s.Author != "" {
			return fmt.Errorf("%w: a generated source cannot have import provenance", ErrInvalidInput)
		}
	default:
		return fmt.Errorf("%w: unrecognized source type %q", ErrInvalidInput, s.Type)
	}
	return nil
}

// Recipe is a complete recipe stored in a household's recipe book: what to buy, how much, and how
// to cook it, along with where it came from. ID, HouseholdID, CreatedAt, and UpdatedAt are
// assigned by Service; Validate does not check them.
type Recipe struct {
	ID          string
	HouseholdID string
	Title       string
	Description string
	// Portions is the number of servings the recipe makes.
	Portions    int
	Ingredients []Ingredient
	// Instructions are the cooking steps, in order.
	Instructions []string
	// Satisfies lists preference values the recipe fulfills, such as a cuisine or "under 30 minutes".
	Satisfies []string
	// Conflicts lists preference values the recipe violates, such as an allergen it contains.
	Conflicts []string
	Source    Source
	CreatedAt string
	UpdatedAt string
}

// Validate reports whether the recipe is well formed, returning an error wrapping ErrInvalidInput
// when it is not: it requires a title, at least one portion, at least one well-formed ingredient,
// at least one non-blank instruction step, and a well-formed source. It checks only the recipe's
// own fields, not stored data.
func (r Recipe) Validate() error {
	if strings.TrimSpace(r.Title) == "" {
		return fmt.Errorf("%w: title is required", ErrInvalidInput)
	}
	if r.Portions < 1 {
		return fmt.Errorf("%w: portions must be at least 1, got %d", ErrInvalidInput, r.Portions)
	}
	if len(r.Ingredients) == 0 {
		return fmt.Errorf("%w: at least one ingredient is required", ErrInvalidInput)
	}
	for i, ingredient := range r.Ingredients {
		if err := ingredient.Validate(); err != nil {
			return fmt.Errorf("%w: ingredient %d: %v", ErrInvalidInput, i+1, err)
		}
	}
	if len(r.Instructions) == 0 {
		return fmt.Errorf("%w: at least one instruction step is required", ErrInvalidInput)
	}
	for i, step := range r.Instructions {
		if strings.TrimSpace(step) == "" {
			return fmt.Errorf("%w: step %d is blank", ErrInvalidInput, i+1)
		}
	}
	for i, tag := range r.Satisfies {
		if strings.TrimSpace(tag) == "" {
			return fmt.Errorf("%w: satisfies tag %d is blank", ErrInvalidInput, i+1)
		}
	}
	for i, tag := range r.Conflicts {
		if strings.TrimSpace(tag) == "" {
			return fmt.Errorf("%w: conflicts tag %d is blank", ErrInvalidInput, i+1)
		}
	}
	if err := r.Source.Validate(); err != nil {
		return err
	}
	return nil
}
