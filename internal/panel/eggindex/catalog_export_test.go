package eggindex

import (
	"testing"
	"time"
)

// SetDefaultURLForTest points the default URL at a test server for the
// duration of t, so tests can serve "Halvo's index" locally.
func SetDefaultURLForTest(t testing.TB, raw string) {
	t.Helper()
	old := defaultURL
	defaultURL = raw
	t.Cleanup(func() { defaultURL = old })
}

// CachedSourceForTest returns a source holding a cached index of entries,
// as scanSource reads it from the table.
func CachedSourceForTest(id, url string, signed bool, issued, expires time.Time, entries ...Entry) Source {
	state := StateUnsigned
	if signed {
		state = StateSigned
	}
	return Source{ID: id, URL: url, State: state, Signed: signed, IssuedAt: &issued, ExpiresAt: &expires,
		entries: entries, EggCount: len(entries)}
}

// FreshForTest reports whether s lists and imports the cache of src.
func (s *Service) FreshForTest(src Source) bool { return s.fresh(src) }
