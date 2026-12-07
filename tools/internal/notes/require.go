package notes

import "testing"

// Require resolves the private path rel for a test that checks the real
// repository's internal notes (a spec, the release checklist). In public
// mode it skips the test with the same "internal notes not present" line the
// tools print: the input does not exist there, it is not a failing check.
func Require(t testing.TB, root, rel string) string {
	t.Helper()
	p, ok := Resolve(root, rel)
	if !ok {
		t.Skipf("internal notes not present: %s skipped", rel)
	}
	return p
}
