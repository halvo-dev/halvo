// Package acmecert is the ACME core the panel (internal/panel/tlsacme,
// SPEC-0012 D21) and the daemon's data path (SPEC-0012 D52) share: one
// certificate for exactly one domain from an ACME CA (RFC 8555,
// golang.org/x/crypto/acme), validated by the challenge types the caller
// allows, cached in a 0700 directory.
//
// Only the domain passed to Obtain is ever ordered (D38(12)), and challenge
// responses exist only while that domain is being ordered. The caller
// decides when to order (never from a TLS handshake) and serves the
// challenge certificate (ALPNCertificate) and HTTP-01 responses
// (HTTP01Response) on its own listeners. A caller without a plain HTTP
// listener sets Config.HTTPListen: the issuer then answers HTTP-01 itself,
// on a listener that exists only during an order (SPEC-0017 D12).
//
// golang.org/x/crypto/acme is used directly instead of its autocert package:
// autocert imports golang.org/x/net/idna, which is not a dependency of this
// module (TASK-0116 Results).
package acmecert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	"golang.org/x/crypto/acme"
)

// LetsEncrypt is the default ACME directory.
const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// Challenge types.
const (
	TLSALPN01 = "tls-alpn-01"
	HTTP01    = "http-01"
)

const accountKeyFile = "account.key"

// Config configures an Issuer.
type Config struct {
	// CacheDir holds the ACME account key and certificates (created 0700).
	CacheDir string
	// DirectoryURL is the ACME directory; "" is Let's Encrypt.
	DirectoryURL string
	// HTTPClient sends the ACME requests (a safehttp public client in
	// production, a client trusting the test CA in tests).
	HTTPClient *http.Client
	// Email is the optional ACME account contact.
	Email string
	// UserAgent identifies the ACME client.
	UserAgent string
	// Challenges are the challenge types tried in order, each with a fresh
	// order (as autocert does); empty is TLS-ALPN-01 only.
	Challenges []string
	// HTTPListen is the TCP address on which the issuer itself answers
	// HTTP-01 while an order is pending; "" leaves the answers to the
	// caller's listener (HTTP01Response). It needs HTTP01 in Challenges.
	HTTPListen string
	// Listen opens HTTPListen (nil: the net package; tests replace it).
	Listen func(ctx context.Context, network, address string) (net.Listener, error)
	// Now is the clock (nil: time.Now).
	Now func() time.Time
}

// Issuer orders and caches certificates.
type Issuer struct {
	client     *acme.Client
	cacheDir   string
	email      string
	now        func() time.Time
	challenges []string
	httpListen string
	listen     func(ctx context.Context, network, address string) (net.Listener, error)

	obtain chan struct{} // one order at a time; waiting honors the context

	challengeMu sync.RWMutex
	alpn        map[string]*tls.Certificate // domain -> TLS-ALPN-01 certificate
	http01      map[string]string           // path -> key authorization
}

// New creates the cache directory and prepares the client; it contacts no
// CA.
func New(cfg Config) (*Issuer, error) {
	if cfg.CacheDir == "" {
		return nil, errors.New("acmecert: no cache directory")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.DirectoryURL == "" {
		cfg.DirectoryURL = LetsEncrypt
	}
	if len(cfg.Challenges) == 0 {
		cfg.Challenges = []string{TLSALPN01}
	}
	for _, c := range cfg.Challenges {
		if c != TLSALPN01 && c != HTTP01 {
			return nil, fmt.Errorf("acmecert: challenge type %q", c)
		}
	}
	if cfg.HTTPListen != "" && !slices.Contains(cfg.Challenges, HTTP01) {
		return nil, errors.New("acmecert: an HTTP-01 listener without the HTTP-01 challenge")
	}
	if cfg.Listen == nil {
		cfg.Listen = listenTCP
	}
	if err := PrivateDir(cfg.CacheDir); err != nil {
		return nil, err
	}
	return &Issuer{
		client:   &acme.Client{DirectoryURL: cfg.DirectoryURL, HTTPClient: cfg.HTTPClient, UserAgent: cfg.UserAgent},
		cacheDir: cfg.CacheDir, email: cfg.Email, now: cfg.Now, challenges: slices.Clone(cfg.Challenges),
		httpListen: cfg.HTTPListen, listen: cfg.Listen,
		obtain: make(chan struct{}, 1),
		alpn:   map[string]*tls.Certificate{}, http01: map[string]string{},
	}, nil
}

// PrivateDir creates dir (and missing parents) and sets it to 0700.
func PrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("acmecert: directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a private directory: 0700 is the tightest usable mode
		return fmt.Errorf("acmecert: directory: %w", err)
	}
	return nil
}

// CertPaths returns the cached certificate and key files of domain.
func (i *Issuer) CertPaths(domain string) (string, string) {
	return filepath.Join(i.cacheDir, domain+".crt"), filepath.Join(i.cacheDir, domain+".key")
}

// LoadCached loads the cached certificate of domain; it fails when there is
// none or it is not valid for domain or has expired.
func (i *Issuer) LoadCached(domain string) (*tls.Certificate, *x509.Certificate, error) {
	if domain == "" {
		return nil, nil, nil
	}
	c, k := i.CertPaths(domain)
	cert, err := tls.LoadX509KeyPair(c, k)
	if err != nil {
		return nil, nil, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || leaf.VerifyHostname(domain) != nil || !i.now().Before(leaf.NotAfter) {
		return nil, nil, errors.New("acmecert: cached certificate unusable")
	}
	cert.Leaf = leaf
	return &cert, leaf, nil
}

func (i *Issuer) accountKey() (*ecdsa.PrivateKey, error) {
	path := filepath.Join(i.cacheDir, accountKeyFile)
	if data, err := os.ReadFile(path); err == nil { //nolint:gosec // the account key in the private cache directory
		block, _ := pem.Decode(data)
		if block == nil {
			return nil, errors.New("acmecert: malformed account key")
		}
		return x509.ParseECPrivateKey(block.Bytes)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})); err != nil {
		return nil, err
	}
	return key, nil
}

// Obtain orders a certificate of domain now, caches it and returns it. One
// order runs at a time; a second call waits for the first or its context.
// With HTTPListen the listener is opened first, so an address in use fails
// with a *ListenError before the CA is asked, and closed as soon as the CA
// has validated the domain or the order ends in any other way.
func (i *Issuer) Obtain(ctx context.Context, domain string) (*tls.Certificate, *x509.Certificate, error) {
	select {
	case i.obtain <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("acmecert: another order is running: %w", ctx.Err())
	}
	defer func() { <-i.obtain }()
	if i.httpListen != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, HTTP01Window)
		defer cancel()
	}
	closeHTTP01, err := i.openHTTP01(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer closeHTTP01()
	if i.client.Key == nil {
		key, err := i.accountKey()
		if err != nil {
			return nil, nil, err
		}
		i.client.Key = key
		acct := &acme.Account{}
		if i.email != "" {
			acct.Contact = []string{"mailto:" + i.email}
		}
		if _, err := i.client.Register(ctx, acct, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
			i.client.Key = nil
			return nil, nil, fmt.Errorf("acmecert: register: %w", err)
		}
	}
	order, err := i.authorize(ctx, domain)
	if err != nil {
		return nil, nil, fmt.Errorf("acmecert: authorize: %w", err)
	}
	closeHTTP01()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{domain}}, key)
	if err != nil {
		return nil, nil, err
	}
	chain, _, err := i.client.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		return nil, nil, fmt.Errorf("acmecert: finalize: %w", err)
	}
	if len(chain) == 0 {
		return nil, nil, errors.New("acmecert: empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(chain[0])
	if err != nil || leaf.VerifyHostname(domain) != nil || !i.now().Before(leaf.NotAfter) {
		return nil, nil, errors.New("acmecert: the CA returned an unusable certificate")
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	var certPEM []byte
	for _, der := range chain {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	cp, kp := i.CertPaths(domain)
	if err := WriteFile(kp, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})); err != nil {
		return nil, nil, err
	}
	if err := WriteFile(cp, certPEM); err != nil {
		return nil, nil, err
	}
	return &tls.Certificate{Certificate: chain, PrivateKey: key, Leaf: leaf}, leaf, nil
}

// authorize satisfies every authorization of a new order, trying the
// configured challenge types in order, each with a fresh order.
func (i *Issuer) authorize(ctx context.Context, domain string) (*acme.Order, error) {
	var lastErr error
	for _, typ := range i.challenges {
		o, err := i.client.AuthorizeOrder(ctx, acme.DomainIDs(domain))
		if err != nil {
			return nil, err
		}
		if o.Status == acme.StatusReady {
			return o, nil
		}
		if o.Status != acme.StatusPending {
			return nil, fmt.Errorf("order status %q", o.Status)
		}
		if lastErr = i.satisfy(ctx, o, typ, domain); lastErr != nil {
			continue
		}
		if o, err = i.client.WaitOrder(ctx, o.URI); err != nil {
			lastErr = err
			continue
		}
		return o, nil
	}
	return nil, lastErr
}

func (i *Issuer) satisfy(ctx context.Context, o *acme.Order, typ, domain string) error {
	for _, zurl := range o.AuthzURLs {
		z, err := i.client.GetAuthorization(ctx, zurl)
		if err != nil {
			return err
		}
		if z.Status != acme.StatusPending {
			continue
		}
		if z.Identifier.Value != domain {
			return fmt.Errorf("authorization for %q", z.Identifier.Value)
		}
		n := slices.IndexFunc(z.Challenges, func(c *acme.Challenge) bool { return c.Type == typ })
		if n < 0 {
			return fmt.Errorf("no %s challenge", typ)
		}
		chal := z.Challenges[n]
		cleanup, err := i.fulfill(chal, domain)
		if err != nil {
			return err
		}
		_, err = i.client.Accept(ctx, chal)
		if err == nil {
			_, err = i.client.WaitAuthorization(ctx, z.URI)
		}
		cleanup()
		if err != nil {
			return err
		}
	}
	return nil
}

func (i *Issuer) fulfill(chal *acme.Challenge, domain string) (func(), error) {
	i.challengeMu.Lock()
	defer i.challengeMu.Unlock()
	switch chal.Type {
	case TLSALPN01:
		cert, err := i.client.TLSALPN01ChallengeCert(chal.Token, domain)
		if err != nil {
			return nil, err
		}
		i.alpn[domain] = &cert
		return func() {
			i.challengeMu.Lock()
			delete(i.alpn, domain)
			i.challengeMu.Unlock()
		}, nil
	case HTTP01:
		resp, err := i.client.HTTP01ChallengeResponse(chal.Token)
		if err != nil {
			return nil, err
		}
		path := i.client.HTTP01ChallengePath(chal.Token)
		i.http01[path] = resp
		return func() {
			i.challengeMu.Lock()
			delete(i.http01, path)
			i.challengeMu.Unlock()
		}, nil
	}
	return nil, fmt.Errorf("challenge type %q", chal.Type)
}

// ALPNCertificate returns the TLS-ALPN-01 challenge certificate of name
// while name is being ordered, else nil.
func (i *Issuer) ALPNCertificate(name string) *tls.Certificate {
	i.challengeMu.RLock()
	defer i.challengeMu.RUnlock()
	return i.alpn[name]
}

// HTTP01Response returns the key authorization for an HTTP-01 challenge
// path while it is pending.
func (i *Issuer) HTTP01Response(path string) (string, bool) {
	i.challengeMu.RLock()
	defer i.challengeMu.RUnlock()
	resp, ok := i.http01[path]
	return resp, ok
}

// ChallengeConfig is the GetConfigForClient hook of a TLS listener that
// answers TLS-ALPN-01: a handshake offering acme-tls/1 gets a configuration
// with just the challenge certificate of name (the normalized server name)
// and NextProtos acme-tls/1, so it negotiates acme-tls/1 even where the
// server replaces NextProtos (internal/shared/httpserver); without a
// pending challenge it fails with ErrNoChallenge. Any other handshake gets
// nil (the listener's own configuration).
func (i *Issuer) ChallengeConfig(hello *tls.ClientHelloInfo, name string) (*tls.Config, error) {
	if !IsChallengeHello(hello) {
		return nil, nil
	}
	cert := i.ALPNCertificate(name)
	if cert == nil {
		return nil, ErrNoChallenge
	}
	return &tls.Config{Certificates: []tls.Certificate{*cert}, NextProtos: []string{acme.ALPNProto}, MinVersion: tls.VersionTLS12}, nil
}

// ErrNoChallenge is returned for a TLS-ALPN-01 handshake without a pending
// challenge.
var ErrNoChallenge = errors.New("acmecert: no pending challenge for this name")

// IsChallengeHello reports whether hello offers the acme-tls/1 protocol.
func IsChallengeHello(hello *tls.ClientHelloInfo) bool {
	return slices.Contains(hello.SupportedProtos, acme.ALPNProto)
}

// WriteFile replaces path with data (0600) through internal/shared/atomicfile;
// before TASK-0231 the directory was not synced after the rename (GA-11).
func WriteFile(path string, data []byte) error {
	if err := atomicfile.WriteFile(path, data, atomicfile.Options{Perm: 0o600}); err != nil {
		return fmt.Errorf("acmecert: %w", err)
	}
	return nil
}
