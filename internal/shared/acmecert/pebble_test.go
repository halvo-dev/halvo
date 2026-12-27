//go:build halvo_acme

package acmecert_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/acmecert"
	"github.com/halvo/halvo/internal/shared/acmecert/acmetest"
)

// SPEC-0012 D52, D36: a TLS-ALPN-01-only issuer (the daemon's
// configuration) gets a certificate of exactly its domain from Pebble and
// caches it with private modes.
func TestObtainTLSALPN01AgainstPebble(t *testing.T) {
	ln, port := acmetest.Listen(t)
	p := acmetest.Start(t, testDomain, port, 1) // no HTTP-01 listener: port 1 is closed
	dir := filepath.Join(t.TempDir(), "acme")
	i, err := acmecert.New(acmecert.Config{CacheDir: dir, DirectoryURL: p.Directory, HTTPClient: p.Client, Challenges: []string{acmecert.TLSALPN01}})
	if err != nil {
		t.Fatal(err)
	}
	srvCfg := &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		return i.ChallengeConfig(h, h.ServerName)
	}, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, acmecert.ErrNoChallenge }}
	tlsLn := tls.NewListener(ln, srvCfg)
	go func() {
		for {
			c, err := tlsLn.Accept()
			if err != nil {
				return
			}
			go func() { _ = c.(*tls.Conn).HandshakeContext(context.Background()); _ = c.Close() }()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cert, leaf, err := i.Obtain(ctx, testDomain)
	if err != nil {
		t.Fatalf("obtain: %v", err)
	}
	inter := x509.NewCertPool()
	for _, der := range cert.Certificate[1:] {
		ic, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		inter.AddCert(ic)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: testDomain, Roots: p.Roots, Intermediates: inter}); err != nil || cert.Leaf != leaf || len(leaf.DNSNames) != 1 {
		t.Fatalf("issued certificate: %v", err)
	}
	if i.ALPNCertificate(testDomain) != nil {
		t.Fatal("challenge certificate kept after the order")
	}
	c, k := i.CertPaths(testDomain)
	for _, f := range []string{c, k, filepath.Join(dir, "account.key")} {
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, fi, err)
		}
	}
	if _, _, err := i.LoadCached(testDomain); err != nil {
		t.Fatalf("cached certificate: %v", err)
	}
}

// SPEC-0017 D12: an HTTP-01-only issuer answers Pebble's validation on its
// own listener. Nothing listens there before or after the order.
// Task: TASK-0583 AC-03
func TestObtainHTTP01AgainstPebble(t *testing.T) {
	ln, port := acmetest.Listen(t)
	p := acmetest.Start(t, testDomain, 1, port) // no TLS-ALPN-01 listener: port 1 is closed
	i, err := acmecert.New(acmecert.Config{CacheDir: filepath.Join(t.TempDir(), "acme"), DirectoryURL: p.Directory, HTTPClient: p.Client,
		Challenges: []string{acmecert.HTTP01}, HTTPListen: ln.Addr().String(),
		Listen: func(context.Context, string, string) (net.Listener, error) { return ln, nil }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cert, leaf, err := i.Obtain(ctx, testDomain)
	if err != nil {
		t.Fatalf("obtain: %v", err)
	}
	inter := x509.NewCertPool()
	for _, der := range cert.Certificate[1:] {
		ic, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		inter.AddCert(ic)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: testDomain, Roots: p.Roots, Intermediates: inter}); err != nil {
		t.Fatalf("issued certificate: %v", err)
	}
	if c, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("the listener is open after the order: %v %v", c, err)
	}
}
