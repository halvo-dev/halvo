//go:build halvo_e2e

package datapath_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coder/websocket"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// A test build reaches the node of an E2E run, which was started with --dev:
// it listens on the loopback address without TLS and reports no key.
//
// Task: TASK-0698 AC-01, AC-02
func TestNodeOfAnE2ERun(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	plain := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "" {
			_, _ = io.WriteString(rw, "content")
			return
		}
		if conn, err := websocket.Accept(rw, r, &websocket.AcceptOptions{InsecureSkipVerify: true}); err == nil {
			_ = conn.CloseNow()
		}
	}))
	t.Cleanup(plain.Close)
	w.node.PublicURL, w.spki = plain.URL, nil
	w.client = datapath.New(w.logs.Logger(), w.clock, w, w)
	answer, err := w.do(datapath.Call{Operation: "readContent"})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, answer); got != "content" {
		t.Errorf("%q", got)
	}
	ctx, subj := w.key(t.Context(), "key_1")
	conn, err := w.client.Console(ctx, subj, w.node.ID, w.server, "https://panel.example")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.CloseNow()

	// Any other node still needs its key.
	w.node.PublicURL = "https://192.0.2.1"
	if _, err := w.do(datapath.Call{Operation: "readContent"}); problem.CodeOf(err) != apierrors.NodeOffline {
		t.Errorf("a node without a key: %v", err)
	}
}
