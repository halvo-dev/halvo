//go:build halvo_acme

package tlsacme_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/halvo/halvo/internal/panel/tlsacme"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// pebbleImage is Let's Encrypt's ACME test CA (MPL-2.0, test-only fixture,
// never distributed; docs/licenses.md), pinned by digest.
const pebbleImage = "ghcr.io/letsencrypt/pebble:2.8.0@sha256:d9080f68f6cb6af8d82134ab26de0aaaf312ac9cba42aecc6d3aede6cb63007b"

// testDomain resolves to the Docker host inside the Pebble container, where
// the panel's challenge listeners run.
const testDomain = "panel.halvo.test"

type pebble struct {
	directory string
	roots     *x509.CertPool
	client    *http.Client
}

// startPebble runs Pebble validating against tlsPort and httpPort on the
// Docker host: the real challenge listeners, never PEBBLE_VA_ALWAYS_VALID
// (SPEC-0012 D36). A missing Docker fails the test; nothing skips.
func startPebble(t *testing.T, tlsPort, httpPort int) *pebble {
	t.Helper()
	ctx := context.Background()
	cfg, _ := json.Marshal(map[string]any{"pebble": map[string]any{
		"listenAddress": "0.0.0.0:14000", "managementListenAddress": "0.0.0.0:15000",
		"certificate": "test/certs/localhost/cert.pem", "privateKey": "test/certs/localhost/key.pem",
		"httpPort": httpPort, "tlsPort": tlsPort, "ocspResponderURL": "", "externalAccountBindingRequired": false,
		"retryAfter": map[string]int{"authz": 1, "order": 1},
	}})
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        pebbleImage,
			ExposedPorts: []string{"14000/tcp", "15000/tcp"},
			Env:          map[string]string{"PEBBLE_VA_NOSLEEP": "1", "PEBBLE_WFE_NONCEREJECT": "0"},
			Files:        []testcontainers.ContainerFile{{Reader: strings.NewReader(string(cfg)), ContainerFilePath: "/test/config/halvo.json", FileMode: 0o644}},
			Cmd:          []string{"-config", "/test/config/halvo.json"},
			HostConfigModifier: func(h *container.HostConfig) {
				h.ExtraHosts = append(h.ExtraHosts, testDomain+":host-gateway")
			},
			WaitingFor: wait.ForLog("Listening on: 0.0.0.0:14000").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("pebble: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if host == "localhost" || host == "" {
		host = "127.0.0.1"
	}
	dirPort, err := c.MappedPort(ctx, "14000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	mgmtPort, err := c.MappedPort(ctx, "15000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	rd, err := c.CopyFileFromContainer(ctx, "/test/certs/pebble.minica.pem")
	if err != nil {
		t.Fatal(err)
	}
	minica, _ := io.ReadAll(rd)
	_ = rd.Close()
	wfeRoots := x509.NewCertPool()
	if !wfeRoots.AppendCertsFromPEM(minica) {
		t.Fatal("pebble minica")
	}
	// The WFE certificate names localhost; dial the mapped address.
	addr := net.JoinHostPort(host, dirPort.Port())
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: wfeRoots, ServerName: "localhost", MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}
	p := &pebble{directory: "https://localhost:14000/dir", client: client}
	// The issuing root of this Pebble instance.
	mgmt := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: wfeRoots, ServerName: "localhost", MinVersion: tls.VersionTLS12}}}
	res, err := mgmt.Get("https://" + net.JoinHostPort(host, mgmtPort.Port()) + "/roots/0")
	if err != nil {
		t.Fatal(err)
	}
	pemRoot, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	p.roots = x509.NewCertPool()
	if !p.roots.AppendCertsFromPEM(pemRoot) {
		t.Fatalf("pebble root: %s", pemRoot)
	}
	return p
}

// listen binds every interface, so the container reaches it through
// host-gateway.
func listen(t *testing.T) (net.Listener, int) {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	n, _ := strconv.Atoi(port)
	return l, n
}

// serve runs the panel's TLS listener through internal/shared/httpserver
// (which replaces NextProtos, so acme-tls/1 must come from
// GetConfigForClient) and the HTTP-01 listener.
func serve(t *testing.T, m *tlsacme.Manager, tlsLn, httpLn net.Listener) {
	t.Helper()
	if tlsLn != nil {
		srv, err := httpserver.New(httpserver.Config{Handler: http.NotFoundHandler(), TLSConfig: m.TLSConfig(), Logger: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = srv.Serve(tlsLn) }()
		t.Cleanup(func() { _ = srv.Close() })
	}
	if httpLn != nil {
		plain := &http.Server{Handler: m.HTTPHandler(nil), ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = plain.Serve(httpLn) }()
		t.Cleanup(func() { _ = plain.Close() })
	}
}

func newManager(t *testing.T, p *pebble) *tlsacme.Manager {
	t.Helper()
	dir := t.TempDir()
	m, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: filepath.Join(dir, "tls"),
		DirectoryURL: p.directory, HTTPClient: p.client, Email: "ops@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func verifyIssued(t *testing.T, m *tlsacme.Manager, p *pebble, addr string) {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, &tls.Config{ServerName: testDomain, RootCAs: p.roots, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("the served certificate does not verify against Pebble's root: %v", err)
	}
	leaf := conn.ConnectionState().PeerCertificates[0]
	_ = conn.Close()
	if leaf.VerifyHostname(testDomain) != nil || m.NotAfter().IsZero() || m.RenewDue() {
		t.Fatalf("leaf %v, not after %v, renew due %v", leaf.DNSNames, m.NotAfter(), m.RenewDue())
	}
	// Any other name still gets the self-signed certificate.
	other, err := tls.Dial("tcp", addr, &tls.Config{ServerName: "other.halvo.test", InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec // inspects the fallback certificate
	if err != nil {
		t.Fatal(err)
	}
	if fp := tlsacme.Fingerprint(other.ConnectionState().PeerCertificates[0].Raw); fp != m.Fingerprint() {
		t.Fatalf("other name served %s, want the self-signed %s", fp, m.Fingerprint())
	}
	_ = other.Close()
}

// SPEC-0012 AC-06, D21, D36: a certificate from the Pebble test CA through
// TLS-ALPN-01 on the panel's TLS listener.
// AC: SPEC-0012 AC-06
func TestACMETLSALPN01AgainstPebble(t *testing.T) {
	tlsLn, tlsPort := listen(t)
	p := startPebble(t, tlsPort, 1) // no HTTP-01 listener: port 1 is closed
	m := newManager(t, p)
	serve(t, m, tlsLn, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := m.Obtain(ctx, testDomain); err != nil {
		t.Fatalf("obtain: %v", err)
	}
	if m.Domain() != testDomain {
		t.Fatalf("domain %q", m.Domain())
	}
	_, port, _ := net.SplitHostPort(tlsLn.Addr().String())
	verifyIssued(t, m, p, "127.0.0.1:"+port)
}

// SPEC-0012 AC-06, D21, D36: with TLS-ALPN-01 unreachable, HTTP-01 on the
// plain listener; the certificate is cached and loaded again after a
// restart (SetDomain never orders).
// AC: SPEC-0012 AC-06
func TestACMEHTTP01AgainstPebble(t *testing.T) {
	tlsLn, _ := listen(t)
	httpLn, httpPort := listen(t)
	_, closedPort := listen(t) // bound but never served: TLS-ALPN-01 fails
	p := startPebble(t, closedPort, httpPort)
	m := newManager(t, p)
	serve(t, m, tlsLn, httpLn)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := m.Obtain(ctx, testDomain); err != nil {
		t.Fatalf("obtain: %v", err)
	}
	_, port, _ := net.SplitHostPort(tlsLn.Addr().String())
	verifyIssued(t, m, p, "127.0.0.1:"+port)
}

// SPEC-0012 D20(3), D21: a failed order (an unresolvable name) keeps the
// previous domain; nothing changes.
func TestACMEFailureKeepsThePreviousDomain(t *testing.T) {
	tlsLn, tlsPort := listen(t)
	p := startPebble(t, tlsPort, 1)
	m := newManager(t, p)
	serve(t, m, tlsLn, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	err := m.Obtain(ctx, "unresolvable.halvo.test")
	if err == nil {
		t.Fatal("an order for an unresolvable name succeeded")
	}
	if m.Domain() != "" {
		t.Fatalf("domain after the failure: %q", m.Domain())
	}
}
