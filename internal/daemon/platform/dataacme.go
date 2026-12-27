package platform

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/acmecert"
	"github.com/halvo/halvo/internal/shared/backoff"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// ACME timing of the data-path certificate (SPEC-0012 D52, as the panel's
// D21): renew 30 days before expiry, check twice a day, retry a failed
// order after a growing pause. Every order is one authorization, by
// TLS-ALPN-01 or HTTP-01 (SPEC-0017 D12); Let's Encrypt allows 5 failed authorizations per account
// and hostname per hour. The next allowed order is stored before each
// order (acmeRetryState), so the schedule 0, 20, 60, 140 min … holds at
// most 3 orders in any hour, across restarts of halvod too.
const (
	acmeRenewBefore = 30 * 24 * time.Hour
	acmeCheck       = 12 * time.Hour
	acmeOrderLimit  = 5 * time.Minute
	acmeRetryFirst  = 20 * time.Minute
	acmeRetryMax    = 6 * time.Hour
	// acmeRateLimitMin is the pause after a rateLimited answer without
	// Retry-After.
	acmeRateLimitMin = time.Hour
	maxRetryFile     = 4096
)

// errNoDataCert fails a handshake while no ACME certificate exists yet:
// halvod never serves cleartext or a self-signed certificate (D52).
var errNoDataCert = errors.New("halvod: no data-path certificate yet (the ACME order is pending)")

// acmeDataCert is the data-path certificate of --tls-acme-domain (SPEC-0012
// D52): ordered for exactly that domain, by TLS-ALPN-01 on the data-path
// listener (port 443) or by HTTP-01 on the issuer's own listener, which is
// open only during an order (SPEC-0017 D12), cached in /var/lib/halvod/acme
// (Config.TLSACMEDir) and renewed by Run. Like dataCert, Hello reports its
// SPKI and a new key triggers onChange.
type acmeDataCert struct {
	issuer   acmeIssuer
	dir      string
	domain   string
	now      func() time.Time
	sleep    func(context.Context, time.Duration) bool
	logger   *slog.Logger
	onChange func()

	mu   sync.RWMutex
	cert *tls.Certificate
	leaf *x509.Certificate
	spki []byte
}

// acmeIssuer is the part of acmecert.Issuer the data path uses (a fake in
// the schedule tests).
type acmeIssuer interface {
	Obtain(ctx context.Context, domain string) (*tls.Certificate, *x509.Certificate, error)
	ChallengeConfig(hello *tls.ClientHelloInfo, name string) (*tls.Config, error)
}

// acmeDataConfig configures newACMEDataCert; DirectoryURL, HTTPClient,
// Listen and Now are test hooks (production: Let's Encrypt, the public
// safehttp client, the net package, time.Now).
type acmeDataConfig struct {
	Dir, Domain string
	// Challenge is config.ChallengeTLSALPN01 (also "") or ChallengeHTTP01,
	// which is answered on HTTPListen.
	Challenge    string
	HTTPListen   string
	Listen       func(ctx context.Context, network, address string) (net.Listener, error)
	DirectoryURL string
	HTTPClient   *http.Client
	Now          func() time.Time
	Logger       *slog.Logger
}

// newACMEDataCert prepares the cache directory (0700) and loads a cached,
// still valid certificate of the domain; it orders nothing.
func newACMEDataCert(cfg acmeDataConfig) (*acmeDataCert, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	ac := acmecert.Config{
		CacheDir: cfg.Dir, DirectoryURL: cfg.DirectoryURL, HTTPClient: cfg.HTTPClient,
		UserAgent: "halvod", Challenges: []string{acmecert.TLSALPN01}, Now: cfg.Now,
	}
	if cfg.Challenge == config.ChallengeHTTP01 {
		ac.Challenges, ac.HTTPListen, ac.Listen = []string{acmecert.HTTP01}, cfg.HTTPListen, cfg.Listen
	}
	issuer, err := acmecert.New(ac)
	if err != nil {
		return nil, err
	}
	a := &acmeDataCert{issuer: issuer, dir: cfg.Dir, domain: cfg.Domain, now: cfg.Now, sleep: sleepCtx, logger: cfg.Logger}
	if cert, leaf, err := issuer.LoadCached(cfg.Domain); err == nil && cert != nil {
		_ = a.set(cert, leaf)
	}
	return a, nil
}

// publicACMEClient is the ACME client's HTTP: the daemon's public safehttp
// client (AGENTS.md: outbound HTTP only through safehttp).
func publicACMEClient(public *safehttp.Client) *http.Client {
	return &http.Client{Transport: doerTransport{public.Unary()}, Timeout: 2 * time.Minute}
}

type doerTransport struct{ d safehttp.Doer }

func (t doerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return t.d.Do(r) }

// set installs cert and reports whether its key changed from a previous one.
func (a *acmeDataCert) set(cert *tls.Certificate, leaf *x509.Certificate) bool {
	spki, err := spkiSHA256(cert)
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	changed := a.spki != nil && !bytes.Equal(a.spki, spki)
	a.cert, a.leaf, a.spki = cert, leaf, spki
	return changed
}

// GetCertificate serves the ACME certificate, whatever the server name (the
// domain is the only name it has); without one the handshake fails.
func (a *acmeDataCert) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cert == nil {
		return nil, errNoDataCert
	}
	return a.cert, nil
}

// TLSConfig is the data-path listener configuration: the certificate, and
// for a TLS-ALPN-01 validation handshake of the domain the challenge
// certificate (GetConfigForClient, since the server replaces NextProtos).
func (a *acmeDataCert) TLSConfig() *tls.Config {
	return &tls.Config{
		GetCertificate: a.GetCertificate,
		MinVersion:     tls.VersionTLS12,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if !acmecert.IsChallengeHello(hello) {
				return nil, nil
			}
			name := strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))
			if name != a.domain {
				return nil, acmecert.ErrNoChallenge
			}
			return a.issuer.ChallengeConfig(hello, name)
		},
	}
}

// SPKI returns the current certificate's SPKI SHA-256 (nil before the
// first certificate).
func (a *acmeDataCert) SPKI() []byte {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return bytes.Clone(a.spki)
}

// due reports whether the certificate is missing or expires within
// acmeRenewBefore.
func (a *acmeDataCert) due() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.leaf == nil || !a.now().Add(acmeRenewBefore).Before(a.leaf.NotAfter)
}

// obtain orders once and installs the certificate.
func (a *acmeDataCert) obtain(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, acmeOrderLimit)
	defer cancel()
	cert, leaf, err := a.issuer.Obtain(ctx, a.domain)
	if err != nil {
		return err
	}
	first := a.SPKI() == nil
	changed := a.set(cert, leaf)
	a.logger.Info("data-path ACME certificate obtained", "domain", a.domain, "not_after", leaf.NotAfter.UTC().Format(time.RFC3339))
	if (first || changed) && a.onChange != nil {
		// A new key, or the first certificate: a new Hello reports it.
		a.onChange()
	}
	return nil
}

// acmeRetryState is the stored order schedule of the domain
// (<cache>/<domain>.retry, 0600): no order before NotBefore; Backoff is the
// pause the last order reserved. Problem is why the last order failed, for
// halvod doctor; a success removes the file.
type acmeRetryState struct {
	NotBefore time.Time     `json:"not_before"`
	Backoff   time.Duration `json:"backoff_ns"`
	Problem   string        `json:"problem,omitempty"`
}

// The values of acmeRetryState.Problem.
const (
	acmeOrderFailed = "order_failed"
	acmeListenBusy  = "http_listen_busy"
	acmeListenError = "http_listen_failed"
)

func (a *acmeDataCert) retryPath() string { return acmeRetryPath(a.dir, a.domain) }

func acmeRetryPath(dir, domain string) string { return filepath.Join(dir, domain+".retry") }

// loadRetry reads the stored schedule; none is the zero state. A file that
// is unreadable, oversized or malformed counts as one failed order, and a
// NotBefore beyond acmeRetryMax (a clock set back) is clamped.
func (a *acmeDataCert) loadRetry() acmeRetryState {
	data, err := os.ReadFile(a.retryPath())
	if errors.Is(err, os.ErrNotExist) {
		return acmeRetryState{}
	}
	var st acmeRetryState
	if err != nil || len(data) > maxRetryFile || json.Unmarshal(data, &st) != nil || st.Backoff < 0 {
		return acmeRetryState{Backoff: acmeRetryFirst}
	}
	if limit := a.now().Add(acmeRetryMax); st.NotBefore.After(limit) {
		st.NotBefore = limit
	}
	st.Backoff = min(st.Backoff, acmeRetryMax)
	return st
}

func (a *acmeDataCert) saveRetry(st acmeRetryState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return acmecert.WriteFile(a.retryPath(), data)
}

// rateLimit returns the CA's Retry-After of a rateLimited error.
func rateLimit(err error) (time.Duration, bool) {
	var e *acme.Error
	if !errors.As(err, &e) {
		return 0, false
	}
	d, ok := acme.RateLimit(e)
	return max(d, acmeRateLimitMin), ok
}

// step orders when the certificate is missing or due and the stored
// schedule allows it, and returns the time until the next step. Before an
// order it stores the next allowed time, so neither a failure nor a crash
// or restart during the order can order sooner; a success removes the
// schedule. A failed renewal keeps the current certificate. When the
// HTTP-01 address cannot be opened, the CA was not asked: the schedule goes
// back to what it was, so a restart after the port is free orders at once.
func (a *acmeDataCert) step(ctx context.Context) time.Duration {
	if !a.due() {
		return acmeCheck
	}
	st := a.loadRetry()
	now := a.now()
	if now.Before(st.NotBefore) {
		return st.NotBefore.Sub(now)
	}
	next := acmeRetryFirst
	if st.Backoff > 0 {
		next = backoff.Grow(st.Backoff, acmeRetryFirst, acmeRetryMax)
	}
	reserved := acmeRetryState{NotBefore: now.Add(next), Backoff: next, Problem: st.Problem}
	if err := a.saveRetry(reserved); err != nil {
		// Without a stored schedule an order could repeat on every restart.
		a.logger.Warn("data-path ACME order not started: its schedule cannot be stored", "domain", a.domain, "error", err.Error())
		return next
	}
	err := a.obtain(ctx)
	if err == nil {
		if e := os.Remove(a.retryPath()); e != nil && !errors.Is(e, os.ErrNotExist) {
			a.logger.Warn("data-path ACME schedule not removed", "domain", a.domain, "error", e.Error())
		}
		return acmeCheck
	}
	if ctx.Err() != nil {
		return 0
	}
	if listen, ok := errors.AsType[*acmecert.ListenError](err); ok {
		st.Problem = acmeListenError
		if listen.Busy() {
			st.Problem = acmeListenBusy
		}
		a.storeProblem(st)
		a.logger.Warn("data-path ACME order not started: the HTTP-01 address cannot be used; the current certificate stays", "domain", a.domain,
			"listen", listen.Addr, "error", err.Error(), "fix", acmeListenFix, "retry_at", a.now().Add(acmeRetryFirst).UTC().Format(time.RFC3339))
		return acmeRetryFirst
	}
	reserved.Problem = acmeOrderFailed
	if d, ok := rateLimit(err); ok && now.Add(d).After(reserved.NotBefore) {
		reserved.NotBefore = now.Add(d)
	}
	a.storeProblem(reserved)
	wait := max(reserved.NotBefore.Sub(a.now()), 0)
	a.logger.Warn("data-path ACME order failed; retrying later", "domain", a.domain, "retry_at", reserved.NotBefore.UTC().Format(time.RFC3339), "error", err.Error())
	return wait
}

// storeProblem stores the schedule after a failed order.
func (a *acmeDataCert) storeProblem(st acmeRetryState) {
	if err := a.saveRetry(st); err != nil {
		a.logger.Warn("data-path ACME schedule not stored", "domain", a.domain, "error", err.Error())
	}
}

// Run steps until ctx ends: it orders the certificate when it is missing or
// due, after the listener is up (TLS-ALPN-01 is answered on it), and checks
// again every acmeCheck or when the schedule allows the next order. The
// current certificate stays until a new one is issued.
func (a *acmeDataCert) Run(ctx context.Context) {
	for {
		d := a.step(ctx)
		if ctx.Err() != nil || !a.sleep(ctx, d) {
			return
		}
	}
}

// sleepCtx waits d or until ctx ends (false).
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
