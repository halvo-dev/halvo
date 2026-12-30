package cli

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

func loopback(t *testing.T) net.Listener {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func noProxy(netip.Addr) bool { return false }

func refused(t *testing.T, c net.Conn) {
	t.Helper()
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("not refused: %d %v", resp.StatusCode, resp.Header)
	}
}

// SPEC-0014 D3 (AC-08 connection cap): the cap is 40 % of RLIMIT_NOFILE
// within its bounds; with automatic TLS the ACME/redirect listener takes
// 1/8 of it and both together stay within the cap (review M1).
// AC: SPEC-0014 AC-08
func TestConnCap(t *testing.T) {
	for limit, want := range map[uint64]int{0: minCap, 20: minCap, 1024: 409, 65536: 26214, 1 << 62: maxCap, ^uint64(0): maxCap} {
		if got := connCap(limit); got != want {
			t.Errorf("connCap(%d) = %d, want %d", limit, got, want)
		}
	}
	for total, want := range map[int][2]int{409: {358, 51}, 26214: {22938, 3276}, 64: {48, 16}} {
		if m, r := splitCap(total); m != want[0] || r != want[1] || m+r > total {
			t.Errorf("splitCap(%d) = %d, %d, want %v", total, m, r, want)
		}
	}
	if n, err := connlimit.RaiseNoFile(); err != nil || n == 0 {
		t.Fatalf("RaiseNoFile: %d %v", n, err)
	}
}

// Review M2 (GA-03): the panel's shares of the shared cap: one source
// network holds max(4, 10 %) of it. The behavior (waiting, 503, per-source
// bound, idle reaping) is tested in internal/shared/connlimit.
func TestLimitListenerPolicy(t *testing.T) {
	for limit, perSource := range map[int]int{16: 4, 50: 5, 409: 40} {
		l := newLimitListener(loopback(t), limit, nil, noProxy)
		if l.Cap() != limit || l.PerKey() != perSource {
			t.Errorf("limit %d: cap %d, per source %d, want %d", limit, l.Cap(), l.PerKey(), perSource)
		}
		_ = l.Close()
	}
}

func selfSigned(t *testing.T) *tls.Config {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, NotBefore: time.Unix(0, 0), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}

// Review gaps: under the real internal/shared/httpserver with TLS the cap
// sits below the TLS handshake listener: an admitted connection is served
// over TLS, the next one (cap full, wait over) gets the 503 inside TLS.
func TestLimitListenerUnderHTTPServer(t *testing.T) {
	cfg := selfSigned(t)
	l := newLimitListener(loopback(t), 1, cfg, noProxy)
	srv, err := httpserver.New(httpserver.Config{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}), TLSConfig: cfg, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, MaxConnsPerHost: 1} //nolint:gosec // the test's own self-signed certificate
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr}
	url := "https://" + l.Addr().String() + "/"
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("admitted: %d %q", res.StatusCode, body)
	}
	// The keep-alive holds the only slot; a second client waits capWait
	// and is refused inside TLS.
	var d net.Dialer
	raw, err := d.DialContext(t.Context(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	_ = raw.SetDeadline(time.Now().Add(capWait + 10*time.Second))
	refused(t, tls.Client(raw, &tls.Config{InsecureSkipVerify: true})) //nolint:gosec // the test's own self-signed certificate
}

// network is a listener for connections from any address.
type network struct {
	t     testing.TB
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newNetwork(t testing.TB) *network {
	return &network{t: t, conns: make(chan net.Conn), done: make(chan struct{})}
}

func (n *network) Accept() (net.Conn, error) {
	select {
	case c := <-n.conns:
		return c, nil
	case <-n.done:
		return nil, net.ErrClosed
	}
}

func (n *network) Close() error {
	n.once.Do(func() { close(n.done) })
	return nil
}

func (*network) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8443} }

type connFrom struct {
	net.Conn
	from net.Addr
}

func (c connFrom) RemoteAddr() net.Addr { return c.from }

// dial opens connections from ip. The listener has dealt with all but the last.
func (n *network) dial(ip string, count int) (last net.Conn) {
	for range count {
		client, server := net.Pipe()
		n.t.Cleanup(func() { _ = client.Close() })
		n.conns <- connFrom{server, &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}}
		last = client
	}
	return last
}

// Many addresses open connections until the panel takes no more. The requests of
// a node and of a user go on, even when nothing has come or gone in them for a
// while. One of nobody makes room.
//
// Task: TASK-0738 AC-02 (S-08, S-09)
func TestAttackFullPanelEndsNoIdentifiedRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 50
		inner := newNetwork(t)
		end := make(chan struct{})
		srv, l, err := panelServer(inner, limit, noProxy, httpserver.Config{Dev: true, Logger: slog.New(slog.DiscardHandler), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/node":
				connlimit.KeepForNode(r.Context())
			case "/user":
				connlimit.KeepForUser(r.Context(), "a")
			}
			<-end
			_, _ = io.WriteString(w, "done")
		})})
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan struct{})
		go func() { defer close(served); _ = srv.Serve(l) }()
		defer func() { _ = srv.Close(); <-served; synctest.Sleep(time.Minute) }()
		conns := map[string]net.Conn{}
		for _, path := range []string{"/node", "/user", "/"} {
			conns[path] = inner.dial("192.0.2.1", 1)
			if _, err := io.WriteString(conns[path], "GET "+path+" HTTP/1.1\r\nHost: panel\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Sleep(pressureIdle + time.Second)
		for i := range limit + 5 {
			inner.dial(fmt.Sprintf("198.51.100.%d", i+1), 1)
		}
		synctest.Wait()
		close(end)
		for path, c := range conns {
			res, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err == nil {
				_ = res.Body.Close()
			}
			if goesOn := err == nil; goesOn != (path != "/") {
				t.Errorf("%s goes on: %t", path, goesOn)
			}
		}
	})
}
