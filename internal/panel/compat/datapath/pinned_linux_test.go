package datapath_test

import (
	"crypto/sha256"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/coder/websocket"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// With safehttp.PinnedPeer itself, as in the panel. It refuses the loopback
// address, so the node listens on another address of this machine; elsewhere
// than on Linux a firewall could ask about that.
//
// Task: TASK-0527 AC-05 (D26, T-A08)
// Task: TASK-0698 AC-01, AC-02
func TestAttackPinnedNode(t *testing.T) {
	t.Parallel()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(ownAddress(t), "0"))
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t)
	requests := 0
	size := 0
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Upgrade") != "" {
			if conn, err := websocket.Accept(rw, r, &websocket.AcceptOptions{InsecureSkipVerify: true}); err == nil {
				_ = conn.CloseNow()
			}
			return
		}
		if r.URL.Query().Get("path") == "moved" {
			http.Redirect(rw, r, "/", http.StatusFound)
			return
		}
		if r.URL.Query().Get("path") != "no-length" {
			rw.Header().Set("Content-Length", strconv.Itoa(size))
		}
		_, _ = rw.Write([]byte(strings.Repeat("a", size)))
	}))
	_ = s.Listener.Close()
	s.Listener = listener
	s.StartTLS()
	t.Cleanup(s.Close)
	pin := sha256.Sum256(s.Certificate().RawSubjectPublicKeyInfo)
	w.node.PublicURL, w.spki = s.URL, pin[:]
	w.client = datapath.New(w.logs.Logger(), w.clock, w, w)
	do := func(path string) (string, error) {
		answer, err := w.do(datapath.Call{Operation: "readContent", Query: map[string][]string{"path": {path}}})
		if err != nil {
			return "", err
		}
		return read(t, answer), nil
	}

	size = safehttp.MaxResponseBytes
	if got, err := do("a"); err != nil || len(got) != size || requests != 1 {
		t.Fatalf("%d bytes after %d requests: %v", len(got), requests, err)
	}
	if _, err := do("moved"); problem.CodeOf(err) != apierrors.NodeOffline || requests != 2 {
		t.Errorf("a redirect: %v after %d requests", err, requests)
	}
	size++
	if _, err := do("a"); problem.CodeOf(err) != apierrors.FileTooLarge {
		t.Errorf("a byte too much: %v", err)
	}
	answer, err := w.do(datapath.Call{Operation: "readContent", Query: map[string][]string{"path": {"no-length"}}})
	if err != nil || answer.Length != -1 {
		t.Fatalf("an answer without a length: %+v, %v", answer, err)
	}
	if _, err := io.Copy(io.Discard, answer); problem.CodeOf(err) != apierrors.FileTooLarge {
		t.Errorf("a byte too much without a length: %v", err)
	}
	_ = answer.Close()
	size = datapath.MaxAnswer
	answer, err = w.do(datapath.Call{Operation: "readContent", Limit: datapath.MaxAnswer})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, answer); len(got) != size {
		t.Errorf("%d of %d bytes", len(got), size)
	}
	console := func() error {
		ctx, subj := w.key(t.Context(), "key_1")
		conn, err := w.client.Console(ctx, subj, w.node.ID, w.server, "https://panel.example")
		if err == nil {
			_ = conn.CloseNow()
		}
		return err
	}
	if err := console(); err != nil {
		t.Errorf("the console: %v", err)
	}
	requests = 0
	pin[0]++
	if err := console(); problem.CodeOf(err) != apierrors.NodeOffline || requests != 0 {
		t.Errorf("the console with the key of another node: %v after %d requests", err, requests)
	}
	if _, err := do("a"); problem.CodeOf(err) != apierrors.NodeOffline || requests != 0 {
		t.Errorf("the key of another node: %v after %d requests", err, requests)
	}
}

func ownAddress(t *testing.T) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err == nil && prefix.Addr().Is4() && prefix.Addr().IsGlobalUnicast() {
			return prefix.Addr().String()
		}
	}
	t.Fatal("the test needs an address besides the loopback one")
	return ""
}
