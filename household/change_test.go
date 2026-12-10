package household_test

import (
	"errors"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
)

func TestChangeValidate(t *testing.T) {
	valid := []struct {
		name   string
		change household.Change
	}{
		{"away on several nights", household.AwayNightChange{MemberID: "member-1", Nights: []string{"2026-10-06", "2026-10-08"}}},
		{"home again on a night", household.AwayNightChange{MemberID: "member-1", Nights: []string{"2026-10-06"}, Present: true}},
		{"replacement with a request", household.ReplacementChange{Night: "2026-10-09", Request: "something vegetarian"}},
		{"replacement without a request", household.ReplacementChange{Night: "2026-10-09"}},
		{"one-off item", household.OneOffItemChange{Item: "dishwashing liquid"}},
	}
	for _, tt := range valid {
		t.Run("accepts "+tt.name, func(t *testing.T) {
			if err := tt.change.Validate(); err != nil {
				t.Fatalf("validate %+v: %v", tt.change, err)
			}
		})
	}

	invalid := []struct {
		name   string
		change household.Change
	}{
		{"an away change without a member", household.AwayNightChange{MemberID: " ", Nights: []string{"2026-10-06"}}},
		{"an away change without nights", household.AwayNightChange{MemberID: "member-1", Nights: []string{}}},
		{"an away change with one malformed night among valid ones", household.AwayNightChange{MemberID: "member-1", Nights: []string{"2026-10-06", "Tuesday"}}},
		{"an away change on a date that does not exist", household.AwayNightChange{MemberID: "member-1", Nights: []string{"2026-02-30"}}},
		{"a replacement without a night", household.ReplacementChange{Request: "something vegetarian"}},
		{"a replacement on a night that is not zero-padded", household.ReplacementChange{Night: "2026-10-9"}},
		{"a blank one-off item", household.OneOffItemChange{Item: " \t"}},
	}
	for _, tt := range invalid {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			if err := tt.change.Validate(); !errors.Is(err, household.ErrInvalidInput) {
				t.Fatalf("validate %+v: got %v, want ErrInvalidInput", tt.change, err)
			}
		})
	}
}
