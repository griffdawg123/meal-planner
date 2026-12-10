package ingredient

import "testing"

func TestNormalize(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty string", "", ""},
		{"already normalized", "onion", "onion"},
		{"uppercase", "ONION", "onion"},
		{"mixed case", "Onion", "onion"},
		{"simple plural", "onions", "onion"},
		{"leading and trailing whitespace", "  onion  ", "onion"},
		{"internal whitespace collapses", "red   onion", "red onion"},
		{"tab and newline whitespace", "red\tonion\n", "red onion"},
		{"trailing comma", "onion,", "onion"},
		{"parenthetical note", "onion (diced)", "onion diced"},
		{"multi-word plural", "green onions", "green onion"},
		{"ies plural", "berries", "berry"},
		{"ies plural cherries", "cherries", "cherry"},
		{"oes plural tomatoes", "tomatoes", "tomato"},
		{"oes plural potatoes", "potatoes", "potato"},
		{"sibilant es plural boxes", "boxes", "box"},
		{"sibilant es plural dishes", "dishes", "dish"},
		{"sibilant es plural batches", "batches", "batch"},
		{"short word unchanged", "egg", "egg"},
		{"short plural unchanged", "gas", "gas"},
		{"invariant plural hummus", "hummus", "hummus"},
		{"invariant plural couscous", "couscous", "couscous"},
		{"invariant plural asparagus", "asparagus", "asparagus"},
		{"invariant plural molasses", "molasses", "molasses"},
		{"double s plural glasses", "glasses", "glass"},
		{"hyphenated word preserved", "stir-fry sauce", "stir-fry sauce"},
		{"digits preserved", "2% milk", "2 milk"},
		{"already singular word unaffected", "milk", "milk"},
		{"idempotent on normalized plural result", "onion", "onion"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Normalize(tc.in)
			if got != tc.want {
				t.Errorf("Normalize(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestNormalizeIsIdempotent(t *testing.T) {
	inputs := []string{"Onions", "Tomatoes", "  Green Onions, diced ", "hummus", "stir-fry sauce"}
	for _, in := range inputs {
		once := Normalize(in)
		twice := Normalize(once)
		if once != twice {
			t.Errorf("Normalize not idempotent for %q: Normalize(in)=%q, Normalize(Normalize(in))=%q", in, once, twice)
		}
	}
}

func TestNormalizeMatchesEquivalentForms(t *testing.T) {
	pairs := [][2]string{
		{"Onion", "onions"},
		{"Tomato", "Tomatoes"},
		{" Green Onion ", "green onions"},
		{"BOX", "boxes"},
	}
	for _, p := range pairs {
		a, b := Normalize(p[0]), Normalize(p[1])
		if a != b {
			t.Errorf("expected %q and %q to normalize equal, got %q and %q", p[0], p[1], a, b)
		}
	}
}
