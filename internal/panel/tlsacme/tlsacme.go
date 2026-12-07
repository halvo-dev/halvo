// Package tlsacme is the panel's automatic TLS (SPEC-0012 D21, D38(12),
// T-I04; TASK-0116): with a domain, a certificate from an ACME CA (RFC 8555,
// golang.org/x/crypto/acme) validated by TLS-ALPN-01 on the TLS listener or
// HTTP-01 on the plain listener, cached in a 0700 directory and renewed 30
// days before expiry; without one, a self-signed certificate (ECDSA P-256, 10
// years) created once in its own 0700 directory, whose SHA-256 fingerprint
// `halvo setup code` prints.
//
// Nodes pin the self-signed certificate (node.sh --fingerprint), so a
// self-signed certificate this package created is never replaced because
// the public host changed (TASK-0323): a DNS name none of the existing
// certificates covers gets an additional self-signed pair
// (self-signed-<n>.crt/.key in the same directory), selected only by a
// handshake naming it (SNI); every handshake without a name or with an IP
// address gets the main certificate, as before.
//
// Only the configured domain is ever ordered (D38(12)): orders start from
// Obtain (the setup wizard's instance step) or the renewal of that domain,
// never from a TLS handshake, and challenge responses exist only for the
// domain being ordered. Every other name, and the domain while no
// certificate is available, gets the self-signed certificate. The ACME
// client's HTTP traffic goes through the client the caller passes (the
// panel's safehttp public client in production).
//
// The ACME order, challenges and cache are internal/shared/acmecert's,
// shared with the daemon's data path (SPEC-0012 D52); it uses
// golang.org/x/crypto/acme directly instead of its autocert package, since
// autocert imports golang.org/x/net/idna, which is not a dependency of this
// module (TASK-0116 Results).
package tlsacme

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/shared/acmecert"
)

// Defaults (D21).
const (
	DefaultCacheDir      = "/var/lib/halvo/acme"
	DefaultSelfSignedDir = "/var/lib/halvo/tls"
	// LetsEncrypt is the default ACME directory.
	LetsEncrypt        = acmecert.LetsEncrypt
	SelfSignedValidity = 10 * 365 * 24 * time.Hour
	RenewBefore        = 30 * 24 * time.Hour
	selfSignedCert     = "self-signed.crt"
	selfSignedKey      = "self-signed.key"
	// selfSignedExtra is the name pattern of an additional pair (n ≥ 2).
	selfSignedExtra = "self-signed-%d"
	challengePrefix = "/.well-known/acme-challenge/"
)

// ErrNoCertificate is returned for a challenge handshake without a pending
// challenge.
var ErrNoCertificate = errors.New("tlsacme: no certificate for this name")

// Config configures the manager.
type Config struct {
	// CacheDir holds the ACME account key and certificates (created 0700).
	CacheDir string
	// SelfSignedDir holds the self-signed certificate (created 0700).
	SelfSignedDir string
	// DirectoryURL is the ACME directory; "" is Let's Encrypt.
	DirectoryURL string
	// HTTPClient sends the ACME requests (a safehttp public client in
	// production, a client trusting the test CA in tests).
	HTTPClient *http.Client
	// Email is the optional ACME account contact.
	Email string
	// Hosts are extra names of the self-signed certificate (serve passes
	// the host of the public URL: an IP SAN for an address, a DNS SAN for
	// a name); "localhost" is always included. A host that no self-signed
	// certificate of the directory covers gets an additional pair at New
	// when the main certificate is one of this package's; an existing
	// certificate is never replaced for it (TASK-0323).
	Hosts []string
	// Now is the clock (nil: time.Now).
	Now func() time.Time
	// HTTPSPort is the port the plain listener redirects to ("" or "443":
	// none in the URL).
	HTTPSPort string
	// Logger reports a replaced broken self-signed pair and an additional
	// one (nil: discard).
	Logger *slog.Logger
}

// Manager serves the panel certificate.
type Manager struct {
	issuer    *acmecert.Issuer
	now       func() time.Time
	self      selfSignedSet
	httpsPort string

	mu     sync.RWMutex
	domain string
	cert   *tls.Certificate
	leaf   *x509.Certificate
}

// New loads or creates the self-signed certificate and prepares ACME.
func New(cfg Config) (*Manager, error) {
	if cfg.CacheDir == "" {
		cfg.CacheDir = DefaultCacheDir
	}
	if cfg.SelfSignedDir == "" {
		cfg.SelfSignedDir = DefaultSelfSignedDir
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.DirectoryURL == "" {
		cfg.DirectoryURL = LetsEncrypt
	}
	set, err := loadOrCreateSelfSigned(cfg.SelfSignedDir, cfg.Hosts, cfg.Now(), cfg.Logger)
	if err != nil {
		return nil, err
	}
	issuer, err := acmecert.New(acmecert.Config{
		CacheDir: cfg.CacheDir, DirectoryURL: cfg.DirectoryURL, HTTPClient: cfg.HTTPClient, Email: cfg.Email,
		UserAgent: "halvo-panel", Challenges: []string{acmecert.TLSALPN01, acmecert.HTTP01}, Now: cfg.Now,
	})
	if err != nil {
		return nil, fmt.Errorf("tlsacme: %w", err)
	}
	return &Manager{issuer: issuer, now: cfg.Now, self: set, httpsPort: cfg.HTTPSPort}, nil
}

// Domain returns the configured domain ("" without one).
func (m *Manager) Domain() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.domain
}

// SetDomain configures the domain at startup (serve, from setup.state) and
// loads its cached certificate, if any; it never orders one.
func (m *Manager) SetDomain(domain string) {
	domain = strings.ToLower(domain)
	cert, leaf, _ := m.issuer.LoadCached(domain)
	m.mu.Lock()
	m.domain, m.cert, m.leaf = domain, cert, leaf
	m.mu.Unlock()
}

// Obtain orders the certificate of domain now and makes domain the
// configured one (the setup wizard's instance step, D20(3)); on failure the
// previous domain and certificate stay.
func (m *Manager) Obtain(ctx context.Context, domain string) error {
	domain = strings.ToLower(domain)
	cert, leaf, err := m.issuer.Obtain(ctx, domain)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.domain, m.cert, m.leaf = domain, cert, leaf
	m.mu.Unlock()
	return nil
}

// RenewDue reports whether the domain's certificate is missing or expires
// within RenewBefore.
func (m *Manager) RenewDue() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.domain != "" && (m.leaf == nil || !m.now().Add(RenewBefore).Before(m.leaf.NotAfter))
}

// NotAfter returns the expiry of the domain's certificate (zero without
// one).
func (m *Manager) NotAfter() time.Time {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.leaf == nil {
		return time.Time{}
	}
	return m.leaf.NotAfter
}

// GetCertificate is tls.Config.GetCertificate: the TLS-ALPN-01 challenge
// certificate for an acme-tls/1 handshake of the domain being ordered, the
// ACME certificate for the configured domain, and a self-signed
// certificate for everything else (Manager.selfSignedFor). A handshake
// never starts an order.
func (m *Manager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	name := strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))
	if slices.Contains(hello.SupportedProtos, acme.ALPNProto) {
		cert := m.issuer.ALPNCertificate(name)
		if cert == nil {
			return nil, ErrNoCertificate
		}
		return cert, nil
	}
	if acmeCert := m.acmeFor(name); acmeCert != nil {
		return acmeCert, nil
	}
	return m.self.choose(name).cert, nil
}

// acmeFor returns the ACME certificate when name is the configured domain
// and its certificate exists, else nil.
func (m *Manager) acmeFor(name string) *tls.Certificate {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.domain != "" && name == m.domain && m.cert != nil {
		return m.cert
	}
	return nil
}

// TLSConfig returns the listener configuration (TLS 1.2+, h2, http/1.1).
// A TLS-ALPN-01 validation handshake (ALPN acme-tls/1 only) gets its own
// configuration through GetConfigForClient, so it negotiates acme-tls/1
// even where the server replaces NextProtos (internal/shared/httpserver).
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{
		GetCertificate: m.GetCertificate,
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"h2", "http/1.1"},
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if !slices.Contains(hello.SupportedProtos, acme.ALPNProto) {
				return nil, nil
			}
			cert, err := m.GetCertificate(hello)
			if err != nil {
				return nil, err
			}
			return &tls.Config{Certificates: []tls.Certificate{*cert}, NextProtos: []string{acme.ALPNProto}, MinVersion: tls.VersionTLS12}, nil
		},
	}
}

// HTTPHandler answers HTTP-01 challenges on the plain listener and passes
// everything else to fallback (nil: a permanent redirect to HTTPS).
func (m *Manager) HTTPHandler(fallback http.Handler) http.Handler {
	if fallback == nil {
		fallback = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "Use HTTPS", http.StatusBadRequest)
				return
			}
			host, _, err := net.SplitHostPort(r.Host)
			if err != nil {
				host = r.Host
			}
			if m.httpsPort != "" && m.httpsPort != "443" {
				host = net.JoinHostPort(host, m.httpsPort)
			}
			http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusMovedPermanently) //nolint:gosec // the same host, only the scheme changes
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, challengePrefix) {
			fallback.ServeHTTP(w, r)
			return
		}
		resp, ok := m.issuer.HTTP01Response(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, resp) //nolint:gosec // the key authorization of this manager's own pending challenge, sent as text/plain
	})
}

// Fingerprint is the SHA-256 of the main self-signed certificate
// (self-signed.crt; DER, upper-case hex pairs separated by colons), printed
// by `halvo setup code` (T-I04).
func (m *Manager) Fingerprint() string { return m.self.pairs[0].fp }

// SelfSignedFingerprintFor returns the fingerprint of the self-signed
// certificate a client that connects to host gets, by the same choice as
// GetCertificate for a handshake naming host (selfSignedSet.choose; an IP
// address names nothing), and "" when it gets the ACME certificate of the
// configured domain. The node commands pin it (TASK-0186, audit J-02; per
// host since TASK-0323).
func (m *Manager) SelfSignedFingerprintFor(host string) string {
	if m.acmeFor(host) != nil {
		return ""
	}
	return m.self.choose(host).fp
}

// Fingerprint returns the colon-separated upper-case SHA-256 of der.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(h)/2)
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// SelfSignedFingerprintForHost reads the fingerprint of the self-signed
// certificate in dir that a client of host gets (the choice of
// SelfSignedFingerprintFor) without creating, moving or locking anything;
// ok is false when no main certificate exists (`halvo setup code`,
// TASK-0323).
func SelfSignedFingerprintForHost(dir, host string) (string, bool, error) {
	set, err := readInventory(dir)
	if err != nil || len(set.pairs) == 0 || set.pairs[0].n != 1 {
		return "", false, err
	}
	// Match loadOrCreateSelfSigned: an operator-supplied main certificate
	// is served alone. Keep readInventory complete for doctor.
	if !createdHere(set.pairs[0].leaf) {
		set.pairs = set.pairs[:1]
	}
	return set.choose(host).fp, true, nil
}

// SelfSignedFingerprint reads the fingerprint of the main self-signed
// certificate in dir without creating one; ok is false when none exists.
func SelfSignedFingerprint(dir string) (string, bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, selfSignedCert)) //nolint:gosec // the configured certificate directory
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", false, errors.New("tlsacme: malformed self-signed certificate")
	}
	return Fingerprint(block.Bytes), true, nil
}

// selfSignedCN is the subject (and issuer) of the certificate this package
// creates; a pair in the directory without it is not replaced for a
// missing host.
const selfSignedCN = "Halvo panel (self-signed)"

// loadOrCreateSelfSigned loads the main self-signed pair or creates one
// (F4): both files are written to temporary files, synced and renamed, the
// certificate last, then the directory is synced, so a crash leaves either
// no certificate or a complete pair. A missing, empty or mismatched half of
// an earlier pair is moved aside (*.broken-<unix time>) and a new pair is
// created; the fingerprint changes and a warning is logged. When the main
// pair is gone entirely (both files removed to retire it) and an additional
// pair exists, the oldest additional pair becomes the main one (promote).
//
// A loaded pair is never replaced because it is not valid for one of hosts
// (TASK-0323: nodes may have pinned it). When the main certificate is one
// this package created, the DNS names no loaded certificate covers get one
// new additional pair (self-signed-<n>, n one above the highest), logged at
// WARN with both fingerprints. An IP address gets none: handshakes without
// a DNS name always get the main certificate, so an additional one would
// never be served; a warning names the address. A main certificate this
// package did not create is kept alone, as before, and no additional pair
// is served next to it.
//
// The whole sequence runs under an exclusive lock of the directory
// (lockDir), so panel processes starting at once (an update) never
// allocate the same additional pair or interleave a promotion.
func loadOrCreateSelfSigned(dir string, hosts []string, now time.Time, logger *slog.Logger) (selfSignedSet, error) {
	unlock, err := lockDir(dir)
	if err != nil {
		return selfSignedSet{}, err
	}
	defer unlock()
	certPath, keyPath := filepath.Join(dir, selfSignedCert), filepath.Join(dir, selfSignedKey)
	hosts = normalizeHosts(hosts)
	if err := recoverPromotion(dir, certPath, keyPath); err != nil {
		return selfSignedSet{}, err
	}
	extras, err := loadExtras(dir, now, logger)
	if err != nil {
		return selfSignedSet{}, err
	}
	if len(extras) > 0 && absent(certPath) && absent(keyPath) {
		if err := promote(dir, extras[0].n, certPath, keyPath); err != nil {
			return selfSignedSet{}, err
		}
		if logger != nil {
			logger.Warn("the main self-signed certificate was removed; the oldest additional one is the main certificate now",
				"directory", dir, "sha256", extras[0].fp)
		}
		extras = extras[1:]
	}
	// A new main pair names only the hosts no additional pair covers, so
	// those keep the certificate nodes pinned for them.
	main, err := loadOrCreateMain(dir, certPath, keyPath, selfSignedSet{pairs: extras}.missing(hosts), now, logger)
	if err != nil {
		return selfSignedSet{}, err
	}
	if !createdHere(main.leaf) {
		if missing := (selfSignedSet{pairs: []selfSignedPair{main}}).missing(hosts); len(missing) > 0 && logger != nil {
			logger.Warn("the certificate in the self-signed directory is not valid for the panel's public host and was not created by Halvo; it is kept",
				"directory", dir, "missing_hosts", missing, "sha256", main.fp)
		}
		return selfSignedSet{pairs: []selfSignedPair{main}}, nil
	}
	set := selfSignedSet{pairs: append([]selfSignedPair{main}, extras...)}
	var names []string
	for _, h := range set.missing(hosts) {
		if parseIP(h) != nil {
			if logger != nil {
				logger.Warn("the main self-signed certificate does not name the panel's public address; clients of an address always get the main certificate, so it is kept; use a DNS name or re-pin nodes deliberately",
					"directory", dir, "address", h, "sha256", main.fp)
			}
			continue
		}
		names = append(names, h)
	}
	if len(names) == 0 {
		return set, nil
	}
	n := 2
	if len(extras) > 0 {
		n = extras[len(extras)-1].n + 1
	}
	base := filepath.Join(dir, fmt.Sprintf(selfSignedExtra, n))
	created, _, err := createSelfSigned(dir, base+".crt", base+".key", names, now)
	if err != nil {
		return selfSignedSet{}, err
	}
	extra, err := newPair(created, n)
	if err != nil {
		return selfSignedSet{}, err
	}
	if logger != nil {
		logger.Warn("the self-signed certificate is not valid for the panel's public host; it is kept for the names it covers and an additional certificate serves the new host",
			"directory", dir, "missing_hosts", names, "kept_sha256", main.fp, "additional_sha256", extra.fp, "additional_file", filepath.Base(base)+".crt")
	}
	set.pairs = append(set.pairs, extra)
	return set, nil
}

// lockFile is the directory lock of loadOrCreateSelfSigned.
const lockFile = ".lock"

// lockDir creates dir (0700) if needed and takes an exclusive flock on its
// lock file, waiting for another process that holds it; unlock releases it.
func lockDir(dir string) (unlock func(), err error) {
	if absent(dir) {
		if err := acmecert.PrivateDir(dir); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600) //nolint:gosec // the lock file of the configured private directory
	if err != nil {
		return nil, fmt.Errorf("tlsacme: lock: %w", err)
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("tlsacme: lock: %w", err)
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}, nil
}

// loadOrCreateMain loads self-signed.crt/.key or creates them (see
// loadOrCreateSelfSigned).
func loadOrCreateMain(dir, certPath, keyPath string, hosts []string, now time.Time, logger *slog.Logger) (selfSignedPair, error) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err == nil {
		return newPair(&cert, 1)
	}
	if err := acmecert.PrivateDir(dir); err != nil {
		return selfSignedPair{}, err
	}
	broken := false
	for _, p := range []string{certPath, keyPath} {
		if _, serr := os.Lstat(p); serr == nil {
			broken = true
			if rerr := os.Rename(p, fmt.Sprintf("%s.broken-%d", p, now.Unix())); rerr != nil {
				return selfSignedPair{}, fmt.Errorf("tlsacme: move the broken self-signed file aside: %w", rerr)
			}
		}
	}
	if broken && logger != nil {
		logger.Warn("the self-signed certificate pair was incomplete or unreadable and is replaced; its fingerprint changes",
			"directory", dir, "error", err.Error())
	}
	created, _, err := createSelfSigned(dir, certPath, keyPath, hosts, now)
	if err != nil {
		return selfSignedPair{}, err
	}
	return newPair(created, 1)
}

// extraPattern matches the certificate file of an additional pair.
var extraPattern = regexp.MustCompile(`^self-signed-([0-9]{1,6})\.crt$`)

// extraNumbers lists the numbers of the additional certificate files in
// dir in creation order.
func extraNumbers(dir string) ([]int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("tlsacme: %w", err)
	}
	var out []int
	for _, e := range entries {
		if sub := extraPattern.FindStringSubmatch(e.Name()); sub != nil {
			if n, err := strconv.Atoi(sub[1]); err == nil && n >= 2 {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// loadExtras loads the additional pairs of dir in creation order. A pair
// that does not load is moved aside like a broken main pair.
func loadExtras(dir string, now time.Time, logger *slog.Logger) ([]selfSignedPair, error) {
	nums, err := extraNumbers(dir)
	if err != nil {
		return nil, err
	}
	var out []selfSignedPair
	for _, n := range nums {
		base := filepath.Join(dir, fmt.Sprintf(selfSignedExtra, n))
		cert, lerr := tls.LoadX509KeyPair(base+".crt", base+".key")
		var pair selfSignedPair
		if lerr == nil {
			pair, lerr = newPair(&cert, n)
		}
		if lerr != nil {
			for _, p := range []string{base + ".crt", base + ".key"} {
				if _, serr := os.Lstat(p); serr == nil {
					if rerr := os.Rename(p, fmt.Sprintf("%s.broken-%d", p, now.Unix())); rerr != nil {
						return nil, fmt.Errorf("tlsacme: move the broken self-signed file aside: %w", rerr)
					}
				}
			}
			if logger != nil {
				logger.Warn("an additional self-signed certificate pair was incomplete or unreadable and is moved aside",
					"directory", dir, "file", filepath.Base(base)+".crt", "error", lerr.Error())
			}
			continue
		}
		out = append(out, pair)
	}
	return out, nil
}

// promoteMarker records a promotion in progress (the number of the
// additional pair); recoverPromotion completes it after a crash.
const promoteMarker = ".promote"

// promoteHook runs after each durable promotion step (tests inject a crash).
var promoteHook = func(step string) error { return nil }

// promote makes the additional pair n the main pair, crash-safe: the
// marker is written first; the pair is copied to the main names (key, then
// certificate, each atomically) and the directory synced; only then are
// the additional files and finally the marker removed. A crash at any step
// leaves the marker and a complete additional pair, or a complete main
// pair, and recoverPromotion finishes the work on the next start.
func promote(dir string, n int, certPath, keyPath string) error {
	if err := acmecert.WriteFile(filepath.Join(dir, promoteMarker), []byte(strconv.Itoa(n)+"\n")); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := promoteHook("marker"); err != nil {
		return err
	}
	return finishPromotion(dir, n, certPath, keyPath)
}

// finishPromotion copies the additional pair n over the main names and
// removes it and the marker (promote's steps after the marker).
func finishPromotion(dir string, n int, certPath, keyPath string) error {
	base := filepath.Join(dir, fmt.Sprintf(selfSignedExtra, n))
	for _, step := range []struct{ from, to, name string }{{base + ".key", keyPath, "key"}, {base + ".crt", certPath, "cert"}} {
		data, err := os.ReadFile(step.from)
		if err != nil {
			return fmt.Errorf("tlsacme: promote: %w", err)
		}
		if err := acmecert.WriteFile(step.to, data); err != nil {
			return err
		}
		if err := syncDir(dir); err != nil {
			return err
		}
		if err := promoteHook(step.name); err != nil {
			return err
		}
	}
	return removePromoted(dir, n)
}

// removePromoted removes the promoted additional pair n, then the marker.
func removePromoted(dir string, n int) error {
	base := filepath.Join(dir, fmt.Sprintf(selfSignedExtra, n))
	for _, p := range []string{base + ".crt", base + ".key"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("tlsacme: promote: %w", err)
		}
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := promoteHook("removed"); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, promoteMarker)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("tlsacme: promote: %w", err)
	}
	return syncDir(dir)
}

// recoverPromotion completes a promotion a crash interrupted: with the
// additional pair still complete it is copied again (idempotent), else the
// main pair is already complete and only the leftovers are removed.
func recoverPromotion(dir, certPath, keyPath string) error {
	data, err := os.ReadFile(filepath.Join(dir, promoteMarker)) //nolint:gosec // the marker of the configured private directory
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("tlsacme: promote: %w", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || n < 2 {
		return fmt.Errorf("tlsacme: promote: malformed marker %s", promoteMarker)
	}
	base := filepath.Join(dir, fmt.Sprintf(selfSignedExtra, n))
	if !absent(base+".crt") && !absent(base+".key") {
		return finishPromotion(dir, n, certPath, keyPath)
	}
	return removePromoted(dir, n)
}

// absent reports whether path does not exist.
func absent(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// selfSignedPair is one self-signed certificate; n is 1 for the main pair
// and the file number of an additional one. cert is nil in a read-only
// inventory (readInventory).
type selfSignedPair struct {
	cert *tls.Certificate
	leaf *x509.Certificate
	fp   string
	n    int
}

func newPair(cert *tls.Certificate, n int) (selfSignedPair, error) {
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return selfSignedPair{}, fmt.Errorf("tlsacme: self-signed certificate: %w", err)
	}
	return selfSignedPair{cert: cert, leaf: leaf, fp: Fingerprint(cert.Certificate[0]), n: n}, nil
}

func (p selfSignedPair) covers(host string) bool { return p.leaf.VerifyHostname(host) == nil }

// selfSignedSet is the main pair (pairs[0]) and the additional pairs in
// creation order; it does not change after New.
type selfSignedSet struct{ pairs []selfSignedPair }

// missing lists the hosts no pair covers.
func (s selfSignedSet) missing(hosts []string) []string {
	var out []string
	for _, h := range hosts {
		if !slices.ContainsFunc(s.pairs, func(p selfSignedPair) bool { return p.covers(h) }) {
			out = append(out, h)
		}
	}
	return out
}

// choose is the one choice of the self-signed certificate for a handshake
// naming host (GetCertificate, SelfSignedFingerprintFor and
// SelfSignedFingerprintForHost all use it; TASK-0323): no name or an IP
// address gets the main pair (whatever local address the connection has,
// so a DNAT setup cannot switch it); a DNS name gets the oldest pair valid
// for it, else the main pair.
func (s selfSignedSet) choose(host string) selfSignedPair {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if name == "" || parseIP(strings.Trim(name, "[]")) != nil {
		return s.pairs[0]
	}
	for _, p := range s.pairs {
		if p.covers(name) {
			return p
		}
	}
	return s.pairs[0]
}

// readInventory reads the certificates of dir without their keys, the main
// one (n 1) first when it exists, without creating, moving or locking
// anything; an unreadable file is an error.
func readInventory(dir string) (selfSignedSet, error) {
	nums, err := extraNumbers(dir)
	if err != nil {
		return selfSignedSet{}, err
	}
	if !absent(filepath.Join(dir, selfSignedCert)) {
		nums = append([]int{1}, nums...)
	}
	var set selfSignedSet
	for _, n := range nums {
		name := selfSignedCert
		if n > 1 {
			name = fmt.Sprintf(selfSignedExtra, n) + ".crt"
		}
		data, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // a certificate file of the configured directory, name matched above
		if err != nil {
			return selfSignedSet{}, fmt.Errorf("tlsacme: %w", err)
		}
		block, _ := pem.Decode(data)
		if block == nil || block.Type != "CERTIFICATE" {
			return selfSignedSet{}, fmt.Errorf("tlsacme: %s: malformed certificate", name)
		}
		leaf, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return selfSignedSet{}, fmt.Errorf("tlsacme: %s: %w", name, err)
		}
		set.pairs = append(set.pairs, selfSignedPair{leaf: leaf, fp: Fingerprint(block.Bytes), n: n})
	}
	return set, nil
}

// SelfSignedInfo describes one self-signed certificate of the directory
// (`halvo doctor`, TASK-0323).
type SelfSignedInfo struct {
	// File is the certificate's file name (self-signed.crt first).
	File        string
	Hosts       []string
	Fingerprint string
	NotAfter    time.Time
}

// SelfSignedCertificates lists the self-signed certificates in dir, the
// main one first, without creating or moving any; an unreadable file is an
// error. None exist: an empty list.
func SelfSignedCertificates(dir string) ([]SelfSignedInfo, error) {
	set, err := readInventory(dir)
	if err != nil {
		return nil, err
	}
	out := make([]SelfSignedInfo, 0, len(set.pairs))
	for _, p := range set.pairs {
		file := selfSignedCert
		if p.n > 1 {
			file = fmt.Sprintf(selfSignedExtra, p.n) + ".crt"
		}
		hosts := slices.Clone(p.leaf.DNSNames)
		for _, ip := range p.leaf.IPAddresses {
			hosts = append(hosts, ip.String())
		}
		out = append(out, SelfSignedInfo{File: file, Hosts: hosts, Fingerprint: p.fp, NotAfter: p.leaf.NotAfter})
	}
	return out, nil
}

// normalizeHosts lower-cases hosts, strips IPv6 brackets and drops empty
// names, localhost (always included) and duplicates.
func normalizeHosts(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(h, "["), "]"), "."))
		if h == "" || h == "localhost" || slices.Contains(out, h) {
			continue
		}
		out = append(out, h)
	}
	return out
}

// createdHere reports whether leaf is a self-signed certificate of this
// package (its subject and issuer, and a signature by its own key).
func createdHere(leaf *x509.Certificate) bool {
	return leaf.Subject.CommonName == selfSignedCN && bytes.Equal(leaf.RawSubject, leaf.RawIssuer) &&
		leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) == nil // not CheckSignatureFrom: the leaf is no CA
}

// createSelfSigned writes a new pair for localhost and hosts (see
// loadOrCreateSelfSigned for the write order).
func createSelfSigned(dir, certPath, keyPath string, hosts []string, now time.Time) (*tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, "", err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: selfSignedCN},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(SelfSignedValidity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	for _, h := range hosts {
		if ip := parseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, "", err
	}
	if err := acmecert.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})); err != nil {
		return nil, "", err
	}
	if err := acmecert.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		return nil, "", err
	}
	if err := syncDir(dir); err != nil {
		return nil, "", err
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, "", err
	}
	return &cert, Fingerprint(der), nil
}

// syncDir makes the renames in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the private certificate directory
	if err != nil {
		return fmt.Errorf("tlsacme: %w", err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("tlsacme: %w", err)
	}
	return nil
}

func parseIP(s string) net.IP { return net.ParseIP(s) }
