package household

import (
	"fmt"
	"strings"
)

// Change is a structured, reviewable change to a household's data, produced from one parsed chat
// intent such as "I'm out on Tuesday". A Change only describes what should change: it mutates
// nothing itself, so it can be shown to members and checked for permissions and hard constraints
// before anything is applied. Every Change is one of AwayNightChange, ReplacementChange, or
// OneOffItemChange.
type Change interface {
	// Validate reports whether the change is well formed, returning an error wrapping
	// ErrInvalidInput when it is not. It checks only the change's own fields, not stored data.
	Validate() error

	change()
}

// AwayNightChange marks a member as away from dinner on each of Nights, as in "I'm out on Tuesday",
// or, when Present is set, as home again on nights they were previously away. Nights are
// YYYY-MM-DD dates in the household's timezone.
type AwayNightChange struct {
	MemberID string
	Nights   []string
	Present  bool
}

// ReplacementChange replaces the draft dinner on Night, as in "Replace Friday with something
// vegetarian". Request is what the member asked the new dinner to be, such as "something
// vegetarian"; it is empty when they asked only for something different.
type ReplacementChange struct {
	Night   string
	Request string
}

// OneOffItemChange adds Item to the household's current shopping list, as in "We are out of
// dishwashing liquid". The item stays on the list until it is checked off or the list is archived.
type OneOffItemChange struct {
	Item string
}

func (AwayNightChange) change()   {}
func (ReplacementChange) change() {}
func (OneOffItemChange) change()  {}

// Validate requires a member and at least one night, each a YYYY-MM-DD date.
func (c AwayNightChange) Validate() error {
	if strings.TrimSpace(c.MemberID) == "" {
		return fmt.Errorf("%w: away night change requires a member", ErrInvalidInput)
	}
	if len(c.Nights) == 0 {
		return fmt.Errorf("%w: away night change requires at least one night", ErrInvalidInput)
	}
	for _, night := range c.Nights {
		if err := validateNight(night); err != nil {
			return err
		}
	}
	return nil
}

// Validate requires Night to be a YYYY-MM-DD date. Request is optional.
func (c ReplacementChange) Validate() error {
	return validateNight(c.Night)
}

// Validate requires a non-blank item.
func (c OneOffItemChange) Validate() error {
	if strings.TrimSpace(c.Item) == "" {
		return fmt.Errorf("%w: one-off item change requires an item", ErrInvalidInput)
	}
	return nil
}
