package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testClientID     = "halvo-e2e"
	testClientSecret = "fakeidp-test-client-secret-0123456789" //nolint:gosec // a test fixture, not a credential
	testRedirect     = "http://localhost:8080/api/client/auth/oauth/idp_x/callback"
)

// lines collects what the command writes, line by line.
type lines struct {
	mu  sync.Mutex
	buf strings.Builder
	ch  chan string
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Write(p)
	for {
		line, rest, found := strings.Cut(l.buf.String(), "\n")
		if !found {
			break
		}
		l.ch <- line
		l.buf.Reset()
		l.buf.WriteString(rest)
	}
	return len(p), nil
}

type idp struct {
	issuer string
	client *http.Client
	stderr *strings.Builder
	mu     *sync.Mutex
}

// start runs the command in-process and returns its issuer and an HTTP
// client that trusts only the CA it wrote.
func start(t *testing.T, extra ...string) idp {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	out := &lines{ch: make(chan string, 4)}
	var mu sync.Mutex
	errOut := &strings.Builder{}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, append([]string{"-listen", "127.0.0.1:0", "-client-id", testClientID, "-ca-out", caPath}, extra...),
			strings.NewReader(testClientSecret+"\n"), out, lockedWriter{&mu, errOut})
	}()
	t.Cleanup(func() {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("fakeidp exit %d", code)
		}
	})
	var ready string
	select {
	case ready = <-out.ch:
	case code := <-done:
		t.Fatalf("fakeidp exited %d before ready: %s", code, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatal("no ready line")
	}
	issuer, ok := strings.CutPrefix(ready, "ready ")
	if !ok || !strings.HasPrefix(issuer, "https://127.0.0.1:") {
		t.Fatalf("ready line %q", ready)
	}
	pemCA, err := os.ReadFile(caPath) //nolint:gosec // test temp file
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemCA) {
		t.Fatal("the CA file holds no certificate")
	}
	client := &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       10 * time.Second,
	}
	return idp{issuer: issuer, client: client, stderr: errOut, mu: &mu}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (i idp) log() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.stderr.String()
}

func pkce() (verifier, challenge string) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func (i idp) authorize(t *testing.T, challenge string, headers map[string]string, change func(url.Values)) *http.Response {
	t.Helper()
	q := url.Values{
		"response_type": {"code"}, "client_id": {testClientID}, "redirect_uri": {testRedirect},
		"scope": {"openid email"}, "state": {"state-0123456789abcdef"}, "nonce": {"nonce-0123456789abcdef"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
	if change != nil {
		change(q)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, i.issuer+"/authorize?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := i.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

var alice = map[string]string{headerSubject: "alice-1", headerEmail: "alice@example.test", headerEmailVerified: "true"}

func (i idp) code(t *testing.T, challenge string) string {
	t.Helper()
	res := i.authorize(t, challenge, alice, nil)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("authorize = %d", res.StatusCode)
	}
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), testRedirect+"?") {
		t.Fatalf("Location %q", res.Header.Get("Location"))
	}
	if loc.Query().Get("state") != "state-0123456789abcdef" || loc.Query().Get("iss") != i.issuer {
		t.Fatalf("callback query %v", loc.Query())
	}
	return loc.Query().Get("code")
}

func (i idp) exchange(t *testing.T, form url.Values, basic bool) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, i.issuer+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basic {
		req.SetBasicAuth(url.QueryEscape(testClientID), url.QueryEscape(testClientSecret))
	}
	res, err := i.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	return res.StatusCode, body
}

func (i idp) getJSON(t *testing.T, path, bearer string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, i.issuer+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := i.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	return res.StatusCode, body
}

// verifyIDToken checks the RS256 signature against the JWKS and returns the claims.
func (i idp) verifyIDToken(t *testing.T, token string) map[string]any {
	t.Helper()
	_, jwks := i.getJSON(t, "/jwks", "")
	keys := jwks["keys"].([]any)
	k := keys[0].(map[string]any)
	n, _ := base64.RawURLEncoding.DecodeString(k["n"].(string))
	e, _ := base64.RawURLEncoding.DecodeString(k["e"].(string))
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("ID token has %d parts", len(parts))
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("ID token signature: %v", err)
	}
	var header map[string]any
	raw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	_ = json.Unmarshal(raw, &header)
	if header["alg"] != "RS256" || header["kid"] != k["kid"] {
		t.Fatalf("header %v", header)
	}
	var claims map[string]any
	raw, _ = base64.RawURLEncoding.DecodeString(parts[1])
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func TestDiscoveryNamesTheIssuerEndpoints(t *testing.T) {
	i := start(t)
	status, d := i.getJSON(t, "/.well-known/openid-configuration", "")
	if status != http.StatusOK || d["issuer"] != i.issuer || d["token_endpoint"] != i.issuer+"/token" || d["jwks_uri"] != i.issuer+"/jwks" {
		t.Fatalf("discovery = %d %v", status, d)
	}
	if algs := d["id_token_signing_alg_values_supported"].([]any); len(algs) != 1 || algs[0] != "RS256" {
		t.Fatalf("algs %v", algs)
	}
}

func TestCodeFlowWithPKCE(t *testing.T) {
	i := start(t)
	verifier, challenge := pkce()
	code := i.code(t, challenge)
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {testRedirect}, "code_verifier": {verifier}}
	status, tok := i.exchange(t, form, true)
	if status != http.StatusOK || tok["token_type"] != "Bearer" {
		t.Fatalf("token = %d %v", status, tok)
	}
	claims := i.verifyIDToken(t, tok["id_token"].(string))
	for k, want := range map[string]any{"iss": i.issuer, "sub": "alice-1", "aud": testClientID, "azp": testClientID, "nonce": "nonce-0123456789abcdef", "email": "alice@example.test", "email_verified": true} {
		if claims[k] != want {
			t.Errorf("claim %s = %v, want %v", k, claims[k], want)
		}
	}
	if exp, iat := claims["exp"].(float64), claims["iat"].(float64); exp-iat != tokenTTL.Seconds() {
		t.Errorf("exp − iat = %v", exp-iat)
	}
	status, info := i.getJSON(t, "/userinfo", tok["access_token"].(string))
	if status != http.StatusOK || info["sub"] != "alice-1" || info["email_verified"] != true {
		t.Fatalf("userinfo = %d %v", status, info)
	}
	// A code is single use.
	if status, body := i.exchange(t, form, true); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("second exchange = %d %v", status, body)
	}
	// client_secret_post works as well.
	verifier, challenge = pkce()
	form = url.Values{"grant_type": {"authorization_code"}, "code": {i.code(t, challenge)}, "redirect_uri": {testRedirect},
		"code_verifier": {verifier}, "client_id": {testClientID}, "client_secret": {testClientSecret}}
	if status, _ := i.exchange(t, form, false); status != http.StatusOK {
		t.Fatalf("client_secret_post = %d", status)
	}
	_, stats := i.getJSON(t, "/e2e/stats", "")
	if stats["tokens"] != float64(2) {
		t.Fatalf("stats %v", stats)
	}
}

func TestTokenRefusals(t *testing.T) {
	i := start(t)
	for name, tc := range map[string]struct {
		change func(url.Values)
		basic  bool
		status int
		reason string
	}{
		"wrong verifier":     {func(f url.Values) { f.Set("code_verifier", strings.Repeat("a", 43)) }, true, http.StatusBadRequest, "pkce_verifier"},
		"missing verifier":   {func(f url.Values) { f.Del("code_verifier") }, true, http.StatusBadRequest, "pkce_verifier"},
		"other redirect_uri": {func(f url.Values) { f.Set("redirect_uri", testRedirect+"x") }, true, http.StatusBadRequest, "redirect_uri"},
		"no client auth":     {nil, false, http.StatusUnauthorized, "client_auth"},
		"wrong secret":       {func(f url.Values) { f.Set("client_id", testClientID); f.Set("client_secret", "nope") }, false, http.StatusUnauthorized, "client_auth"},
		"unknown code":       {func(f url.Values) { f.Set("code", "nope") }, true, http.StatusBadRequest, "code"},
	} {
		t.Run(name, func(t *testing.T) {
			verifier, challenge := pkce()
			form := url.Values{"grant_type": {"authorization_code"}, "code": {i.code(t, challenge)}, "redirect_uri": {testRedirect}, "code_verifier": {verifier}}
			if tc.change != nil {
				tc.change(form)
			}
			status, body := i.exchange(t, form, tc.basic)
			if status != tc.status || body["error_description"] != tc.reason {
				t.Fatalf("= %d %v, want %d %s", status, body, tc.status, tc.reason)
			}
		})
	}
}

func TestAuthorizeRefusals(t *testing.T) {
	i := start(t)
	_, challenge := pkce()
	for name, tc := range map[string]struct {
		headers map[string]string
		change  func(url.Values)
		status  int
	}{
		"browser without end user": {nil, nil, http.StatusForbidden},
		"no PKCE":                  {alice, func(q url.Values) { q.Del("code_challenge") }, http.StatusBadRequest},
		"plain PKCE":               {alice, func(q url.Values) { q.Set("code_challenge_method", "plain") }, http.StatusBadRequest},
		"no nonce":                 {alice, func(q url.Values) { q.Del("nonce") }, http.StatusBadRequest},
		"no state":                 {alice, func(q url.Values) { q.Del("state") }, http.StatusBadRequest},
		"other client":             {alice, func(q url.Values) { q.Set("client_id", "other") }, http.StatusBadRequest},
		"no openid scope":          {alice, func(q url.Values) { q.Set("scope", "email") }, http.StatusBadRequest},
		"redirect with query":      {alice, func(q url.Values) { q.Set("redirect_uri", testRedirect+"?x=1") }, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			res := i.authorize(t, challenge, tc.headers, tc.change)
			_ = res.Body.Close()
			if res.StatusCode != tc.status || res.Header.Get("Location") != "" {
				t.Fatalf("= %d (Location %q), want %d", res.StatusCode, res.Header.Get("Location"), tc.status)
			}
		})
	}
	if status, _ := i.getJSON(t, "/userinfo", "nope"); status != http.StatusUnauthorized {
		t.Fatalf("userinfo with an unknown token = %d", status)
	}
}

// S-13: the log holds no code, token, secret, state or nonce.
func TestLogHoldsNoSecret(t *testing.T) {
	i := start(t)
	verifier, challenge := pkce()
	code := i.code(t, challenge)
	_, tok := i.exchange(t, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {testRedirect}, "code_verifier": {verifier}}, true)
	_, _ = i.getJSON(t, "/userinfo", tok["access_token"].(string))
	log := i.log()
	if !strings.Contains(log, "path=/token") {
		t.Fatalf("no request line in the log: %s", log)
	}
	for _, secret := range []string{code, verifier, tok["access_token"].(string), tok["id_token"].(string), testClientSecret, "state-0123456789abcdef", "nonce-0123456789abcdef", "alice@example.test"} {
		if strings.Contains(log, secret) {
			t.Fatalf("the log holds a secret value: %s", log)
		}
	}
}

func TestUsage(t *testing.T) {
	ca := filepath.Join(t.TempDir(), "ca.pem")
	for _, args := range [][]string{
		{},
		{"-client-id", testClientID},
		{"-client-id", testClientID, "-ca-out", ca, "-listen", "0.0.0.0:0"},
		{"-client-id", testClientID, "-ca-out", ca, "extra"},
	} {
		if code := run(t.Context(), args, strings.NewReader(testClientSecret+"\n"), io.Discard, io.Discard); code != 1 {
			t.Errorf("%v: exit %d, want 1", args, code)
		}
	}
	args := []string{"-client-id", testClientID, "-ca-out", ca}
	for _, stdin := range []string{"", "\n", strings.Repeat("x", maxSecret+1) + "\n"} {
		if code := run(t.Context(), args, strings.NewReader(stdin), io.Discard, io.Discard); code != 1 {
			t.Errorf("stdin of %d bytes: exit %d, want 1", len(stdin), code)
		}
	}
}

// -redirect-prefix: only redirect URIs below the panel's callback path get a code.
func TestRedirectPrefix(t *testing.T) {
	i := start(t, "-redirect-prefix", "http://localhost:8080/api/client/auth/oauth/")
	_, challenge := pkce()
	if code := i.code(t, challenge); code == "" {
		t.Fatal("no code for a redirect_uri below the prefix")
	}
	res := i.authorize(t, challenge, alice, func(q url.Values) { q.Set("redirect_uri", "http://localhost:8080/elsewhere/callback") })
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest || res.Header.Get("Location") != "" {
		t.Fatalf("redirect_uri outside the prefix = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
}
