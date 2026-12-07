package paneltest

import (
	"testing"
	"time"
)

// Eventually polls cond until it holds and fails the test with what if it
// does not within the given time. It is the one wait for conditions that a
// test cannot await as an event and that synctest cannot fake: the panel's
// own goroutines behind real connections, PostgreSQL and real HTTP servers.
func Eventually(t testing.TB, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not reached within %s", what, within)
		}
		time.Sleep(5 * time.Millisecond) //nolint:forbidigo // polls real goroutines, PostgreSQL or servers (see above)
	}
}
