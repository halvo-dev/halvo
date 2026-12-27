package platform

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/acmecert"
)

// refuseHTTP fails the test when the ACME client asks the CA.
type refuseHTTP struct{ t *testing.T }

func (r refuseHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	r.t.Errorf("request to the CA: %s", req.URL)
	return nil, http.ErrNotSupported
}

// SPEC-0017 D12: when another program holds the HTTP-01 address, a renewal
// fails with a clear message in the log and in halvod doctor, the CA is not
// asked, the previous certificate stays, and a restart orders again at once
// instead of waiting for the schedule.
// Task: TASK-0583 AC-03
func TestACMEHTTP01PortBusy(t *testing.T) {
	var lc net.ListenConfig
	other, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	const domain = "node1.example.com"
	dir, addr := filepath.Join(t.TempDir(), "acme"), other.Addr().String()
	clock := &fakeClock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	cacheACMECert(t, dir, domain, clock.t.Add(20*24*time.Hour))
	var log bytes.Buffer
	open := func() *acmeDataCert {
		t.Helper()
		a, err := newACMEDataCert(acmeDataConfig{Dir: dir, Domain: domain, Challenge: config.ChallengeHTTP01, HTTPListen: addr,
			HTTPClient: &http.Client{Transport: refuseHTTP{t}}, Now: clock.now, Logger: slog.New(slog.NewTextHandler(&log, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := open()
	before, err := a.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if d := a.step(t.Context()); d != acmeRetryFirst {
		t.Fatalf("next try in %v, want %v", d, acmeRetryFirst)
	}
	if after, err := a.GetCertificate(nil); err != nil || after != before {
		t.Fatalf("the previous certificate is gone: %v", err)
	}
	if out := log.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, addr+" is in use by another program") || !strings.Contains(out, "--tls-acme-http-listen") || !strings.Contains(out, domain) {
		t.Fatalf("log: %s", out)
	}

	c := config.Config{TLSACMEDomain: domain, TLSACMEDir: dir, TLSACMEChallenge: config.ChallengeHTTP01, TLSACMEHTTPListen: addr}
	check, ok := acmeHTTPCheck(c, clock.t)
	if !ok || check.Status != doctor.Warning || !strings.Contains(check.Detail, addr+" is in use by another program") ||
		!strings.Contains(check.Detail, "stays in use until 2026-12-17") || check.Fix != acmeListenFix {
		t.Fatalf("doctor with a certificate: %+v", check)
	}
	if check, _ = acmeHTTPCheck(c, clock.t.Add(21*24*time.Hour)); check.Status != doctor.Failed || !strings.Contains(check.Detail, "no valid certificate") {
		t.Fatalf("doctor after the certificate expired: %+v", check)
	}

	// The port is free again and halvod restarts: it orders at once, and
	// the success clears the doctor's message.
	f := &fakeIssuer{t: t, now: clock.now}
	b := open()
	b.issuer = f
	if d := b.step(t.Context()); d != acmeCheck || len(f.calls) != 1 {
		t.Fatalf("after a restart: wait %v, orders %d", d, len(f.calls))
	}
	if check, ok = acmeHTTPCheck(c, clock.t); !ok || check.Status != doctor.OK || !strings.Contains(check.Detail, "open only during an order") {
		t.Fatalf("doctor after the success: %+v", check)
	}
}

// SPEC-0017 D12: a busy address does not shorten the pause after orders the
// CA refused, and the doctor tells the causes apart.
// Task: TASK-0583 AC-03
func TestACMEHTTP01Problems(t *testing.T) {
	const domain = "node1.example.com"
	dir := t.TempDir()
	clock := &fakeClock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	busy := &acmecert.ListenError{Addr: ":80", Err: context.DeadlineExceeded}
	f := &fakeIssuer{t: t, errs: []error{errValidation, busy, errValidation}}
	c := config.Config{TLSACMEDomain: domain, TLSACMEDir: dir, TLSACMEChallenge: config.ChallengeHTTP01, TLSACMEHTTPListen: ":80"}
	step := func(wait time.Duration, detail, fix string) {
		t.Helper()
		if d := newScheduled(t, dir, clock, f).step(t.Context()); d != wait {
			t.Fatalf("wait %v, want %v", d, wait)
		}
		check, ok := acmeHTTPCheck(c, clock.t)
		if !ok || check.Status != doctor.Failed || !strings.Contains(check.Detail, detail) || !strings.Contains(check.Fix, fix) {
			t.Fatalf("doctor: %+v, want %q and %q", check, detail, fix)
		}
		clock.t = clock.t.Add(wait)
	}
	step(acmeRetryFirst, "the last order for node1.example.com failed", "the next order is at 2026-11-27T12:20:00Z")
	step(acmeRetryFirst, ":80 cannot be opened", "--tls-acme-http-listen")
	step(2*acmeRetryFirst, "the last order for node1.example.com failed", "on port 80")

	c.TLSACMEChallenge = config.ChallengeTLSALPN01
	if _, ok := acmeHTTPCheck(c, clock.t); ok {
		t.Fatal("the check appears on a TLS-ALPN-01 node")
	}
}
