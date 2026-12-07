//go:build halvo_acme

package platform

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/shared/acmecert/acmetest"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// SPEC-0012 D52, D36: --tls-acme-domain end to end against Pebble. The
// data-path listener (httpserver behind connlimit, as in run) answers the
// TLS-ALPN-01 validation itself; Run obtains the certificate, which then
// verifies against Pebble's root, and the first certificate triggers a new
// Hello (onChange).
func TestACMEDataCertAgainstPebble(t *testing.T) {
	const domain = "node.halvo.test"
	ln, port := acmetest.Listen(t)
	p := acmetest.Start(t, domain, port, 1) // TLS-ALPN-01 only: port 1 is closed
	a, err := newACMEDataCert(acmeDataConfig{Dir: filepath.Join(t.TempDir(), "acme"), Domain: domain, DirectoryURL: p.Directory, HTTPClient: p.Client, Logger: slog.New(slog.DiscardHandler)})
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
	go func() { _ = srv.Serve(connlimit.HTTP(ln, 64, tlsConfig)) }()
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
