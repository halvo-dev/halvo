package client_test

import (
	"crypto/sha256"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The files of a server from the request of a client to the node and back,
// with the panel as it runs: the token of each call, the pinned connection and
// the answers in both directions. safehttp.PinnedPeer refuses the loopback
// address, so the node listens on another address of this machine; elsewhere
// than on Linux a firewall could ask about that.
//
// Task: TASK-0531 AC-02
func TestFilesEndToEnd(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		node := w.fileNode("Alpha")
		node.put(denied, "password")
		s := httptest.NewUnstartedServer(node)
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(ownAddress(t), "0"))
		w.must(err)
		_ = s.Listener.Close()
		s.Listener = listener
		s.StartTLS()
		t.Cleanup(s.Close)
		pin := sha256.Sum256(s.Certificate().RawSubjectPublicKeyInfo)
		w.exec(`UPDATE infra.nodes SET public_url = $2, data_tls_spki_sha256 = $3 WHERE id = $1`, w.nodes[0].NodeID, s.URL, pin[:])

		files := w.path("Alpha") + "/files"
		ok := func(method, path string, body any) paneltest.Response {
			t.Helper()
			res := w.send(t, w.owner, method, files+path, body)
			if res.Status >= 300 {
				t.Errorf("%s %s: %d %s", method, path, res.Status, res.Body)
			}
			return res
		}
		text := strings.Repeat("0123456789abcdef", 4<<20/16) // the largest file
		ok(http.MethodPost, "/write?file=/big file.txt", text)
		if res := ok(http.MethodGet, "/contents?file=/big file.txt", nil); string(res.Body) != text {
			t.Errorf("read %d bytes of %d", len(res.Body), len(text))
		}
		ok(http.MethodPost, "/write?file=/empty.txt", nil)
		ok(http.MethodPost, "/create-folder", map[string]string{"root": "/", "name": "maps"})
		ok(http.MethodPut, "/rename", map[string]any{"root": "/", "files": []any{map[string]string{"from": "empty.txt", "to": "maps/empty.txt"}}})
		ok(http.MethodPost, "/compress", map[string]any{"root": "/maps", "files": []string{"empty.txt"}})
		ok(http.MethodPost, "/delete", map[string]any{"root": "/", "files": []string{"big file.txt"}})
		names := []string{}
		for _, f := range w.get(t, w.owner, files+"/list?directory=/maps").list() {
			names = append(names, f.text("name"))
		}
		if len(names) != 2 || !slices.Contains(names, "empty.txt") {
			t.Errorf("maps has %v", names)
		}
		refused(t, "denied", w.send(t, w.owner, http.MethodPost, files+"/copy", map[string]string{"location": denied}), http.StatusForbidden, "AccessDeniedHttpException", forbidden)

		// With another key it is another node, and there is no request.
		node.take()
		pin[0]++
		w.exec(`UPDATE infra.nodes SET data_tls_spki_sha256 = $2 WHERE id = $1`, w.nodes[0].NodeID, pin[:])
		if res := w.send(t, w.owner, http.MethodGet, files+"/list?directory=/", nil); res.Status < 500 || len(node.take()) > 0 {
			t.Errorf("the key of another node: %d %s", res.Status, res.Body)
		}
	})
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
