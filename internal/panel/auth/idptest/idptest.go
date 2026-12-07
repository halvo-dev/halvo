// Package idptest is a test-only identity provider for the TASK-0083 tests
// (SPEC-0009 AC-09): one TLS server on 127.0.0.1 that plays an OIDC
// provider (discovery, PKCE-checked token endpoint, JWKS, UserInfo) and
// fakes of Discord, GitHub and Steam (OpenID 2.0 check_authentication).
// Tweak bends every answer for the negative cases; Hits counts the
// requests per path. It never runs in a release binary (only tests import
// it).
package idptest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Tweak changes the provider's next answers (zero values: correct ones).
type Tweak struct {
	// ID token claims and header.
	Issuer    string   // iss instead of the issuer
	Audience  []string // aud instead of [client ID]
	Azp       *string  // azp claim (absent by default)
	Alg       string   // "none" or "HS256" instead of RS256
	Nonce     *string  // nonce instead of the authorized one
	ExpOffset *time.Duration
	IatOffset *time.Duration
	NbfOffset *time.Duration
	AuthTime  *time.Time // auth_time (default: the authorization time)
	NoIDToken bool
	// UserInfoSub replaces the UserInfo sub.
	UserInfoSub string
	// DiscoveryIssuer replaces the discovery document's issuer.
	DiscoveryIssuer string
	// DiscoveryPad pads the discovery document to this many bytes;
	// JWKSPad the JWKS.
	DiscoveryPad int
	JWKSPad      int
	// DiscoveryRedirects answers the discovery with this many redirects
	// first.
	DiscoveryRedirects int
	// DeepJSON nests the discovery document 40 levels deep.
	DeepJSON bool
	// Steam: fields of the positive assertion to change or drop.
	SteamSet  map[string]string
	SteamDrop []string
	// SteamInvalid makes check_authentication answer is_valid:false.
	SteamInvalid bool
	// TokenStatus and TokenBody replace the token endpoint's answer (a
	// non-2xx status with this body, as application/json if it starts
	// with "{"); JWKSStatus and JWKSBody the JWKS answer.
	TokenStatus int
	TokenBody   string
	JWKSStatus  int
	JWKSBody    string
}

// User is the account the provider authenticates.
type User struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Username      string
}

type grant struct {
	challenge, nonce, redirect, clientID, kind string
	at                                         time.Time
}

// Server is the test provider.
type Server struct {
	srv *httptest.Server
	// URL is https://127.0.0.1:<port>; Issuer the OIDC issuer.
	URL, Issuer string
	// CAPEM is the server certificate (the provider's ca_pem).
	CAPEM        string
	ClientID     string
	ClientSecret string
	now          func() time.Time
	key          *rsa.PrivateKey

	mu       sync.Mutex
	user     User
	tweak    Tweak
	codes    map[string]grant
	hits     map[string]int
	steamOK  map[string]url.Values
	callouts []string
	open     atomic.Int64
}

// New starts the provider; now is the panel's clock.
func New(now func() time.Time) *Server {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	s := &Server{
		now: now, key: key, ClientID: "halvo-test-client", ClientSecret: randomString(),
		codes: map[string]grant{}, hits: map[string]int{}, steamOK: map[string]url.Values{},
		user: User{Subject: "subject-1", Email: "idp-user@example.com", EmailVerified: true, Name: "IdP User", Username: "idpuser"},
	}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		switch st {
		case http.StateNew:
			s.open.Add(1)
		case http.StateClosed, http.StateHijacked:
			s.open.Add(-1)
		}
	}
	s.srv.StartTLS()
	s.URL = s.srv.URL
	s.Issuer = s.URL + "/oidc"
	s.CAPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.srv.Certificate().Raw}))
	return s
}

// OpenConns is the number of client connections the server holds open,
// idle keep-alive connections included (TASK-0228, PANEL-07).
func (s *Server) OpenConns() int64 { return s.open.Load() }

// Close stops the server.
func (s *Server) Close() { s.srv.Close() }

// SetUser replaces the authenticated account.
func (s *Server) SetUser(u User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.user = u
}

// SetTweak replaces the tweak.
func (s *Server) SetTweak(t Tweak) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tweak = t
}

// Hits returns how often path was requested.
func (s *Server) Hits(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

// TotalHits is the number of requests the server answered.
func (s *Server) TotalHits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range s.hits {
		n += v
	}
	return n
}

// Authorize plays the user approving the authorization URL loc (OIDC,
// Discord or GitHub): it records the PKCE challenge, nonce and redirect
// URI and returns the callback query (code and state).
func (s *Server) Authorize(loc string) (url.Values, error) {
	u, err := url.Parse(loc)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		return nil, fmt.Errorf("no S256 PKCE challenge in %s", loc)
	}
	if q.Get("response_type") != "code" || q.Get("state") == "" {
		return nil, fmt.Errorf("not a code request: %s", loc)
	}
	kind := "oidc"
	switch {
	case strings.HasPrefix(u.Path, "/discord/"):
		kind = "discord"
	case strings.HasPrefix(u.Path, "/github/"):
		kind = "github"
	}
	code := randomString()
	s.mu.Lock()
	s.codes[code] = grant{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), redirect: q.Get("redirect_uri"),
		clientID: q.Get("client_id"), kind: kind, at: s.now()}
	s.mu.Unlock()
	return url.Values{"code": {code}, "state": {q.Get("state")}}, nil
}

// SteamAssert plays Steam's positive assertion for the authorization URL
// loc and the 17-digit steamID, with the tweak's changes.
func (s *Server) SteamAssert(loc, steamID string) (url.Values, error) {
	u, err := url.Parse(loc)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if q.Get("openid.mode") != "checkid_setup" {
		return nil, fmt.Errorf("not a checkid_setup: %s", loc)
	}
	returnTo := q.Get("openid.return_to")
	rt, err := url.Parse(returnTo)
	if err != nil {
		return nil, err
	}
	id := "https://steamcommunity.com/openid/id/" + steamID
	nonce := s.now().UTC().Format("2006-01-02T15:04:05Z") + randomString()[:12]
	out := url.Values{
		"openid.ns": {"http://specs.openid.net/auth/2.0"}, "openid.mode": {"id_res"},
		"openid.op_endpoint": {s.URL + "/steam/openid/login"}, "openid.claimed_id": {id}, "openid.identity": {id},
		"openid.return_to": {returnTo}, "openid.response_nonce": {nonce}, "openid.assoc_handle": {"1234567890"},
		"openid.signed": {"signed,op_endpoint,claimed_id,identity,return_to,response_nonce,assoc_handle"},
	}
	s.mu.Lock()
	tw := s.tweak
	s.mu.Unlock()
	for k, v := range tw.SteamSet {
		out.Set(k, v)
	}
	for _, k := range tw.SteamDrop {
		out.Del(k)
	}
	out.Set("openid.sig", s.steamSig(out))
	s.mu.Lock()
	s.steamOK[out.Get("openid.sig")] = maps.Clone(out)
	s.mu.Unlock()
	// The callback carries the state of return_to and the openid fields.
	maps.Copy(out, rt.Query())
	return out, nil
}

func (s *Server) steamSig(v url.Values) string {
	m := hmac.New(sha256.New, []byte("steam-test-key"))
	for f := range strings.SplitSeq(v.Get("openid.signed"), ",") {
		m.Write([]byte(f + ":" + v.Get("openid."+f) + "\n"))
	}
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// SteamCallouts are the URLs check_authentication requests reached.
func (s *Server) SteamCallouts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.callouts...)
}

func randomString() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.hits[r.URL.Path]++
	tw := s.tweak
	user := s.user
	s.mu.Unlock()
	switch r.URL.Path {
	case "/oidc/.well-known/openid-configuration":
		if n, _ := strconv.Atoi(r.URL.Query().Get("hop")); n < tw.DiscoveryRedirects {
			http.Redirect(w, r, fmt.Sprintf("%s/oidc/.well-known/openid-configuration?hop=%d", s.URL, n+1), http.StatusFound)
			return
		}
		iss := s.Issuer
		if tw.DiscoveryIssuer != "" {
			iss = tw.DiscoveryIssuer
		}
		doc := map[string]any{
			"issuer": iss, "authorization_endpoint": s.Issuer + "/authorize", "token_endpoint": s.Issuer + "/token",
			"jwks_uri": s.Issuer + "/jwks", "userinfo_endpoint": s.Issuer + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256"}, "code_challenge_methods_supported": []string{"S256"},
		}
		if tw.DeepJSON {
			var deep any = "x"
			for range 40 {
				deep = []any{deep}
			}
			doc["deep"] = deep
		}
		if tw.DiscoveryPad > 0 {
			doc["pad"] = strings.Repeat("p", tw.DiscoveryPad)
		}
		writeJSON(w, doc)
	case "/oidc/jwks":
		if tw.JWKSStatus != 0 {
			writeRaw(w, tw.JWKSStatus, tw.JWKSBody)
			return
		}
		doc := map[string]any{"keys": []any{map[string]any{
			"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
			"n": b64(s.key.N.Bytes()), "e": b64(big.NewInt(int64(s.key.E)).Bytes()),
		}}}
		if tw.JWKSPad > 0 {
			doc["pad"] = strings.Repeat("p", tw.JWKSPad)
		}
		writeJSON(w, doc)
	case "/oidc/token", "/discord/oauth2/token", "/github/login/oauth/access_token":
		s.token(w, r, tw, user)
	case "/oidc/userinfo":
		if !s.bearer(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		sub := user.Subject
		if tw.UserInfoSub != "" {
			sub = tw.UserInfoSub
		}
		writeJSON(w, map[string]any{"sub": sub, "email": user.Email, "email_verified": user.EmailVerified, "name": user.Name})
	case "/discord/users/@me":
		if !s.bearer(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{"id": user.Subject, "username": user.Username, "global_name": user.Name,
			"email": user.Email, "verified": user.EmailVerified})
	case "/github/user":
		if !s.bearer(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id, _ := strconv.ParseInt(user.Subject, 10, 64)
		writeJSON(w, map[string]any{"id": id, "login": user.Username, "name": user.Name})
	case "/github/user/emails":
		if !s.bearer(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		writeJSON(w, []any{
			map[string]any{"email": "other@example.com", "primary": false, "verified": true},
			map[string]any{"email": user.Email, "primary": true, "verified": user.EmailVerified},
		})
	case "/steam/openid/login":
		s.steamCheck(w, r, tw)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) bearer(r *http.Request) bool {
	return r.Header.Get("Authorization") == "Bearer access-"+s.ClientID
}

func (s *Server) token(w http.ResponseWriter, r *http.Request, tw Tweak, user User) {
	if r.Method != http.MethodPost || r.ParseForm() != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	id, sec, basic := r.BasicAuth()
	if !basic {
		id, sec = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if tw.TokenStatus != 0 {
		writeRaw(w, tw.TokenStatus, tw.TokenBody)
		return
	}
	code := r.PostForm.Get("code")
	s.mu.Lock()
	g, ok := s.codes[code]
	delete(s.codes, code)
	s.mu.Unlock()
	verifier := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	switch {
	case !ok, id != s.ClientID, sec != s.ClientSecret, g.clientID != s.ClientID,
		r.PostForm.Get("redirect_uri") != g.redirect, r.PostForm.Get("grant_type") != "authorization_code",
		b64(verifier[:]) != g.challenge:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	out := map[string]any{"access_token": "access-" + s.ClientID, "token_type": "Bearer", "expires_in": 3600}
	if g.kind == "oidc" && !tw.NoIDToken {
		out["id_token"] = s.idToken(g, tw, user)
	}
	writeJSON(w, out)
}

func (s *Server) idToken(g grant, tw Tweak, user User) string {
	now := s.now()
	off := func(o *time.Duration, def time.Duration) int64 {
		if o != nil {
			return now.Add(*o).Unix()
		}
		return now.Add(def).Unix()
	}
	claims := map[string]any{
		"iss": s.Issuer, "sub": user.Subject, "aud": []string{s.ClientID}, "nonce": g.nonce,
		"exp": off(tw.ExpOffset, 5*time.Minute), "iat": off(tw.IatOffset, 0), "auth_time": g.at.Unix(),
		"email": user.Email, "email_verified": user.EmailVerified, "name": user.Name, "preferred_username": user.Username,
	}
	if tw.Issuer != "" {
		claims["iss"] = tw.Issuer
	}
	if tw.Audience != nil {
		claims["aud"] = tw.Audience
	}
	if tw.Azp != nil {
		claims["azp"] = *tw.Azp
	}
	if tw.Nonce != nil {
		claims["nonce"] = *tw.Nonce
	}
	if tw.NbfOffset != nil {
		claims["nbf"] = off(tw.NbfOffset, 0)
	}
	if tw.AuthTime != nil {
		claims["auth_time"] = tw.AuthTime.Unix()
	}
	alg := "RS256"
	if tw.Alg != "" {
		alg = tw.Alg
	}
	header, _ := json.Marshal(map[string]any{"alg": alg, "kid": "k1", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	signing := b64(header) + "." + b64(payload)
	switch alg {
	case "none":
		return signing + "."
	case "HS256":
		m := hmac.New(sha256.New, []byte(s.ClientSecret))
		m.Write([]byte(signing))
		return signing + "." + b64(m.Sum(nil))
	}
	h := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, h[:])
	if err != nil {
		panic(err)
	}
	return signing + "." + b64(sig)
}

func (s *Server) steamCheck(w http.ResponseWriter, r *http.Request, tw Tweak) {
	if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("openid.mode") != "check_authentication" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.callouts = append(s.callouts, "https://"+r.Host+r.URL.Path)
	want, ok := s.steamOK[r.PostForm.Get("openid.sig")]
	s.mu.Unlock()
	valid := ok && !tw.SteamInvalid
	if ok {
		for k, v := range want {
			if k != "openid.mode" && r.PostForm.Get(k) != v[0] {
				valid = false
			}
		}
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = fmt.Fprintf(w, "ns:http://specs.openid.net/auth/2.0\nis_valid:%t\n", valid)
}

func writeRaw(w http.ResponseWriter, status int, body string) {
	ct := "text/plain"
	if strings.HasPrefix(body, "{") {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// OtherCAPEM is a self-signed CA certificate that did not issue the
// server's certificate (httptest servers all share one certificate).
func OtherCAPEM() string {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "idptest other CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}
