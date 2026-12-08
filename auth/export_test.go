package auth

import "testing"

// SetShouldPrune replaces the pruning sampling check for the duration of the test.
func SetShouldPrune(t *testing.T, f func() bool) {
	t.Helper()
	original := shouldPrune
	shouldPrune = f
	t.Cleanup(func() { shouldPrune = original })
}
