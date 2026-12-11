package conformance

import "testing"

// report fails the test when a check returned an error.
func report(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}
