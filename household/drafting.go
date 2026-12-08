package household

import (
	"context"
	"fmt"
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
func (p *Planner) ValidateRevisionsWith(validate func(DraftDinner) error) {
	p.revisionValidator = validate
}

// CreateDraftPlan resolves the household's preferences for each night, chooses a dinner per night as
// PlanDinners does, replaces the household's stored draft dinners with exactly this draft's dinners, and publishes
// the draft to every subscriber. Nothing is stored or published if a draft cannot be planned. If a subscriber fails, the draft is still returned along with the failure.
func (p *Planner) CreateDraftPlan(ctx context.Context, householdID string, nights []string, candidates, recent []Meal) ([]Meal, error) {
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

// ReviseDinner replaces one night's dinner with meal, as when a member asks for a different dinner.
// The household's preferences for that night are resolved first, and a meal that breaks any hard
// constraint of a member present that night yields ErrHardConstraint with nothing stored or
// published. A night that is not in the household's current draft yields ErrNightNotDrafted, and a
// dinner that fails the validator set by ValidateRevisionsWith yields ErrInvalidInput, again with
// nothing stored or published. Otherwise the household's stored dinner for the night is replaced and
// the revision is published to every subscriber of DraftDinnerRevisedEvents.
func (p *Planner) ReviseDinner(ctx context.Context, householdID, night string, meal Meal) error {
	drafted, err := p.households.DraftDinners(ctx, householdID)
	if err != nil {
		return err
	}
	found := false
	for _, existing := range drafted {
		if existing.Night == night {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrNightNotDrafted, night)
	}

	// The hard-constraint check below and the SaveDraftDinners write further down run in separate
	// transactions, so a preference or away night changed in between is not reflected in the meal
	// that gets stored. That window is accepted for now: a revision is a single member's quick
	// request, the window is milliseconds wide, and closing it would mean one transaction spanning
	// the preference reads and the save.
	preferences, err := p.households.NightPreferences(ctx, householdID, night)
	if err != nil {
		return err
	}
	if blocked(meal, preferences.HardConstraints) {
		return fmt.Errorf("%w: %q on %s", ErrHardConstraint, meal.Title, night)
	}

	dinner := DraftDinner{Night: night, Title: meal.Title, Description: meal.Description}
	if p.revisionValidator != nil {
		if err := p.revisionValidator(dinner); err != nil {
			return fmt.Errorf("%w: revised dinner on %s: %w", ErrInvalidInput, night, err)
		}
	}
	if err := p.households.SaveDraftDinners(ctx, householdID, dinner); err != nil {
		return err
	}
	if err := p.revisions.Publish(ctx, DraftDinnerRevised{HouseholdID: householdID, Dinner: dinner}); err != nil {
		return fmt.Errorf("publish revised dinner for household %q: %w", householdID, err)
	}
	return nil
}
