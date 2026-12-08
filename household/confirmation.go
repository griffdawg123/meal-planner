package household

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// PlanConfirmed is published when a household member confirms the household's draft plan. It is
// the trigger for generating the confirmed plan's exact recipes and shopping list.
type PlanConfirmed struct {
	HouseholdID string
	MemberID    string
}

// PlanConfirmedHandler reacts to a confirmed plan, such as by generating its recipes.
type PlanConfirmedHandler func(ctx context.Context, event PlanConfirmed) error

// PlanConfirmedEvents delivers plan-confirmed events from the planning workflow to its
// subscribers. The zero value has no subscribers and is ready to use; it is safe for concurrent use.
type PlanConfirmedEvents struct {
	mu       sync.Mutex
	handlers []PlanConfirmedHandler
}

// Subscribe registers handler to be called for every plan confirmed afterwards.
func (e *PlanConfirmedEvents) Subscribe(handler PlanConfirmedHandler) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.handlers = append(e.handlers, handler)
}

// Publish calls every subscriber with event, in subscription order. A failing subscriber does not
// stop the remaining subscribers from being called; the failures are returned together.
func (e *PlanConfirmedEvents) Publish(ctx context.Context, event PlanConfirmed) error {
	e.mu.Lock()
	handlers := append([]PlanConfirmedHandler(nil), e.handlers...)
	e.mu.Unlock()

	var failures []error
	for _, handler := range handlers {
		if err := handler(ctx, event); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// ConfirmPlan is the planning workflow's confirmation step. It checks that memberID belongs to
// householdID, then publishes PlanConfirmed to every subscriber so the plan's recipes and shopping
// list are generated. A member of another household yields ErrPermissionDenied and a member that
// does not exist yields ErrMemberNotFound, in both cases without anything being published.
func (p *Planner) ConfirmPlan(ctx context.Context, householdID, memberID string) error {
	if err := p.households.AuthorizeMember(ctx, householdID, memberID); err != nil {
		return err
	}
	if err := p.confirmations.Publish(ctx, PlanConfirmed{HouseholdID: householdID, MemberID: memberID}); err != nil {
		return fmt.Errorf("publish confirmed plan for household %q: %w", householdID, err)
	}
	return nil
}
