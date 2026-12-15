// Package llm defines the language-model work the meal planner relies on, independently of any one
// model provider. Each provider adapter, such as an OpenAI-compatible or Anthropic adapter,
// implements Provider and owns only its prompts and wire format. Everything the application must
// be able to trust is checked here instead, by ValidateRecipe and ValidateIntent, so swapping
// adapters never changes what counts as a usable answer.
//
// A model's answer is a proposal, not a decision. Callers still apply permission checks, hard
// dietary constraints, and confirmation state through the household and telegram packages.
package llm

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/griffdawg123/meal-planner/household"
)

// ErrInvalidResponse identifies a provider answer that does not meet the contract of the operation
// that returned it. Adapters do not return it themselves; ValidateRecipe and ValidateIntent do.
var ErrInvalidResponse = errors.New("invalid model response")

// Provider is the work every model provider adapter performs. An adapter turns each request into a
// prompt for its provider and parses the reply into the result type, returning an error when the
// provider cannot be reached or its reply cannot be parsed. Callers check a successful result with
// the matching Validate function before using it.
type Provider interface {
	// GenerateRecipe writes an exact recipe for a dinner in a confirmed plan.
	GenerateRecipe(ctx context.Context, request RecipeRequest) (Recipe, error)
	// ClassifyIntent reads a household member's chat message and says which change it asks for.
	ClassifyIntent(ctx context.Context, request IntentRequest) (Intent, error)
}

// RecipeRequest asks for a recipe for one dinner, cooked for the members eating it.
type RecipeRequest struct {
	Dinner household.DraftDinner
	// Portions is the number of servings the recipe must make, normally the number of members
	// eating that night.
	Portions int
	// HardConstraints must all be honored, and SoftPreferences should be favored by weight. They
	// are the night's resolved preferences from household.Service.NightPreferences.
	HardConstraints []household.Preference
	SoftPreferences []household.WeightedPreference
}

// Recipe is a complete recipe: what to buy, how much, and how to cook it.
type Recipe struct {
	Title       string
	Portions    int
	Ingredients []Ingredient
	// Steps are the cooking instructions, in order.
	Steps []string
	// Satisfies and Conflicts describe the recipe as household.Meal does: the preference values it
	// fulfills, such as a cuisine or "under 30 minutes", and those it violates, such as an allergen
	// it contains, a diet it breaks, or a disliked ingredient. ValidateRecipe checks them against
	// the request's hard constraints.
	Satisfies []string
	Conflicts []string
}

// Ingredient is one line of a recipe's ingredient list, such as 400 g of rice or 2 eggs. Unit is
// empty for counted ingredients.
type Ingredient struct {
	Name     string
	Quantity float64
	Unit     string
}

// IntentKind names a change a chat message can ask for. Each kind other than IntentUnknown leads to
// a command the telegram package applies, though not always directly: see IntentReplaceDinner.
type IntentKind string

const (
	// IntentMarkAway records that a member is away on Intent.Nights, as telegram.Commands.MarkAway
	// does.
	IntentMarkAway IntentKind = "mark_away"
	// IntentReplaceDinner replaces the dinner on the single night in Intent.Nights with one matching
	// Intent.Request, such as "something vegetarian". It does not map directly onto
	// telegram.Commands.ReplaceDinner, which takes a household.Meal: a meal matching Request must
	// be chosen first, and that step does not exist yet (#228).
	IntentReplaceDinner IntentKind = "replace_dinner"
	// IntentCreatePlan generates a new draft weekly dinner plan for the household, optionally
	// guided by Intent.Request (such as "for 2 people, vegetarian on weekdays").
	IntentCreatePlan IntentKind = "create_plan"
	// IntentConfirmPlan confirms the household's draft plan.
	IntentConfirmPlan IntentKind = "confirm_plan"
	// IntentUnknown is a message that asks for none of the other changes.
	IntentUnknown IntentKind = "unknown"
)

// IntentRequest is a chat message to classify, with what the model needs to resolve who and which
// nights it refers to.
type IntentRequest struct {
	Message string
	// Sender is the member who wrote Message, so "I" can be resolved. It is also in Members.
	Sender household.Member
	// Members are the sender's household's members, so a name in Message can be resolved to an ID.
	Members []household.Member
	// Today is the current YYYY-MM-DD date in the household's timezone, so a day such as "Tuesday"
	// can be resolved to a date.
	Today string
}

// Intent is the change a chat message asks for. Which fields are set depends on Kind.
type Intent struct {
	Kind IntentKind
	// MemberID is the member an IntentMarkAway is about, one of the request's Members.
	MemberID string
	// Nights are YYYY-MM-DD dates: the nights away for IntentMarkAway, or the one night to replace
	// for IntentReplaceDinner.
	Nights []string
	// Request is what an IntentReplaceDinner asks for instead, in the member's words.
	Request string
}

// ValidateRecipe reports whether recipe is a usable answer to request: it has a title, makes the
// requested number of portions, which must be at least one, and has at least one ingredient and
// one step, every ingredient named with a positive, finite quantity and every step non-blank. It
// must also not break any of the request's hard constraints, judged by household.Blocked from its
// Satisfies and Conflicts, the same rule planning uses. Otherwise it returns an error wrapping
// ErrInvalidResponse that says what is wrong.
//
// The hard-constraint check trusts the recipe's Satisfies and Conflicts as the model reports them;
// it cannot tell that a recipe contains an allergen it does not list.
func ValidateRecipe(request RecipeRequest, recipe Recipe) error {
	if strings.TrimSpace(recipe.Title) == "" {
		return invalid("recipe has no title")
	}
	if recipe.Portions < 1 {
		return invalid("recipe makes %d portions, want at least 1", recipe.Portions)
	}
	if recipe.Portions != request.Portions {
		return invalid("recipe makes %d portions, want %d", recipe.Portions, request.Portions)
	}
	if len(recipe.Ingredients) == 0 {
		return invalid("recipe has no ingredients")
	}
	for i, ingredient := range recipe.Ingredients {
		if strings.TrimSpace(ingredient.Name) == "" {
			return invalid("ingredient %d has no name", i+1)
		}
		if !(ingredient.Quantity > 0) || math.IsInf(ingredient.Quantity, 1) {
			return invalid("ingredient %q has quantity %v, want a positive, finite amount", ingredient.Name, ingredient.Quantity)
		}
	}
	if len(recipe.Steps) == 0 {
		return invalid("recipe has no steps")
	}
	for i, step := range recipe.Steps {
		if strings.TrimSpace(step) == "" {
			return invalid("step %d is blank", i+1)
		}
	}
	meal := household.Meal{Title: recipe.Title, Satisfies: recipe.Satisfies, Conflicts: recipe.Conflicts}
	if household.Blocked(meal, request.HardConstraints) {
		return invalid("recipe %q breaks a hard constraint", recipe.Title)
	}
	return nil
}

// ValidateIntent reports whether intent is a usable answer to request. Its kind must be one of the
// IntentKind constants. An IntentMarkAway must name one of the request's members and at least one
// night; an IntentReplaceDinner must name exactly one night and say what to replace the dinner
// with. Every night must be a YYYY-MM-DD date. Otherwise it returns an error wrapping
// ErrInvalidResponse that says what is wrong.
//
// A valid intent is not yet permitted: the command that applies it still authorizes the member and
// checks the household's constraints.
func ValidateIntent(request IntentRequest, intent Intent) error {
	switch intent.Kind {
	case IntentMarkAway:
		if !hasMember(request.Members, intent.MemberID) {
			return invalid("away intent names member %q, who is not in the household", intent.MemberID)
		}
		if len(intent.Nights) == 0 {
			return invalid("away intent names no nights")
		}
	case IntentReplaceDinner:
		if len(intent.Nights) != 1 {
			return invalid("replace intent names %d nights, want 1", len(intent.Nights))
		}
		if strings.TrimSpace(intent.Request) == "" {
			return invalid("replace intent does not say what to replace the dinner with")
		}
	case IntentCreatePlan, IntentConfirmPlan, IntentUnknown:
	default:
		return invalid("unknown intent kind %q", intent.Kind)
	}
	for _, night := range intent.Nights {
		if _, err := time.Parse(time.DateOnly, night); err != nil {
			return invalid("night %q is not a YYYY-MM-DD date", night)
		}
	}
	return nil
}

// ErrNoChange identifies an intent that asks for no change to household data, so ChangeFor has no
// household.Change to return: an IntentUnknown, or an IntentConfirmPlan, which the caller applies
// through the planning workflow's confirmation step instead.
var ErrNoChange = errors.New("intent asks for no household change")

// ChangeFor turns intent, the classified answer to request, into the one structured change it asks
// for, which the caller passes through the permission and constraint gate before applying it. It
// first checks intent with ValidateIntent and returns that error if it fails. An IntentMarkAway
// becomes a household.AwayNightChange marking the member away, and an IntentReplaceDinner becomes
// a household.ReplacementChange. Other valid intents yield ErrNoChange.
//
// ChangeFor only describes the change: it reads and writes no household data. The change does not
// share memory with intent, so later edits to one never alter the other.
func ChangeFor(request IntentRequest, intent Intent) (household.Change, error) {
	if err := ValidateIntent(request, intent); err != nil {
		return nil, err
	}
	switch intent.Kind {
	case IntentMarkAway:
		return household.AwayNightChange{MemberID: intent.MemberID, Nights: slices.Clone(intent.Nights)}, nil
	case IntentReplaceDinner:
		return household.ReplacementChange{Night: intent.Nights[0], Request: intent.Request}, nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrNoChange, intent.Kind)
	}
}

func hasMember(members []household.Member, id string) bool {
	for _, member := range members {
		if member.ID == id {
			return true
		}
	}
	return false
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidResponse, fmt.Sprintf(format, args...))
}

type progressKey struct{}

// WithProgress returns a copy of ctx whose model calls report a streamed reply's progress to
// report, such as to show a waiting user that a slow model is still working. report receives the
// number of streamed chunks received so far, about one token each, counting reasoning a model
// emits before its answer. Adapters call it on the goroutine that made the call.
func WithProgress(ctx context.Context, report func(tokens int)) context.Context {
	return context.WithValue(ctx, progressKey{}, report)
}

// ReportProgress passes tokens to the report function ctx carries from WithProgress, if any.
// Provider adapters call it as a streamed reply arrives.
func ReportProgress(ctx context.Context, tokens int) {
	if report, ok := ctx.Value(progressKey{}).(func(int)); ok && report != nil {
		report(tokens)
	}
}
