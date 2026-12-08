package household

import (
	"context"
	"errors"
	"sync"
)

// DraftDinnerRevised is published when one night of a household's draft plan is replaced. Unlike
// DraftPlanCreated it carries only the night that changed, not a whole plan.
type DraftDinnerRevised struct {
	HouseholdID string
	Dinner      DraftDinner
}

// DraftDinnerRevisedHandler reacts to a revised dinner, such as by telling household members.
type DraftDinnerRevisedHandler func(ctx context.Context, event DraftDinnerRevised) error

// DraftDinnerRevisedEvents delivers draft-dinner-revised events from the planning workflow to its
// subscribers. The zero value has no subscribers and is ready to use; it is safe for concurrent use.
type DraftDinnerRevisedEvents struct {
	mu       sync.Mutex
	handlers []DraftDinnerRevisedHandler
}

// Subscribe registers handler to be called for every revision published afterwards.
func (e *DraftDinnerRevisedEvents) Subscribe(handler DraftDinnerRevisedHandler) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.handlers = append(e.handlers, handler)
}

// Publish calls every subscriber with event, in subscription order. A failing subscriber does not
// stop the remaining subscribers from being called; the failures are returned together.
func (e *DraftDinnerRevisedEvents) Publish(ctx context.Context, event DraftDinnerRevised) error {
	e.mu.Lock()
	handlers := append([]DraftDinnerRevisedHandler(nil), e.handlers...)
	e.mu.Unlock()

	var failures []error
	for _, handler := range handlers {
		if err := handler(ctx, event); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
