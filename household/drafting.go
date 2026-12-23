package household

import (
	"context"
	"fmt"
	"strings"
)

// Planner is the planning workflow: it produces a household's draft plan and publishes it to the
// draft-plan-created subscribers.
type Planner struct {
	households *Service
	events     *DraftPlanEvents

	confirmations *PlanConfirmedEvents
	revisions     *DraftDinnerRevisedEvents

	revisionValidator func(DraftDinner) error
}

// NewPlanner returns a planner that resolves preferences through households and publishes each draft
// it creates to events.
func NewPlanner(households *Service, events *DraftPlanEvents) *Planner {
	return &Planner{households: households, events: events, confirmations: &PlanConfirmedEvents{}, revisions: &DraftDinnerRevisedEvents{}}
}

// PlanConfirmedEvents returns the events ConfirmPlan publishes to, for subscribing to confirmed plans.
func (p *Planner) PlanConfirmedEvents() *PlanConfirmedEvents {
	return p.confirmations
}

// DraftDinnerRevisedEvents returns the events ReviseDinner publishes to, for subscribing to revisions.
func (p *Planner) DraftDinnerRevisedEvents() *DraftDinnerRevisedEvents {
	return p.revisions
}

// ValidateRevisionsWith sets a check that every revised dinner must pass before ReviseDinner stores it,
// so a revision that a subscriber could not publish is rejected rather than stored and then reported
// as a failure. An error from validate is returned from ReviseDinner wrapped in ErrInvalidInput. The
// telegram package's ValidateDinnerRevision applies the rules its message formatter enforces.
//
// ValidateRevisionsWith writes an unsynchronized field, so it must be called while wiring up the
// planner, before any goroutine calls ReviseDinner. Calling it concurrently with ReviseDinner is a
// data race. A planner that never has it called does not validate revisions.
func (p *Planner) ValidateRevisionsWith(validate func(DraftDinner) error) {
	p.revisionValidator = validate
}

// CreateDraftPlan resolves the household's preferences for each night, chooses a dinner per night as
// PlanDinners does, replaces the household's stored draft dinners with exactly this draft's dinners, and publishes
// the draft to every subscriber. Duplicate nights are rejected with ErrInvalidInput. Nothing is stored or published if a draft cannot be planned. If a subscriber fails, the draft is still returned along with the failure.
func (p *Planner) CreateDraftPlan(ctx context.Context, householdID string, nights []string, candidates, recent []Meal) ([]Meal, error) {
	seen := make(map[string]struct{}, len(nights))
	for _, night := range nights {
		if _, dup := seen[night]; dup {
			return nil, fmt.Errorf("%w: duplicate night %q", ErrInvalidInput, night)
		}
		seen[night] = struct{}{}
	}
	preferences := make([]NightPreferences, 0, len(nights))
	for _, night := range nights {
		resolved, err := p.households.NightPreferences(ctx, householdID, night)
		if err != nil {
			return nil, err
		}
		preferences = append(preferences, resolved)
	}
	dinners, err := PlanDinners(preferences, candidates, recent)
	if err != nil {
		return nil, err
	}

	event := DraftPlanCreated{HouseholdID: householdID, Dinners: make([]DraftDinner, 0, len(dinners))}
	for i, dinner := range dinners {
		event.Dinners = append(event.Dinners, DraftDinner{Night: nights[i], Title: dinner.Title, Description: dinner.Description})
	}
	if err := p.households.ReplaceDraftDinners(ctx, householdID, event.Dinners...); err != nil {
		return nil, err
	}
	if err := p.events.Publish(ctx, event); err != nil {
		return dinners, fmt.Errorf("publish draft plan for household %q: %w", householdID, err)
	}
	return dinners, nil
}

// ApplyDraftPlan validates an explicit per-night list of proposed meals against each night's hard
// constraints for householdID, replaces the household's stored draft dinners, and publishes
// DraftPlanCreated to every subscriber. Duplicate nights, mismatched slice lengths, blank titles,
// or invalid dates return ErrInvalidInput; any meal breaking a present member's hard constraint
// returns ErrHardConstraint with nothing stored or published.
func (p *Planner) ApplyDraftPlan(ctx context.Context, householdID string, nights []string, meals []Meal) ([]Meal, error) {
	if len(nights) == 0 || len(nights) != len(meals) {
		return nil, fmt.Errorf("%w: nights (%d) and meals (%d) must be non-empty and equal length", ErrInvalidInput, len(nights), len(meals))
	}
	seen := make(map[string]struct{}, len(nights))
	for i, night := range nights {
		if err := validateNight(night); err != nil {
			return nil, err
		}
		if _, dup := seen[night]; dup {
			return nil, fmt.Errorf("%w: duplicate night %q", ErrInvalidInput, night)
		}
		seen[night] = struct{}{}
		if strings.TrimSpace(meals[i].Title) == "" {
			return nil, fmt.Errorf("%w: meal on %s has no title", ErrInvalidInput, night)
		}
	}

	event := DraftPlanCreated{HouseholdID: householdID, Dinners: make([]DraftDinner, 0, len(nights))}
	normalized := make([]Meal, len(meals))
	for i, night := range nights {
		resolved, err := p.households.NightPreferences(ctx, householdID, night)
		if err != nil {
			return nil, err
		}
		if Blocked(meals[i], resolved.HardConstraints) {
			return nil, fmt.Errorf("%w: %q on %s", ErrHardConstraint, meals[i].Title, night)
		}
		cleaned := meals[i]
		cleaned.Title = strings.TrimSpace(cleaned.Title)
		cleaned.Description = strings.TrimSpace(cleaned.Description)
		normalized[i] = cleaned
		event.Dinners = append(event.Dinners, DraftDinner{
			Night:       night,
			Title:       cleaned.Title,
			Description: cleaned.Description,
		})
	}

	if err := p.households.ReplaceDraftDinners(ctx, householdID, event.Dinners...); err != nil {
		return nil, err
	}
	if err := p.events.Publish(ctx, event); err != nil {
		return normalized, fmt.Errorf("publish draft plan for household %q: %w", householdID, err)
	}
	return normalized, nil
}

// ReviseDinner replaces one night's dinner with meal, as when a member asks for a different dinner.
// The meal's title and description are stored with surrounding whitespace trimmed.
//
// Checks run in this order, and the first failure is returned with nothing stored or published:
//
//  1. a night that is not a YYYY-MM-DD date yields ErrInvalidInput;
//  2. an unknown household yields ErrHouseholdNotFound;
//  3. a meal that breaks a hard constraint of a member present that night yields ErrHardConstraint;
//  4. a dinner that fails the validator set by ValidateRevisionsWith yields ErrInvalidInput;
//  5. a night that is not in the household's current draft yields ErrNightNotDrafted.
//
// The drafted-night check is last because it is made by the save itself, as a conditional update
// inside the save's transaction. That keeps it atomic with the write, so a concurrent CreateDraftPlan
// cannot replace the draft in between and have a removed night re-created. The consequence is that
// an unsafe meal for an undrafted night reports ErrHardConstraint rather than ErrNightNotDrafted, so
// a hard constraint is never masked. Otherwise the stored dinner for the night is replaced and the
// revision is published to every subscriber of DraftDinnerRevisedEvents.
func (p *Planner) ReviseDinner(ctx context.Context, householdID, night string, meal Meal) error {
	if err := validateNight(night); err != nil {
		return err
	}

	// The hard-constraint check below and the save further down run in separate transactions, so a
	// preference or away night changed in between is not reflected in the meal that gets stored.
	// That window is accepted for now: a revision is a single member's quick request, the window is
	// milliseconds wide, and closing it would mean one transaction spanning the preference reads and
	// the save.
	preferences, err := p.households.NightPreferences(ctx, householdID, night)
	if err != nil {
		return err
	}
	if Blocked(meal, preferences.HardConstraints) {
		return fmt.Errorf("%w: %q on %s", ErrHardConstraint, meal.Title, night)
	}

	dinner := DraftDinner{Night: night, Title: strings.TrimSpace(meal.Title), Description: strings.TrimSpace(meal.Description)}
	if p.revisionValidator != nil {
		if err := p.revisionValidator(dinner); err != nil {
			return fmt.Errorf("%w: revised dinner on %s: %w", ErrInvalidInput, night, err)
		}
	}
	if err := p.households.reviseDraftDinner(ctx, householdID, dinner); err != nil {
		return err
	}
	if err := p.revisions.Publish(ctx, DraftDinnerRevised{HouseholdID: householdID, Dinner: dinner}); err != nil {
		return fmt.Errorf("publish revised dinner for household %q: %w", householdID, err)
	}
	return nil
}
