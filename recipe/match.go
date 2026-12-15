package recipe

import (
	"errors"
	"fmt"
	"strings"

	"github.com/griffdawg123/meal-planner/household"
)

// ErrNoSuitableRecipe is returned by FindSuitable when no stored recipe matches the planned
// dinner while satisfying every attending member's hard constraints and recent-history exclusions.
var ErrNoSuitableRecipe = errors.New("no suitable recipe")

// MatchRequest describes the planned dinner and resolved preferences for one night when searching
// a household's stored recipes for a reusable match.
type MatchRequest struct {
	Dinner          household.DraftDinner
	HardConstraints []household.Preference
	SoftPreferences []household.WeightedPreference
	// RecentRecipeIDs lists recipe IDs to avoid reusing (such as recipes already used recently or
	// earlier in the same week).
	RecentRecipeIDs []string
}

// FindSuitable searches candidates for a stored recipe suitable for req. A candidate is suitable
// only when:
//   - its ID is not in req.RecentRecipeIDs;
//   - if req.Dinner.Title is non-blank, its title matches req.Dinner.Title (case-insensitive,
//     trimmed); and
//   - it does not break any of req.HardConstraints, judged by household.Blocked.
//
// Among suitable candidates, FindSuitable chooses the one with the highest soft-preference score
// (adding Weight for each favorable preference satisfied and subtracting Weight for each adverse
// preference conflicted with), breaking ties in favor of the earlier candidate. If no candidate is
// suitable, it returns an error wrapping ErrNoSuitableRecipe.
func FindSuitable(candidates []Recipe, req MatchRequest) (Recipe, error) {
	recent := make(map[string]struct{}, len(req.RecentRecipeIDs))
	for _, id := range req.RecentRecipeIDs {
		recent[id] = struct{}{}
	}
	wantTitle := strings.TrimSpace(req.Dinner.Title)

	best, bestScore, found := Recipe{}, 0.0, false
	for _, candidate := range candidates {
		if _, skip := recent[candidate.ID]; skip {
			continue
		}
		if wantTitle != "" && !strings.EqualFold(strings.TrimSpace(candidate.Title), wantTitle) {
			continue
		}
		meal := household.Meal{
			Title:       candidate.Title,
			Description: candidate.Description,
			Satisfies:   candidate.Satisfies,
			Conflicts:   candidate.Conflicts,
		}
		if household.Blocked(meal, req.HardConstraints) {
			continue
		}

		score := scoreRecipe(candidate, req.SoftPreferences)
		if !found || score > bestScore {
			best, bestScore, found = candidate, score, true
		}
	}

	if !found {
		return Recipe{}, fmt.Errorf("%w for %q on %s", ErrNoSuitableRecipe, req.Dinner.Title, req.Dinner.Night)
	}
	return best, nil
}

func scoreRecipe(r Recipe, preferences []household.WeightedPreference) float64 {
	score := 0.0
	for _, pref := range preferences {
		switch pref.Category {
		case household.Allergy, household.DietaryRestriction, household.Dislike:
			if hasTag(r.Conflicts, pref.Value) {
				score -= pref.Weight
			}
		default:
			if hasTag(r.Satisfies, pref.Value) {
				score += pref.Weight
			}
		}
	}
	return score
}

func hasTag(tags []string, value string) bool {
	for _, tag := range tags {
		if strings.EqualFold(tag, value) {
			return true
		}
	}
	return false
}
