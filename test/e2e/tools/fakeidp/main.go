// Command fakeidp is the OpenID Connect provider of the SPEC-0009 E2E flows
// (AC-16, TASK-0089).
//
// It serves the authorization code flow with PKCE over HTTPS on loopback,
// with a certificate from a CA it creates per run (SPEC-0009 D78: the panel
// reaches it only through an identity provider with allow_private_network
// and that CA as ca_pem). Standard library only.
//
//	fakeidp -listen 127.0.0.1:0 -client-id <id> -ca-out <path> [-redirect-prefix <url prefix>]
//
// With -redirect-prefix, /authorize refuses every redirect_uri that does not
// start with it (a real provider accepts only the registered URI; the panel's
// callback carries the provider ID, which is known only after creation).
//
// The client secret is the first line of stdin, never argv or the
// environment. Once listening, the command writes the CA certificate (PEM)
// to -ca-out and prints one line "ready <issuer>" on stdout; nothing else is
// printed there. stderr gets one line per request: method, path, status and
// the refusal reason, never a query, a body, a code or a token (S-13).
//
// Endpoints (issuer = https://<listen address>):
//
//	GET  /.well-known/openid-configuration  discovery
//	GET  /jwks                              the RS256 signing key
//	GET  /authorize                         issues a code; the end user is the
//	                                        X-Fakeidp-Subject, X-Fakeidp-Email and
//	                                        X-Fakeidp-Email-Verified headers, so only
//	                                        the harness can log in (a browser that
//	                                        follows the redirect gets 403)
//	POST /token                             code → access token and ID token
//	                                        (single use, PKCE S256, client secret
//	                                        by Basic or form)
//	GET  /userinfo                          the access token's subject and email
//	GET  /e2e/stats                         request and refusal counters (JSON)
//
// It also plays Facebook, X and Bitbucket Cloud (social.go), whose adapters
// have fixed endpoints: only a Go test of the panel can point them here.
//
// Exit codes: 0 after SIGINT/SIGTERM, 1 usage or startup error.
package main

import (
	"bufio"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// codeTTL bounds a code between /authorize and /token.
	codeTTL = 60 * time.Second
	// tokenTTL is the lifetime of access and ID tokens.
	tokenTTL = 5 * time.Minute
	// maxSecret bounds the client secret on stdin.
	maxSecret = 1024
	// keyID names the one signing key in the JWKS and the JWT header.
	keyID = "fakeidp-1"
)

// The end user of one /authorize request (set by the harness).
const (
	headerSubject       = "X-Fakeidp-Subject"
	headerEmail         = "X-Fakeidp-Email"
	headerEmailVerified = "X-Fakeidp-Email-Verified"
)

var (
	subjectPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// A PKCE verifier (RFC 7636 § 4.1) and a state or nonce of the panel.
	verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
	opaquePattern   = regexp.MustCompile(`^[ -~]{16,512}$`)
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fakeidp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "127.0.0.1:0", "loopback host:port to listen on")
	clientID := fs.String("client-id", "", "the one OAuth client ID")
	caOut := fs.String("ca-out", "", "path the CA certificate (PEM) is written to")
	redirectPrefix := fs.String("redirect-prefix", "", "redirect_uri must start with this (optional)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *clientID == "" || *caOut == "" || fs.NArg() != 0 || !loopbackListen(*listen) {
		_, _ = fmt.Fprintln(stderr, "usage: fakeidp -listen 127.0.0.1:PORT -client-id ID -ca-out PATH [-redirect-prefix URL] (client secret on stdin)")
		return 1
	}
	secret, err := readSecret(stdin)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *listen)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "listen: %v\n", err)
		return 1
	}
	issuer := "https://" + ln.Addr().String()
	ca, leaf, err := newCertificates(ln.Addr().(*net.TCPAddr).IP)
	if err != nil {
		_ = ln.Close()
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if err := os.WriteFile(*caOut, ca, 0o600); err != nil {
		_ = ln.Close()
		_, _ = fmt.Fprintf(stderr, "write the CA: %v\n", err)
		return 1
	}
	p, err := newProvider(issuer, *clientID, secret, slog.New(slog.NewTextHandler(stderr, nil)))
	if err == nil {
		p.redirectPrefix = *redirectPrefix
	}
	if err != nil {
		_ = ln.Close()
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	srv := &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{leaf}, MinVersion: tls.VersionTLS12},
		ErrorLog:          nil,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ServeTLS(ln, "", "") }()
	_, _ = fmt.Fprintf(stdout, "ready %s\n", issuer)
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		return 0
	case err := <-errc:
		_, _ = fmt.Fprintf(stderr, "serve: %v\n", err)
		return 1
	}
}

func loopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// readSecret reads the client secret from the first line of stdin.
func readSecret(stdin io.Reader) (string, error) {
	line, err := bufio.NewReaderSize(stdin, maxSecret+2).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the client secret from stdin: %w", err)
	}
	s := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if s == "" || len(s) > maxSecret {
		return "", errors.New("stdin must start with the client secret (1 to 1024 bytes) on one line")
	}
	return s, nil
}

// newCertificates creates a CA (returned as PEM) and a server certificate
// for ip, 127.0.0.1, ::1 and localhost, signed by it. Both keys stay in
// memory; the CA key is discarded once the leaf is signed.
func newCertificates(ip net.IP) ([]byte, tls.Certificate, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Halvo E2E fake IdP CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	if ip != nil && !ip.Equal(ips[0]) && !ip.Equal(ips[1]) {
		ips = append(ips, ip)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		DNSNames:     []string{"localhost"},
		IPAddresses:  ips,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	pemCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	return pemCA, tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}, nil
}

// user is the end user of one authorization.
type user struct {
	Subject       string
	Email         string
	EmailVerified bool
	// Name is set for the providers of social.go only.
	Name string
}

// grant is one issued code. kind is the provider of social.go that issued it
// ("" for OpenID Connect).
type grant struct {
	user
	kind, redirectURI, nonce, challenge string
	expires                             time.Time
}

// Stats are the counters of GET /e2e/stats: requests per endpoint and
// refusals per reason.
type Stats struct {
	Requests map[string]int `json:"requests"`
	Refused  map[string]int `json:"refused"`
	// Tokens counts the codes exchanged with a valid PKCE verifier.
	Tokens int `json:"tokens"`
}

type provider struct {
	issuer, clientID, clientSecret string
	// redirectPrefix, when set, is required at the start of every redirect_uri.
	redirectPrefix string
	key            *rsa.PrivateKey
	log            *slog.Logger
	now            func() time.Time
	mux            *http.ServeMux

	mu     sync.Mutex
	codes  map[string]grant
	access map[string]user
	stats  Stats
}

func newProvider(issuer, clientID, clientSecret string, log *slog.Logger) (*provider, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	p := &provider{
		issuer: issuer, clientID: clientID, clientSecret: clientSecret, key: key, log: log, now: time.Now,
		codes: map[string]grant{}, access: map[string]user{},
		stats: Stats{Requests: map[string]int{}, Refused: map[string]int{}},
	}
	p.mux = http.NewServeMux()
	p.mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	p.mux.HandleFunc("GET /jwks", p.jwks)
	p.mux.HandleFunc("GET /authorize", p.authorize)
	p.mux.HandleFunc("POST /token", p.token)
	p.mux.HandleFunc("GET /userinfo", p.userinfo)
	p.mux.HandleFunc("GET /e2e/stats", p.statsHandler)
	p.socialRoutes()
	return p, nil
}

// ServeHTTP logs method, path and status only (never the query or a body).
func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	p.mux.ServeHTTP(rec, r)
	p.log.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status)
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (p *provider) count(endpoint string) {
	p.mu.Lock()
	p.stats.Requests[endpoint]++
	p.mu.Unlock()
}

// refuse answers an OAuth error and counts the reason.
func (p *provider) refuse(w http.ResponseWriter, status int, oauthError, reason string) {
	p.mu.Lock()
	p.stats.Refused[reason]++
	p.mu.Unlock()
	p.log.Warn("refused", "reason", reason)
	writeJSON(w, status, map[string]string{"error": oauthError, "error_description": reason})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (p *provider) discovery(w http.ResponseWriter, _ *http.Request) {
	p.count("discovery")
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                p.issuer,
		"authorization_endpoint":                p.issuer + "/authorize",
		"token_endpoint":                        p.issuer + "/token",
		"userinfo_endpoint":                     p.issuer + "/userinfo",
		"jwks_uri":                              p.issuer + "/jwks",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"grant_types_supported":                 []string{"authorization_code"},
		"scopes_supported":                      []string{"openid", "email", "profile"},
		"claims_supported":                      []string{"sub", "email", "email_verified"},
	})
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (p *provider) jwks(w http.ResponseWriter, _ *http.Request) {
	p.count("jwks")
	pub := p.key.PublicKey
	writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": keyID,
		"n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes()),
	}}})
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b64(b)
}

func (p *provider) authorize(w http.ResponseWriter, r *http.Request) {
	p.count("authorize")
	q := r.URL.Query()
	switch {
	case q.Get("response_type") != "code":
		p.refuse(w, http.StatusBadRequest, "unsupported_response_type", "response_type")
		return
	case q.Get("client_id") != p.clientID:
		p.refuse(w, http.StatusBadRequest, "unauthorized_client", "client_id")
		return
	case !hasScope(q.Get("scope"), "openid"):
		p.refuse(w, http.StatusBadRequest, "invalid_scope", "scope")
		return
	case !opaquePattern.MatchString(q.Get("state")):
		p.refuse(w, http.StatusBadRequest, "invalid_request", "state")
		return
	case !opaquePattern.MatchString(q.Get("nonce")):
		p.refuse(w, http.StatusBadRequest, "invalid_request", "nonce")
		return
	case q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43:
		p.refuse(w, http.StatusBadRequest, "invalid_request", "pkce")
		return
	}
	redirect, ok := p.redirectURI(q.Get("redirect_uri"))
	if !ok {
		p.refuse(w, http.StatusBadRequest, "invalid_request", "redirect_uri")
		return
	}
	u, ok := endUser(r.Header)
	if !ok {
		// A browser following the redirect has no harness headers.
		p.refuse(w, http.StatusForbidden, "access_denied", "no_end_user")
		return
	}
	code := randomToken()
	p.mu.Lock()
	p.codes[code] = grant{user: u, redirectURI: redirect, nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), expires: p.now().Add(codeTTL)}
	p.mu.Unlock()
	back := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {p.issuer}}
	w.Header().Set("Location", redirect+"?"+back.Encode())
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusFound)
}

// redirectURI checks the redirect_uri of an authorization.
func (p *provider) redirectURI(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" ||
		!strings.HasPrefix(u.String(), p.redirectPrefix) {
		return "", false
	}
	return u.String(), true
}

func hasScope(scope, want string) bool {
	return slices.Contains(strings.Fields(scope), want)
}

func endUser(h http.Header) (user, bool) {
	sub, email := h.Get(headerSubject), h.Get(headerEmail)
	verified := h.Get(headerEmailVerified)
	if !subjectPattern.MatchString(sub) || len(email) > 254 || !strings.Contains(email, "@") || (verified != "true" && verified != "false") {
		return user{}, false
	}
	return user{Subject: sub, Email: email, EmailVerified: verified == "true"}, true
}

// clientAuthenticated checks client_secret_basic or client_secret_post.
func (p *provider) clientAuthenticated(r *http.Request) bool {
	id, secret, basic := r.BasicAuth()
	if basic {
		// RFC 6749 § 2.3.1: both are form-urlencoded inside Basic.
		var err1, err2 error
		id, err1 = url.QueryUnescape(id)
		secret, err2 = url.QueryUnescape(secret)
		if err1 != nil || err2 != nil {
			return false
		}
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	return subtle.ConstantTimeCompare([]byte(id), []byte(p.clientID)) == 1 &&
		subtle.ConstantTimeCompare([]byte(secret), []byte(p.clientSecret)) == 1
}

func (p *provider) token(w http.ResponseWriter, r *http.Request) {
	p.count("token")
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		p.refuse(w, http.StatusBadRequest, "invalid_request", "form")
		return
	}
	if !p.clientAuthenticated(r) {
		p.refuse(w, http.StatusUnauthorized, "invalid_client", "client_auth")
		return
	}
	if r.PostForm.Get("grant_type") != "authorization_code" {
		p.refuse(w, http.StatusBadRequest, "unsupported_grant_type", "grant_type")
		return
	}
	code := r.PostForm.Get("code")
	p.mu.Lock()
	g, ok := p.codes[code]
	delete(p.codes, code) // single use, also when the rest fails
	p.mu.Unlock()
	if !ok || g.kind != "" || p.now().After(g.expires) {
		p.refuse(w, http.StatusBadRequest, "invalid_grant", "code")
		return
	}
	if r.PostForm.Get("redirect_uri") != g.redirectURI {
		p.refuse(w, http.StatusBadRequest, "invalid_grant", "redirect_uri")
		return
	}
	verifier := r.PostForm.Get("code_verifier")
	sum := sha256.Sum256([]byte(verifier))
	if !verifierPattern.MatchString(verifier) || subtle.ConstantTimeCompare([]byte(b64(sum[:])), []byte(g.challenge)) != 1 {
		p.refuse(w, http.StatusBadRequest, "invalid_grant", "pkce_verifier")
		return
	}
	idToken, err := p.signIDToken(g)
	if err != nil {
		p.refuse(w, http.StatusInternalServerError, "server_error", "sign")
		return
	}
	access := randomToken()
	p.mu.Lock()
	p.access[access] = g.user
	p.stats.Tokens++
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": int(tokenTTL.Seconds()), "id_token": idToken, "scope": "openid email",
	})
}

// signIDToken is a compact RS256 JWT (RFC 7515, 7519) with the OIDC claims.
func (p *provider) signIDToken(g grant) (string, error) {
	now := p.now()
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": keyID})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{
		"iss": p.issuer, "sub": g.Subject, "aud": p.clientID, "azp": p.clientID,
		"iat": now.Unix(), "exp": now.Add(tokenTTL).Unix(), "nonce": g.nonce,
		"email": g.Email, "email_verified": g.EmailVerified,
	})
	if err != nil {
		return "", err
	}
	signing := b64(header) + "." + b64(claims)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signing + "." + b64(sig), nil
}

func (p *provider) userinfo(w http.ResponseWriter, r *http.Request) {
	p.count("userinfo")
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	p.mu.Lock()
	u, found := p.access[token]
	p.mu.Unlock()
	if !ok || !found {
		p.refuse(w, http.StatusUnauthorized, "invalid_token", "access_token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sub": u.Subject, "email": u.Email, "email_verified": u.EmailVerified})
}

func (p *provider) statsHandler(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	writeJSON(w, http.StatusOK, p.stats)
}
