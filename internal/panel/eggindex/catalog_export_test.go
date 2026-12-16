package eggindex

import "testing"

// SetDefaultURLForTest points the default URL at a test server for the
// duration of t, so tests can serve "Halvo's index" locally.
func SetDefaultURLForTest(t testing.TB, raw string) {
	t.Helper()
	old := defaultURL
	defaultURL = raw
	t.Cleanup(func() { defaultURL = old })
}
