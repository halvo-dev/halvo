package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runOK(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if code := run(context.Background(), args, &out, &errb); code != exitOK {
		t.Fatalf("nodenet %v: exit %d: %s", args, code, errb.String())
	}
	return strings.TrimSpace(out.String())
}

func TestCertWritesPairAndPrintsSPKI(t *testing.T) {
	dir := t.TempDir()
	pin := runOK(t, "cert", "-dir", dir, "-name", "data", "-ip", "192.168.200.2", "-ip", "127.0.0.1")
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "data.crt"), filepath.Join(dir, "data.key"))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	if pin != hex.EncodeToString(sum[:]) {
		t.Fatalf("pin %s, want the SPKI SHA-256", pin)
	}
	if len(leaf.IPAddresses) != 2 || leaf.IPAddresses[0].String() != "192.168.200.2" {
		t.Fatalf("IP SANs %v", leaf.IPAddresses)
	}
	info, err := os.Stat(filepath.Join(dir, "data.key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v %v", info, err)
	}
	// A second run rotates the key: another pin, same files.
	if again := runOK(t, "cert", "-dir", dir, "-name", "data", "-ip", "192.168.200.2"); again == pin {
		t.Fatal("a new certificate kept the pin")
	}
	if block, _ := pem.Decode(mustRead(t, filepath.Join(dir, "data.key"))); block == nil || block.Type != "PRIVATE KEY" {
		t.Fatal("key is not PKCS #8 PEM")
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"bogus"},
		{"cert", "-dir", t.TempDir(), "-name", "Bad Name", "-ip", "127.0.0.1"},
		{"cert", "-dir", t.TempDir(), "-name", "ok"},
		{"relay", "-listen", "127.0.0.1:0", "-connect", "host:1", "-control", "x"},
		{"tls", "-listen", "127.0.0.1:0", "-connect", "127.0.0.1:1"},
		{"ctl", "-control", "x"},
	} {
		if code := run(context.Background(), args, io.Discard, io.Discard); code != exitUsage {
			t.Errorf("%v: exit %d, want usage", args, code)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // a file of the test's own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// echoServer answers every connection with the bytes it reads.
func echoServer(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	return l.Addr().String()
}

type harness struct {
	t       *testing.T
	addr    string
	control string
}

func startRelay(t *testing.T, upstream string) harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	dir, err := os.MkdirTemp("", "nodenet")
	if err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(dir, "c.sock")
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := newRelay(upstream)
	done := make(chan struct{})
	go func() { _ = serve(ctx, l, control, r.accept, r.command, r.closeAll); close(done) }()
	t.Cleanup(func() { cancel(); <-done; _ = os.RemoveAll(dir) })
	h := harness{t: t, addr: l.Addr().String(), control: control}
	waitFor(t, "control socket", func() bool { _, err := os.Stat(control); return err == nil })
	return h
}

func (h harness) ctl(line string) string {
	h.t.Helper()
	answer, err := sendControl(context.Background(), h.control, line)
	if err != nil {
		h.t.Fatal(err)
	}
	return answer
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond) //nolint:forbidigo // polls real sockets and network namespaces; synctest cannot cover them
	}
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func roundTrip(t *testing.T, c net.Conn, msg string) string {
	t.Helper()
	if _, err := io.WriteString(c, msg); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	return string(buf)
}

// noData asserts that nothing arrives on c within a short window.
func noData(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	var b [1]byte
	if n, err := c.Read(b[:]); n != 0 || err == nil {
		t.Fatalf("data passed a held direction (%d bytes, %v)", n, err)
	}
}

func TestRelayHoldReleaseCutAndUpstream(t *testing.T) {
	echo := echoServer(t)
	h := startRelay(t, echo)
	c := dial(t, h.addr)
	if got := roundTrip(t, c, "hello"); got != "hello" {
		t.Fatalf("pass: %q", got)
	}

	if a := h.ctl("hold down"); a != "ok" {
		t.Fatal(a)
	}
	if _, err := io.WriteString(c, "held"); err != nil {
		t.Fatal(err)
	}
	noData(t, c)
	waitFor(t, "a held connection", func() bool { return strings.Contains(h.ctl("stats"), "held=1") })
	h.ctl("release down")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "held" {
		t.Fatalf("released bytes %q %v", buf, err)
	}

	// hold-after: a new connection holds its up direction after N bytes.
	h.ctl("hold-after 4")
	c2 := dial(t, h.addr)
	if got := roundTrip(t, c2, "1234"); got != "1234" {
		t.Fatalf("below the threshold: %q", got)
	}
	if _, err := io.WriteString(c2, "more"); err != nil {
		t.Fatal(err)
	}
	noData(t, c2)
	h.ctl("release up")
	_ = c2.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c2, buf); err != nil || string(buf) != "more" {
		t.Fatalf("after release up %q %v", buf, err)
	}
	// pass clears hold-after for new connections too.
	h.ctl("hold-after 4")
	h.ctl("pass")
	c4 := dial(t, h.addr)
	if got := roundTrip(t, c4, "12345678"); got != "12345678" {
		t.Fatalf("after pass a new connection was held: %q", got)
	}

	// cut closes every connection and every new one until pass.
	if a := h.ctl("cut"); a != "ok" {
		t.Fatal(a)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(buf); err == nil {
		t.Fatal("a cut connection stayed open")
	}
	c3 := dial(t, h.addr)
	_ = c3.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c3.Read(buf); err == nil {
		t.Fatal("a connection was accepted while cut")
	}
	h.ctl("pass")

	// upstream: new connections dial the other address.
	other := echoServer(t)
	if a := h.ctl("upstream " + other); a != "ok" {
		t.Fatal(a)
	}
	if got := roundTrip(t, dial(t, h.addr), "again"); got != "again" {
		t.Fatalf("after upstream: %q", got)
	}
	for _, bad := range []string{"", "hold sideways", "hold-after -1", "upstream host:1", "nope"} {
		if a := h.ctl(bad); !strings.HasPrefix(a, "error") {
			t.Errorf("%q: %q", bad, a)
		}
	}
}

func TestDecoyCountsConnectionsAndRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	dir, err := os.MkdirTemp("", "nodenet")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	control := filepath.Join(dir, "d.sock")
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	done := make(chan int)
	go func() {
		done <- run(ctx, []string{"decoy", "-listen", addr, "-control", control}, io.Discard, io.Discard)
	}()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "decoy control", func() bool { _, err := os.Stat(control); return err == nil })
	// A client with a pin of another key aborts the handshake: a
	// connection, no request.
	tr := &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // the pin check below replaces chain verification
		VerifyConnection:   func(tls.ConnectionState) error { return io.ErrUnexpectedEOF },
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+"/api/transfers/x/stream", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := tr.RoundTrip(req); err == nil {
		_ = res.Body.Close()
		t.Fatal("the pinned client reached the decoy")
	}
	waitFor(t, "one decoy connection", func() bool {
		a, err := sendControl(ctx, control, "stats")
		return err == nil && a == "ok connections=1 requests=0"
	})
}

// An HTTP server behind "nodenet tls" answers https with the certificate of
// the files, and the end of the command closes its port.
func TestTLSInFrontOfAPlainServer(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "from the plain server")
	}))
	defer plain.Close()
	dir := t.TempDir()
	runOK(t, "cert", "-dir", dir, "-name", "origin", "-ip", "127.0.0.1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"tls", "-listen", addr, "-connect", plain.Listener.Addr().String(),
			"-cert", filepath.Join(dir, "origin.crt"), "-key", filepath.Join(dir, "origin.key")}, io.Discard, io.Discard)
	}()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(mustRead(t, filepath.Join(dir, "origin.crt"))) {
		t.Fatal("no certificate in origin.crt")
	}
	get := func(pool *x509.CertPool) (string, error) {
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}}}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+addr+"/file", nil)
		if err != nil {
			return "", err
		}
		res, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		return string(body), err
	}
	waitFor(t, "the TLS listener", func() bool { _, err := get(roots); return err == nil })
	if body, err := get(roots); err != nil || body != "from the plain server" {
		t.Fatalf("%q, %v", body, err)
	}
	var unknown x509.UnknownAuthorityError
	if _, err := get(x509.NewCertPool()); !errors.As(err, &unknown) {
		t.Fatalf("a client that does not know the certificate: %v", err)
	}
	cancel()
	if code := <-done; code != exitOK {
		t.Fatalf("exit %d", code)
	}
}
