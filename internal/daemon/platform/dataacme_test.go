package platform

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/halvo/halvo/internal/shared/acmecert"
)

func cacheACMECert(t *testing.T, dir, domain string, notAfter time.Time) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: domain}, DNSNames: []string{domain},
		NotBefore: notAfter.Add(-90 * 24 * time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, domain+".key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, domain+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0012 D52: without a certificate yet, a handshake fails (no cleartext,
// no self-signed fallback) and Hello reports no SPKI; the cache directory is
// 0700.
func TestACMEDataCertWithoutCertificateFailsHandshakes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "acme")
	a, err := newACMEDataCert(acmeDataConfig{Dir: dir, Domain: "node1.example.com", Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("cache directory: %v %v", fi, err)
	}
	if _, err := a.GetCertificate(&tls.ClientHelloInfo{ServerName: "node1.example.com"}); !errors.Is(err, errNoDataCert) {
		t.Fatalf("handshake without a certificate: %v", err)
	}
	if a.SPKI() != nil || !a.due() {
		t.Fatalf("spki %x, due %v", a.SPKI(), a.due())
	}
	cfg := a.TLSConfig()
	if cfg.MinVersion != tls.VersionTLS12 || len(cfg.Certificates) != 0 {
		t.Fatalf("%+v", cfg)
	}
	// D38(12): acme-tls/1 only for the configured domain, and only while
	// an order runs.
	for _, name := range []string{"node1.example.com", "other.example.com"} {
		if _, err := cfg.GetConfigForClient(&tls.ClientHelloInfo{ServerName: name, SupportedProtos: []string{acme.ALPNProto}}); !errors.Is(err, acmecert.ErrNoChallenge) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if c, err := cfg.GetConfigForClient(&tls.ClientHelloInfo{ServerName: "node1.example.com", SupportedProtos: []string{"h2"}}); c != nil || err != nil {
		t.Fatalf("ordinary handshake: %v %v", c, err)
	}
}

// A cached, valid certificate is served at start and reported in Hello;
// renewal is due 30 days before expiry.
func TestACMEDataCertLoadsTheCacheAndRenewsBeforeExpiry(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cacheACMECert(t, dir, "node1.example.com", now.Add(60*24*time.Hour))
	a, err := newACMEDataCert(acmeDataConfig{Dir: dir, Domain: "node1.example.com", Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := a.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || cert == nil || len(a.SPKI()) != 32 || a.due() {
		t.Fatalf("%v spki %x due %v", err, a.SPKI(), a.due())
	}
	now = now.Add(31 * 24 * time.Hour)
	if !a.due() {
		t.Fatal("not due 29 days before expiry")
	}
	// An expired cache entry is not served.
	cacheACMECert(t, dir, "node2.example.com", now.Add(-time.Hour))
	b, err := newACMEDataCert(acmeDataConfig{Dir: dir, Domain: "node2.example.com", Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.GetCertificate(&tls.ClientHelloInfo{}); !errors.Is(err, errNoDataCert) {
		t.Fatalf("expired cache served: %v", err)
	}
}

// fakeIssuer answers Obtain with the queued results (nil error: a fresh
// certificate valid for 90 days from now()) and records the call times.
type fakeIssuer struct {
	t     *testing.T
	now   func() time.Time
	errs  []error
	calls []time.Time
}

func (f *fakeIssuer) Obtain(_ context.Context, domain string) (*tls.Certificate, *x509.Certificate, error) {
	f.calls = append(f.calls, f.now())
	var err error
	if len(f.errs) > 0 {
		err, f.errs = f.errs[0], f.errs[1:]
	}
	if err != nil {
		return nil, nil, err
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(int64(len(f.calls))), DNSNames: []string{domain}, NotBefore: f.now(), NotAfter: f.now().Add(90 * 24 * time.Hour)}
	der, e := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if e != nil {
		f.t.Fatal(e)
	}
	leaf, _ := x509.ParseCertificate(der)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, leaf, nil
}

// ChallengeConfig would answer any name; the data path must still only
// ask for its domain.
func (f *fakeIssuer) ChallengeConfig(*tls.ClientHelloInfo, string) (*tls.Config, error) {
	return &tls.Config{MinVersion: tls.VersionTLS12}, nil
}

// fakeClock is the test clock of the schedule tests.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newScheduled(t *testing.T, dir string, clock *fakeClock, f *fakeIssuer) *acmeDataCert {
	t.Helper()
	a, err := newACMEDataCert(acmeDataConfig{Dir: dir, Domain: "node1.example.com", Now: clock.now, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	f.now = clock.now
	a.issuer = f
	return a
}

var errValidation = errors.New("acme: authorization error: connection refused")

// Review M1: the schedule is stored before each order, so a restart (or a
// restart loop) never orders sooner; failures double the pause up to
// acmeRetryMax and never exceed 3 orders in any hour (Let's Encrypt: 5
// failed authorizations per hour); success removes the schedule.
func TestACMEScheduleSurvivesRestartsAndStaysUnderTheRateLimit(t *testing.T) {
	dir := t.TempDir()
	clock := &fakeClock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	start := clock.t
	failing := &fakeIssuer{t: t, errs: slices.Repeat([]error{errValidation}, 1000)}
	a := newScheduled(t, dir, clock, failing)
	if d := a.step(context.Background()); d != acmeRetryFirst || len(failing.calls) != 1 {
		t.Fatalf("first failure: wait %v, calls %d", d, len(failing.calls))
	}
	fi, err := os.Stat(filepath.Join(dir, "node1.example.com.retry"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("schedule file: %v %v", fi, err)
	}
	// Restarts every 5 s for 19 minutes (systemd's RestartSec): no order.
	for clock.t = start.Add(5 * time.Second); clock.t.Before(start.Add(acmeRetryFirst)); clock.t = clock.t.Add(5 * time.Second) {
		b := newScheduled(t, dir, clock, failing)
		if d := b.step(context.Background()); d != start.Add(acmeRetryFirst).Sub(clock.t) {
			t.Fatalf("restart at %v: wait %v", clock.t.Sub(start), d)
		}
	}
	if len(failing.calls) != 1 {
		t.Fatalf("restarts ordered again: %d orders", len(failing.calls))
	}
	// Two days of failures, restarting after every order.
	for clock.t.Before(start.Add(48 * time.Hour)) {
		b := newScheduled(t, dir, clock, failing)
		clock.t = clock.t.Add(b.step(context.Background()))
	}
	for i, at := range failing.calls {
		n := 0
		for _, other := range failing.calls[i:] {
			if other.Sub(at) < time.Hour {
				n++
			}
		}
		if n > 3 {
			t.Fatalf("%d orders within an hour from %v: %v", n, at.Sub(start), failing.calls)
		}
	}
	last := failing.calls[len(failing.calls)-1]
	if gap := last.Sub(failing.calls[len(failing.calls)-2]); gap != acmeRetryMax {
		t.Fatalf("backoff not capped at %v: %v", acmeRetryMax, gap)
	}
	// Success: the certificate is served, Hello is told, the schedule is gone.
	failing.errs = nil
	b := newScheduled(t, dir, clock, failing)
	changed := 0
	b.onChange = func() { changed++ }
	clock.t = last.Add(acmeRetryMax)
	if d := b.step(context.Background()); d != acmeCheck || changed != 1 {
		t.Fatalf("success: wait %v, onChange %d", d, changed)
	}
	if _, err := os.Stat(filepath.Join(dir, "node1.example.com.retry")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("schedule kept after success: %v", err)
	}
	served, err := b.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	// Not due: no order. Due (29 days left) and failing: the current
	// certificate stays and the schedule starts again at acmeRetryFirst.
	if d := b.step(context.Background()); d != acmeCheck {
		t.Fatalf("not due: %v", d)
	}
	calls := len(failing.calls)
	clock.t = clock.t.Add(61 * 24 * time.Hour)
	failing.errs = []error{errValidation}
	if d := b.step(context.Background()); d != acmeRetryFirst || len(failing.calls) != calls+1 {
		t.Fatalf("failed renewal: wait %v", d)
	}
	if again, err := b.GetCertificate(&tls.ClientHelloInfo{}); err != nil || again != served {
		t.Fatalf("a failed renewal replaced the certificate: %v", err)
	}
}

// A rateLimited answer waits for the CA's Retry-After (at least an hour).
func TestACMEScheduleHonoursRetryAfter(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	limited := &acme.Error{StatusCode: 429, ProblemType: "urn:ietf:params:acme:error:rateLimited", Header: http.Header{"Retry-After": []string{"7200"}}}
	f := &fakeIssuer{t: t, errs: []error{fmt.Errorf("acmecert: authorize: %w", limited), fmt.Errorf("x: %w", &acme.Error{ProblemType: "urn:ietf:params:acme:error:rateLimited"})}}
	dir := t.TempDir()
	a := newScheduled(t, dir, clock, f)
	if d := a.step(context.Background()); d != 2*time.Hour {
		t.Fatalf("Retry-After 7200: wait %v", d)
	}
	clock.t = clock.t.Add(2 * time.Hour)
	if d := newScheduled(t, dir, clock, f).step(context.Background()); d != acmeRateLimitMin {
		t.Fatalf("rateLimited without Retry-After: wait %v", d)
	}
}

// A malformed schedule counts as one failure, a far-future one (clock set
// back) is clamped to acmeRetryMax, and an unstorable one stops ordering.
func TestACMEScheduleFileEdgeCases(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	path := filepath.Join(dir, "node1.example.com.retry")
	f := &fakeIssuer{t: t, errs: slices.Repeat([]error{errValidation}, 10)}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if d := newScheduled(t, dir, clock, f).step(context.Background()); d != 2*acmeRetryFirst || len(f.calls) != 1 {
		t.Fatalf("malformed: wait %v, calls %d", d, len(f.calls))
	}
	if err := os.WriteFile(path, []byte(`{"not_before":"2036-01-01T00:00:00Z","backoff_ns":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if d := newScheduled(t, dir, clock, f).step(context.Background()); d != acmeRetryMax || len(f.calls) != 1 {
		t.Fatalf("far future: wait %v, calls %d", d, len(f.calls))
	}
	// The schedule path is a non-empty directory: it cannot be replaced,
	// so no order starts (root-proof, unlike a read-only directory).
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if d := newScheduled(t, dir, clock, f).step(context.Background()); len(f.calls) != 1 || d <= 0 {
		t.Fatalf("unstorable schedule ordered: wait %v, calls %d", d, len(f.calls))
	}
}

// Review L4: the challenge configuration is asked for the configured
// domain only, even if the issuer would answer another name.
func TestACMEChallengeOnlyForTheDomain(t *testing.T) {
	clock := &fakeClock{t: time.Now()}
	a := newScheduled(t, t.TempDir(), clock, &fakeIssuer{t: t})
	cfg := a.TLSConfig()
	if _, err := cfg.GetConfigForClient(&tls.ClientHelloInfo{ServerName: "other.example.com", SupportedProtos: []string{acme.ALPNProto}}); !errors.Is(err, acmecert.ErrNoChallenge) {
		t.Fatalf("other name: %v", err)
	}
	if c, err := cfg.GetConfigForClient(&tls.ClientHelloInfo{ServerName: "Node1.Example.com.", SupportedProtos: []string{acme.ALPNProto}}); c == nil || err != nil {
		t.Fatalf("the domain: %v %v", c, err)
	}
}

// Run stops when the context ends, also while it sleeps.
func TestACMERunStopsWithTheContext(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	f := &fakeIssuer{t: t, errs: []error{errValidation}}
	a := newScheduled(t, t.TempDir(), clock, f)
	ctx, cancel := context.WithCancel(context.Background())
	var slept []time.Duration
	a.sleep = func(_ context.Context, d time.Duration) bool {
		slept = append(slept, d)
		cancel()
		return false
	}
	a.Run(ctx)
	if len(f.calls) != 1 || len(slept) != 1 || slept[0] != acmeRetryFirst {
		t.Fatalf("calls %d, slept %v", len(f.calls), slept)
	}
}
