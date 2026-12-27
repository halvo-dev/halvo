//go:build halvo_acme

package platform

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/acmecert/acmetest"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// SPEC-0012 D52, D36: --tls-acme-domain end to end against Pebble. The
// data-path listener (httpserver behind connlimit, as in run) answers the
// TLS-ALPN-01 validation itself; Run obtains the certificate, which then
// verifies against Pebble's root, and the first certificate triggers a new
// Hello (onChange).
func TestACMEDataCertAgainstPebble(t *testing.T) {
	ln, port := acmetest.Listen(t)
	p := acmetest.Start(t, pebbleDomain, port, 1) // TLS-ALPN-01 only: port 1 is closed
	obtainFromPebble(t, ln, p, acmeDataConfig{})
}

// SPEC-0017 D12: the same on a data path that is not on port 443. The CA
// validates by HTTP-01 on the issuer's own listener, which is closed again
// when the certificate is served; Pebble cannot reach the data path (its
// TLS-ALPN-01 port is closed).
// Task: TASK-0583 AC-03
func TestACMEDataCertHTTP01AgainstPebble(t *testing.T) {
	ln, _ := acmetest.Listen(t)
	plain, port := acmetest.Listen(t)
	p := acmetest.Start(t, pebbleDomain, 1, port)
	c, err := config.Parse([]string{"run", "--listen", ln.Addr().String(), "--tls-acme-domain", pebbleDomain})
	if err != nil || c.TLSACMEChallenge != config.ChallengeHTTP01 {
		t.Fatalf("auto on %s: %q %v", ln.Addr(), c.TLSACMEChallenge, err)
	}
	obtainFromPebble(t, ln, p, acmeDataConfig{Challenge: c.TLSACMEChallenge, HTTPListen: c.TLSACMEHTTPListen,
		Listen: func(_ context.Context, _, address string) (net.Listener, error) {
			if address != ":80" {
				t.Errorf("HTTP-01 on %q", address)
			}
			return plain, nil // the port Pebble asks instead of 80
		}})
	if conn, err := plain.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("the HTTP-01 listener is open after the order: %v %v", conn, err)
	}
}

const pebbleDomain = "node.halvo.test"

// obtainFromPebble runs a data path on ln until it serves a certificate
// issued by p.
func obtainFromPebble(t *testing.T, ln net.Listener, p *acmetest.Pebble, cfg acmeDataConfig) {
	t.Helper()
	const domain = pebbleDomain
	cfg.Dir, cfg.Domain, cfg.DirectoryURL, cfg.HTTPClient, cfg.Logger = filepath.Join(t.TempDir(), "acme"), domain, p.Directory, p.Client, slog.New(slog.DiscardHandler)
	a, err := newACMEDataCert(cfg)
	if err != nil {
		t.Fatal(err)
	}
	changed := make(chan struct{}, 4)
	a.onChange = func() { changed <- struct{}{} }
	tlsConfig := a.TLSConfig()
	srv, err := httpserver.New(httpserver.Config{Handler: http.NotFoundHandler(), TLSConfig: tlsConfig, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(connlimit.HTTP(ln, 64, tlsConfig, nil)) }()
	t.Cleanup(func() { _ = srv.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	go a.Run(ctx)
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("no certificate within 3 minutes")
	}
	d := &tls.Dialer{Config: &tls.Config{ServerName: domain, RootCAs: p.Roots, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("the served certificate does not verify against Pebble's root: %v", err)
	}
	leaf := conn.(*tls.Conn).ConnectionState().PeerCertificates[0]
	_ = conn.Close()
	if leaf.VerifyHostname(domain) != nil || a.due() || len(a.SPKI()) != 32 {
		t.Fatalf("leaf %v due %v", leaf.DNSNames, a.due())
	}
}
