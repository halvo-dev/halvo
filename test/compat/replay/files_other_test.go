//go:build !linux && !halvo_e2e

package replay_test

import (
	"net/http"
	"testing"
)

// serveFiles starts nothing: this panel reaches no node on the loopback
// address, and a firewall could ask about another one. The test then says that
// the routes of the files are not replayed; -tags halvo_e2e replays them.
func serveFiles(testing.TB, http.Handler) (address string, pin []byte) { return "", nil }
