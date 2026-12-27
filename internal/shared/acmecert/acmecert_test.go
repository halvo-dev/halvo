package acmecert_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/halvo/halvo/internal/shared/acmecert"
)

const testDomain = "node.halvo.test"

func TestNewCreatesPrivateCacheAndRefusesUnknownChallenges(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "acme")
	if _, err := acmecert.New(acmecert.Config{CacheDir: dir}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("cache directory: %v %v", fi, err)
	}
	if _, err := acmecert.New(acmecert.Config{CacheDir: dir, Challenges: []string{"dns-01"}}); err == nil {
		t.Fatal("dns-01 accepted")
	}
	if _, err := acmecert.New(acmecert.Config{}); err == nil {
		t.Fatal("empty cache directory accepted")
	}
}

func TestWriteFileIs0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	if err := acmecert.WriteFile(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := acmecert.WriteFile(path, []byte("two")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	data, _ := os.ReadFile(path) //nolint:gosec // a file in the test's temporary directory
	if err != nil || fi.Mode().Perm() != 0o600 || string(data) != "two" {
		t.Fatalf("%v %v %q", fi, err, data)
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary file left: %v", err)
	}
}

// writeCached stores a certificate for names valid until notAfter as the
// cache entry of domain.
func writeCached(t *testing.T, i *acmecert.Issuer, domain string, names []string, notAfter time.Time) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, DNSNames: names,
		NotBefore: notAfter.Add(-90 * 24 * time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(key)
	c, k := i.CertPaths(domain)
	if err := acmecert.WriteFile(k, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})); err != nil {
		t.Fatal(err)
	}
	if err := acmecert.WriteFile(c, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		t.Fatal(err)
	}
}

func TestLoadCachedOnlyAValidCertificateOfTheDomain(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	i, err := acmecert.New(acmecert.Config{CacheDir: t.TempDir(), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := i.LoadCached("node1.example.com"); err == nil {
		t.Fatal("missing cache entry loaded")
	}
	writeCached(t, i, "node1.example.com", []string{"node1.example.com"}, now.Add(60*24*time.Hour))
	cert, leaf, err := i.LoadCached("node1.example.com")
	if err != nil || cert.Leaf != leaf || leaf.DNSNames[0] != "node1.example.com" {
		t.Fatalf("%v %v", leaf, err)
	}
	writeCached(t, i, "node2.example.com", []string{"other.example.com"}, now.Add(60*24*time.Hour))
	if _, _, err := i.LoadCached("node2.example.com"); err == nil {
		t.Fatal("certificate of another name loaded")
	}
	writeCached(t, i, "node3.example.com", []string{"node3.example.com"}, now.Add(-time.Hour))
	if _, _, err := i.LoadCached("node3.example.com"); err == nil {
		t.Fatal("expired certificate loaded")
	}
}

// D38(12): no challenge certificate exists unless an order runs, and an
// ordinary handshake is left to the listener's own configuration.
func TestChallengeConfigWithoutPendingOrder(t *testing.T) {
	i, err := acmecert.New(acmecert.Config{CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err := i.ChallengeConfig(&tls.ClientHelloInfo{ServerName: "node1.example.com", SupportedProtos: []string{"h2"}}, "node1.example.com"); cfg != nil || err != nil {
		t.Fatalf("ordinary handshake: %v %v", cfg, err)
	}
	if _, err := i.ChallengeConfig(&tls.ClientHelloInfo{ServerName: "node1.example.com", SupportedProtos: []string{acme.ALPNProto}}, "node1.example.com"); !errors.Is(err, acmecert.ErrNoChallenge) {
		t.Fatalf("challenge without an order: %v", err)
	}
	if i.ALPNCertificate("node1.example.com") != nil {
		t.Fatal("challenge certificate without an order")
	}
	if _, ok := i.HTTP01Response("/.well-known/acme-challenge/x"); ok {
		t.Fatal("HTTP-01 response without an order")
	}
}
