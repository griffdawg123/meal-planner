package auth

import "testing"

// SetShouldPrune replaces the pruning sampling check for the duration of the test.
func SetShouldPrune(t *testing.T, f func() bool) {
	t.Helper()
	original := shouldPrune
	shouldPrune = f
	t.Cleanup(func() { shouldPrune = original })
}

// PruneStatements returns the exact SQL pruneExpired runs, with the number of bound parameters.
func PruneStatements() map[string]struct {
	SQL    string
	Params int
} {
	type stmt = struct {
		SQL    string
		Params int
	}
	return map[string]stmt{
		"magic_link_expires_at":  {pruneExpiredLinksSQL, 1},
		"magic_link_used":        {pruneUsedLinksSQL, 0},
		"web_session_expires_at": {pruneSessionsSQL, 1},
	}
}
