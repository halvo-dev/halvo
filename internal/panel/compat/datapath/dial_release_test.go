//go:build !halvo_e2e

package datapath_test

import (
	"go/build"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// A release has only the client that refuses the node of an E2E run; what
// reaches that one is not in the build.
//
// Task: TASK-0527 AC-05 (D26, T-A08)
// Task: TASK-0698 AC-04
func TestAttackReleaseDialsNoTestNode(t *testing.T) {
	t.Parallel()
	pkg, err := build.Default.ImportDir(".", 0)
	if err != nil || !slices.Contains(pkg.IgnoredGoFiles, "dial_e2e.go") || !slices.Contains(pkg.GoFiles, "dial_release.go") {
		t.Fatalf("dial_e2e.go is not excluded by its build tag: ignored %v (%v)", pkg.IgnoredGoFiles, err)
	}
	list := datapath.Call{Operation: "listEntries"}
	var requests atomic.Int64
	count := func(rw http.ResponseWriter, _ *http.Request) { requests.Add(1); _, _ = rw.Write([]byte("{}")) }
	w := newWorld(t)
	secure := w.serve(count)
	pin := w.spki
	plain := httptest.NewServer(http.HandlerFunc(count))
	t.Cleanup(plain.Close)

	// What a call dials in the panel is safehttp.PinnedPeer: it refuses the
	// loopback address, plain HTTP, the metadata service and a missing key.
	real := datapath.New(w.logs.Logger(), w.clock, w, w)
	requests.Store(0)
	for _, address := range []string{secure.URL, plain.URL, "https://169.254.169.254", "https://[::1]:443", "https://user@192.0.2.1", "https://192.0.2.1/path"} {
		if peer, err := real.Dial(t.Context(), address, pin); err == nil {
			t.Errorf("%s: %v", address, peer)
		}
		w.node.PublicURL = address
		ctx, subj := w.key(t.Context(), "key_1")
		if conn, err := real.Console(ctx, subj, w.node.ID, w.server, "https://panel.example"); problem.CodeOf(err) != apierrors.NodeOffline {
			t.Errorf("the console at %s: %v, %v", address, conn, err)
		}
		if _, err := real.Do(ctx, subj, w.server, list); problem.CodeOf(err) != apierrors.NodeOffline || requests.Load() != 0 {
			t.Errorf("%s: %v", address, err)
		}
	}
	for _, spki := range [][]byte{nil, pin[:31], append(slices.Clone(pin), 0)} {
		if peer, err := real.Dial(t.Context(), "https://192.0.2.1:8443", spki); err == nil {
			t.Errorf("a key of %d bytes: %v", len(spki), peer)
		}
	}
	if peer, err := real.Dial(t.Context(), "https://1.1.1.1:8443", pin); err != nil || peer == nil || peer.BaseURL() != "https://1.1.1.1:8443" {
		t.Errorf("a public address: %v (%v)", peer, err)
	}

	// A node that was started with --dev has no key either.
	w.node.PublicURL, w.spki = plain.URL, nil
	ctx, subj := w.key(t.Context(), "key_1")
	if _, err := real.Do(ctx, subj, w.server, list); problem.CodeOf(err) != apierrors.NodeOffline || requests.Load() != 0 {
		t.Errorf("a node without TLS: %v", err)
	}
}
