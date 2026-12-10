// Package ingredient provides pure text-normalization helpers for comparing ingredient names,
// independent of any recipe or shopping-list schema.
package ingredient

import (
	"strings"
	"unicode"
)

// invariantPlurals holds words that look plural but are already singular, or have no singular
// form, in common cooking usage, and whose ending would otherwise be folded by a suffix rule
// below. Words ending in "ss" or "us" (e.g. "hummus", "couscous", "swiss") need no entry here: the
// suffix rules already leave them unchanged.
var invariantPlurals = map[string]bool{
	"molasses": true,
}

// Normalize folds an ingredient name to a canonical form for matching, so that strings referring
// to the same ingredient, such as "Onions" and "onion", compare equal.
//
// It case-folds the input, normalizes punctuation and whitespace, and singularizes each word with
// basic English pluralization rules (e.g. "tomatoes" -> "tomato", "boxes" -> "box",
// "berries" -> "berry", "onions" -> "onion"). Singularization is a heuristic, not a dictionary
// lookup: irregular plurals such as "leaves" -> "leaf" or "knives" -> "knife" are not folded, and a
// handful of words that look plural but are not (e.g. "hummus", "couscous") are left unchanged.
func Normalize(name string) string {
	folded := foldPunctuationAndCase(name)
	words := strings.Fields(folded)
	for i, w := range words {
		words[i] = singularize(w)
	}
	return strings.Join(words, " ")
}

// foldPunctuationAndCase lowercases name and replaces any rune that is not a letter, digit, space,
// or hyphen with a space, so that punctuation such as commas and parentheses does not glue
// adjacent words together. Runs of whitespace collapse to a single space, and the result is
// trimmed.
func foldPunctuationAndCase(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		r = unicode.ToLower(r)
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	return strings.TrimSpace(b.String())
}

// singularize applies basic English pluralization rules in reverse to fold a plural word to its
// singular form. Words shorter than four runes, and words in invariantPlurals, are returned
// unchanged.
func singularize(word string) string {
	if invariantPlurals[word] {
		return word
	}
	if len([]rune(word)) <= 3 {
		return word
	}

	switch {
	case strings.HasSuffix(word, "ies"):
		return strings.TrimSuffix(word, "ies") + "y"
	case endsWithSibilantPlusEs(word) || strings.HasSuffix(word, "oes"):
		return strings.TrimSuffix(word, "es")
	case strings.HasSuffix(word, "ss"), strings.HasSuffix(word, "us"):
		return word
	case strings.HasSuffix(word, "s"):
		return strings.TrimSuffix(word, "s")
	default:
		return word
	}
}

// endsWithSibilantPlusEs reports whether word ends in one of the English sibilant-plural suffixes
// "ses", "xes", "zes", "ches", or "shes", as in "boxes" or "batches".
func endsWithSibilantPlusEs(word string) bool {
	for _, suffix := range [...]string{"ses", "xes", "zes", "ches", "shes"} {
		if strings.HasSuffix(word, suffix) {
			return true
		}
	}
	return false
}
