package household_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
)

func TestAddStaple(t *testing.T) {
	t.Run("adds a staple ingredient to a household", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, _ := newHouseholdWithMember(t, service)

		staple, err := service.AddStaple(context.Background(), created.ID, "Salt")
		if err != nil {
			t.Fatalf("add staple: %v", err)
		}
		if staple.ID == "" || staple.HouseholdID != created.ID || staple.Name != "Salt" {
			t.Fatalf("added staple: got %+v", staple)
		}

		got := listStaples(t, service, created.ID)
		want := []household.Staple{{ID: staple.ID, HouseholdID: created.ID, Name: "Salt"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("staples: got %+v, want %+v", got, want)
		}
	})

	t.Run("trims the staple name", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, _ := newHouseholdWithMember(t, service)

		staple, err := service.AddStaple(context.Background(), created.ID, "  Olive Oil  ")
		if err != nil {
			t.Fatalf("add staple: %v", err)
		}
		if staple.Name != "Olive Oil" {
			t.Fatalf("staple name: got %q, want %q", staple.Name, "Olive Oil")
		}
	})

	t.Run("treats adding an existing staple name as a no-op", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, _ := newHouseholdWithMember(t, service)

		first, err := service.AddStaple(context.Background(), created.ID, "Salt")
		if err != nil {
			t.Fatalf("add first staple: %v", err)
		}
		second, err := service.AddStaple(context.Background(), created.ID, "Salt")
		if err != nil {
			t.Fatalf("add duplicate staple: %v", err)
		}
		if second.ID != first.ID {
			t.Fatalf("duplicate staple ID: got %q, want %q", second.ID, first.ID)
		}

		got := listStaples(t, service, created.ID)
		if len(got) != 1 {
			t.Fatalf("staples after duplicate add: got %+v, want one", got)
		}
	})

	t.Run("rejects an empty name", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, _ := newHouseholdWithMember(t, service)

		for _, name := range []string{"", "   "} {
			_, err := service.AddStaple(context.Background(), created.ID, name)
			if !errors.Is(err, household.ErrInvalidInput) {
				t.Errorf("add staple %q: got %v, want ErrInvalidInput", name, err)
			}
		}
	})

	t.Run("rejects an unknown household", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))

		_, err := service.AddStaple(context.Background(), "missing-household", "Salt")
		if !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Fatalf("error: got %v, want ErrHouseholdNotFound", err)
		}
	})
}

func TestListStaples(t *testing.T) {
	t.Run("lists every staple added to a household", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, _ := newHouseholdWithMember(t, service)
		oil, err := service.AddStaple(context.Background(), created.ID, "Oil")
		if err != nil {
			t.Fatalf("add oil: %v", err)
		}
		salt, err := service.AddStaple(context.Background(), created.ID, "Salt")
		if err != nil {
			t.Fatalf("add salt: %v", err)
		}

		got := listStaples(t, service, created.ID)
		want := []household.Staple{
			{ID: oil.ID, HouseholdID: created.ID, Name: "Oil"},
			{ID: salt.ID, HouseholdID: created.ID, Name: "Salt"},
		}
		if len(got) != len(want) {
			t.Fatalf("staples: got %+v, want %+v", got, want)
		}
		for _, staple := range want {
			if _, ok := stapleWithID(got, staple.ID); !ok {
				t.Errorf("staples: got %+v, want to include %+v", got, staple)
			}
		}
	})

	t.Run("returns an empty slice for an unknown household", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))

		got := listStaples(t, service, "missing-household")
		if got == nil || len(got) != 0 {
			t.Errorf("staples: got %#v, want non-nil empty slice", got)
		}
	})
}

func TestRemoveStaple(t *testing.T) {
	t.Run("removes a staple from a household", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, _ := newHouseholdWithMember(t, service)
		staple, err := service.AddStaple(context.Background(), created.ID, "Salt")
		if err != nil {
			t.Fatalf("add staple: %v", err)
		}

		if err := service.RemoveStaple(context.Background(), created.ID, staple.ID); err != nil {
			t.Fatalf("remove staple: %v", err)
		}

		if got := listStaples(t, service, created.ID); len(got) != 0 {
			t.Errorf("staples after removal: got %+v, want none", got)
		}
	})

	t.Run("rejects removing an unknown staple", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		created, _ := newHouseholdWithMember(t, service)

		err := service.RemoveStaple(context.Background(), created.ID, "missing-staple")
		if !errors.Is(err, household.ErrStapleNotFound) {
			t.Fatalf("error: got %v, want ErrStapleNotFound", err)
		}
	})

	t.Run("rejects an unknown household", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))

		err := service.RemoveStaple(context.Background(), "missing-household", "missing-staple")
		if !errors.Is(err, household.ErrHouseholdNotFound) {
			t.Fatalf("error: got %v, want ErrHouseholdNotFound", err)
		}
	})
}

func TestStapleHouseholdIsolation(t *testing.T) {
	t.Run("a household's staples are isolated from another household's", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		first, _ := newHouseholdWithMember(t, service)
		second, _ := newHouseholdWithMember(t, service)
		otherStaple, err := service.AddStaple(context.Background(), second.ID, "Salt")
		if err != nil {
			t.Fatalf("add staple to second household: %v", err)
		}

		if got := listStaples(t, service, first.ID); len(got) != 0 {
			t.Errorf("first household staples: got %+v, want none", got)
		}

		err = service.RemoveStaple(context.Background(), first.ID, otherStaple.ID)
		if !errors.Is(err, household.ErrStapleNotFound) {
			t.Fatalf("cross-household removal error: got %v, want ErrStapleNotFound", err)
		}

		otherStaples := listStaples(t, service, second.ID)
		want := []household.Staple{{ID: otherStaple.ID, HouseholdID: second.ID, Name: "Salt"}}
		if !reflect.DeepEqual(otherStaples, want) {
			t.Fatalf("second household staples after cross-household removal attempt: got %+v, want %+v", otherStaples, want)
		}
	})

	t.Run("the same staple name can exist in two households independently", func(t *testing.T) {
		service := household.NewService(newTestDatabase(t))
		first, _ := newHouseholdWithMember(t, service)
		second, _ := newHouseholdWithMember(t, service)

		firstStaple, err := service.AddStaple(context.Background(), first.ID, "Salt")
		if err != nil {
			t.Fatalf("add staple to first household: %v", err)
		}
		secondStaple, err := service.AddStaple(context.Background(), second.ID, "Salt")
		if err != nil {
			t.Fatalf("add staple to second household: %v", err)
		}
		if firstStaple.ID == secondStaple.ID {
			t.Fatalf("staples in different households shared an ID: %q", firstStaple.ID)
		}

		if err := service.RemoveStaple(context.Background(), first.ID, firstStaple.ID); err != nil {
			t.Fatalf("remove first household staple: %v", err)
		}

		if got := listStaples(t, service, first.ID); len(got) != 0 {
			t.Errorf("first household staples after removal: got %+v, want none", got)
		}
		got := listStaples(t, service, second.ID)
		want := []household.Staple{{ID: secondStaple.ID, HouseholdID: second.ID, Name: "Salt"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("second household staples after first household's removal: got %+v, want %+v", got, want)
		}
	})
}

func stapleWithID(staples []household.Staple, id string) (household.Staple, bool) {
	for _, staple := range staples {
		if staple.ID == id {
			return staple, true
		}
	}
	return household.Staple{}, false
}

func listStaples(t *testing.T, service *household.Service, householdID string) []household.Staple {
	t.Helper()

	staples, err := service.ListStaples(context.Background(), householdID)
	if err != nil {
		t.Fatalf("list staples: %v", err)
	}
	return staples
}
