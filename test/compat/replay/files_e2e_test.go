//go:build halvo_e2e

package replay_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// serveFiles starts the File API on the loopback address, which only a panel
// of a test build reaches. That is the way to replay the routes of the files
// elsewhere than on Linux, where a firewall could ask about another address.
func serveFiles(t testing.TB, h http.Handler) (address string, pin []byte) {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL, nil
}
