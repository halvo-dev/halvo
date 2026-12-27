package auth

import (
	"context"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The adapters (SPEC-0009 D13, D43, D44, D57, D64, D69, D85).
//
//   - oidc: discovery (the configured discovery URL, its issuer equal to
//     the provider's), the code exchange with PKCE (x/oauth2), the ID token
//     verified by go-oidc against a JWKS key set with its own 256 KiB
//     client (signature, alg ∈ allowed_algs, iss, aud ⊇ client ID), then
//     Halvo's own checks, which go-oidc v3.21.0 does not make: azp equal to
//     the client ID when present, when aud has several values or with
//     azp_required (D85: the library does not check azp), the issuer
//     exactly (no Google exception), the nonce of the state row, exp, iat
//     and nbf within 60 s of the service clock, auth_time for sudo (D64),
//     and the UserInfo sub equal to the ID token's (D44).
//   - discord, github: fixed endpoints, PKCE and state; the user ID only
//     from the user API (D44); the email counts as verified only as the
//     API asserts it (Discord: verified; GitHub: the verified primary email
//     of /user/emails, D14).
//   - facebook, x, bitbucket: the same flow; their user APIs are in
//     idp_social.go (D99, D100).
//   - steam: idp_steam.go.

// adapterEndpoints are the fixed endpoints of the dedicated adapters
// (tests replace them, export_test.go).
type adapterEndpoints struct {
	discordAuth, discordExchange, discordUser            string
	githubAuth, githubExchange, githubUser, githubEmails string
	steamLogin                                           string

	facebookAuth, facebookExchange, facebookUser                     string
	xAuth, xExchange, xUser                                          string
	bitbucketAuth, bitbucketExchange, bitbucketUser, bitbucketEmails string

	// private and caPEM are what allow_private_network and ca_pem are for the
	// other kinds. They exist for test servers and are never set outside
	// export_test.go: the real endpoints are public (D99).
	private bool
	caPEM   *string
}

var fixedEndpoints = adapterEndpoints{
	discordAuth:     "https://discord.com/oauth2/authorize",
	discordExchange: "https://discord.com/api/oauth2/token",
	discordUser:     "https://discord.com/api/users/@me",
	githubAuth:      "https://github.com/login/oauth/authorize",
	githubExchange:  "https://github.com/login/oauth/access_token",
	githubUser:      "https://api.github.com/user",
	githubEmails:    "https://api.github.com/user/emails",
	steamLogin:      "https://steamcommunity.com/openid/login",

	facebookAuth:     "https://www.facebook.com/" + facebookAPI + "/dialog/oauth",
	facebookExchange: "https://graph.facebook.com/" + facebookAPI + "/oauth/access_token",
	facebookUser:     "https://graph.facebook.com/" + facebookAPI + "/me",

	xAuth:     "https://x.com/i/oauth2/authorize",
	xExchange: "https://api.x.com/2/oauth2/token",
	xUser:     "https://api.x.com/2/users/me",

	bitbucketAuth:     "https://bitbucket.org/site/oauth2/authorize",
	bitbucketExchange: "https://bitbucket.org/site/oauth2/access_token",
	bitbucketUser:     "https://api.bitbucket.org/2.0/user",
	bitbucketEmails:   "https://api.bitbucket.org/2.0/user/emails",
}

// errProviderUnreachable: a provider call failed (network, status,
// bounds, a malformed document).
var errProviderUnreachable = errors.New("auth: identity provider unreachable")

func unreachable(what string, err error) error {
	if err != nil {
		return fmt.Errorf("%w: %s: %s", errProviderUnreachable, what, errClass(err))
	}
	return fmt.Errorf("%w: %s", errProviderUnreachable, what)
}

// clientErr is a policy-client construction failure (no provider content
// is involved, so its text is kept).
func clientErr(err error) error {
	return fmt.Errorf("%w: client: %w", errProviderUnreachable, err)
}

// errClass reduces a dependency error to a fixed reason (TASK-0083 review
// R4): x/oauth2's RetrieveError, go-oidc's key fetch errors and the JSON
// decoder embed provider response content (bodies, error_description,
// error_uri) in their text, which may carry a reflected client secret,
// code or token. The text of such an error is never kept, logged or
// wrapped; only the HTTP status, an allowlisted OAuth error code and the
// class of transport failure are.
func errClass(err error) string {
	var re *oauth2.RetrieveError
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	var unknownCA x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	switch {
	case errors.As(err, &re):
		status := 0
		if re.Response != nil {
			status = re.Response.StatusCode
		}
		return fmt.Sprintf("token endpoint status %d, error %s", status, oauthErrorCode(re.ErrorCode))
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, safehttp.ErrBlockedAddress):
		return "address refused by the dial policy"
	case errors.Is(err, safehttp.ErrRedirect):
		return "redirect refused"
	case errors.Is(err, safehttp.ErrResponseTooLarge):
		return "response too large"
	case errors.Is(err, safehttp.ErrWrongAuthority):
		return "request to another authority refused"
	case errors.Is(err, errJSONTooDeep):
		return "JSON nested too deep"
	case errors.As(err, &unknownCA), errors.As(err, &invalid), errors.As(err, &host):
		return "TLS certificate not trusted"
	case errors.As(err, &syn), errors.As(err, &typ):
		return "malformed JSON"
	default:
		return "request failed"
	}
}

// oauthErrorCode is an RFC 6749 §5.2 token error code, or "other".
func oauthErrorCode(code string) string {
	switch code {
	case "invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "invalid_scope":
		return code
	case "":
		return "none"
	default:
		return "other"
	}
}

// authRequest is what an authorization URL carries.
type authRequest struct {
	state, verifier, nonce, redirect string
	sudo                             bool
}

// callbackRequest is what an adapter checks a callback against.
type callbackRequest struct {
	query                            url.Values
	state, verifier, nonce, redirect string
	started                          time.Time
	sudo                             bool
}

type adapter interface {
	// prepare runs before the state row is written (OIDC discovery).
	prepare(ctx context.Context) (any, error)
	authURL(prep any, r authRequest) (string, error)
	exchange(ctx context.Context, r callbackRequest) (externalIdentity, error)
}

func (s *Service) adapterFor(p providerRow) (adapter, error) {
	switch {
	case p.kind == KindOIDC:
		if p.issuer == nil {
			return nil, flowErr("oidc provider without issuer")
		}
		return &oidcAdapter{s: s, p: p}, nil
	case oauthKind(p.kind):
		return &oauthAdapter{s: s, p: p}, nil
	case p.kind == KindSteam:
		return &steamAdapter{s: s, p: p}, nil
	}
	return nil, flowErr("unknown kind")
}

const maxLocation = 4096

func checkLocation(u string) (string, error) {
	if len(u) > maxLocation {
		return "", flowErr("authorization URL too long")
	}
	return u, nil
}

// singleParam returns the one value of name (≤ max bytes, printable
// ASCII); a missing, repeated or malformed one is a failure.
func singleParam(q url.Values, name string, maxLen int) (string, error) {
	v := q[name]
	if len(v) != 1 || v[0] == "" || len(v[0]) > maxLen || !printableASCII(v[0], true) {
		return "", flowErr("parameter " + name)
	}
	return v[0], nil
}

// getJSON GETs u with the bearer token and decodes a JSON body into v.
func getJSON(ctx context.Context, c *http.Client, u string, token secret.Secret, accept string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return unreachable("request", err)
	}
	if !token.IsZero() {
		req.Header.Set("Authorization", "Bearer "+token.Reveal())
	}
	req.Header.Set("Accept", accept)
	resp, err := c.Do(req)
	if err != nil {
		return unreachable("fetch", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return unreachable("read", err)
	}
	if resp.StatusCode != http.StatusOK {
		return unreachable("status "+strconv.Itoa(resp.StatusCode), nil)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return unreachable("decode", err)
	}
	return nil
}

// exchangeCode redeems the callback's code with PKCE through c.
func exchangeCode(ctx context.Context, c *http.Client, conf *oauth2.Config, r callbackRequest) (*oauth2.Token, error) {
	code, err := singleParam(r.query, "code", 2048)
	if err != nil {
		return nil, err
	}
	tok, err := conf.Exchange(context.WithValue(ctx, oauth2.HTTPClient, c), code, oauth2.VerifierOption(r.verifier))
	if err != nil {
		return nil, unreachable("token exchange", err)
	}
	if tok.AccessToken == "" {
		return nil, unreachable("token without access_token", nil)
	}
	return tok, nil
}

// OIDC.

type oidcAdapter struct {
	s *Service
	p providerRow
}

// oidcMeta is the part of a discovery document Halvo uses.
type oidcMeta struct {
	Issuer   string `json:"issuer"`
	Auth     string `json:"authorization_endpoint"`
	Token    string `json:"token_endpoint"`
	JWKS     string `json:"jwks_uri"`
	UserInfo string `json:"userinfo_endpoint"`
}

type oidcPrep struct {
	meta    oidcMeta
	clients idpClients
}

func (a *oidcAdapter) discoveryURL() string {
	if a.p.discoveryURL != nil {
		return *a.p.discoveryURL
	}
	return strings.TrimRight(*a.p.issuer, "/") + "/.well-known/openid-configuration"
}

func (a *oidcAdapter) prepare(ctx context.Context) (any, error) {
	disc := a.discoveryURL()
	clients, err := a.s.clientsFor(ctx, a.p, *a.p.issuer, disc)
	if err != nil {
		return nil, clientErr(err)
	}
	var m oidcMeta
	if err := getJSON(ctx, clients.main, disc, secret.Secret{}, "application/json", &m); err != nil {
		clients.Close()
		return nil, err
	}
	if err := checkDiscovery(m, *a.p.issuer); err != nil {
		clients.Close()
		return nil, err
	}
	return &oidcPrep{meta: m, clients: clients}, nil
}

func checkDiscovery(m oidcMeta, issuer string) error {
	if m.Issuer != issuer {
		return unreachable("discovery issuer differs", nil)
	}
	for _, e := range []string{m.Auth, m.Token, m.JWKS} {
		if !httpsURL(e, false) {
			return unreachable("discovery endpoint", nil)
		}
	}
	if m.UserInfo != "" && !httpsURL(m.UserInfo, false) {
		return unreachable("discovery userinfo endpoint", nil)
	}
	return nil
}

// close ends the preparation's clients (the flow's last network call is
// done).
func (p *oidcPrep) close() { p.clients.Close() }

func (a *oidcAdapter) config(m oidcMeta, redirect string, sec secret.Secret) *oauth2.Config {
	style := oauth2.AuthStyleAutoDetect
	if sec.IsZero() {
		style = oauth2.AuthStyleInParams
	}
	return &oauth2.Config{
		ClientID: a.p.clientID, ClientSecret: sec.Reveal(), RedirectURL: redirect, Scopes: a.p.scopes,
		Endpoint: oauth2.Endpoint{AuthURL: m.Auth, TokenURL: m.Token, AuthStyle: style},
	}
}

func (a *oidcAdapter) authURL(prep any, r authRequest) (string, error) {
	pr, ok := prep.(*oidcPrep)
	if !ok {
		return "", errors.New("auth: oidc preparation missing")
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(r.verifier), oidc.Nonce(r.nonce)}
	if r.sudo {
		// D64: force a fresh authentication.
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0"))
	}
	return checkLocation(a.config(pr.meta, r.redirect, secret.Secret{}).AuthCodeURL(r.state, opts...))
}

// idClaims are the ID token claims Halvo checks itself.
type idClaims struct {
	Azp           string          `json:"azp"`
	Nonce         string          `json:"nonce"`
	Exp           *json.Number    `json:"exp"`
	Iat           *json.Number    `json:"iat"`
	Nbf           *json.Number    `json:"nbf"`
	AuthTime      *json.Number    `json:"auth_time"`
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	Name          string          `json:"name"`
	Username      string          `json:"preferred_username"`
}

func unixOf(n *json.Number) (time.Time, bool) {
	if n == nil {
		return time.Time{}, false
	}
	f, err := n.Float64()
	if err != nil || f < 0 || f > 1<<40 {
		return time.Time{}, false
	}
	return time.Unix(int64(f), 0), true
}

// verifiedFlag reads an email_verified claim: true or "true" only.
func verifiedFlag(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "true" || s == `"true"`
}

func (a *oidcAdapter) exchange(ctx context.Context, r callbackRequest) (externalIdentity, error) {
	if iss := r.query["iss"]; len(iss) > 0 && (len(iss) != 1 || iss[0] != *a.p.issuer) {
		// RFC 9207: an authorization response of another issuer.
		return externalIdentity{}, flowErr("iss parameter of another issuer")
	}
	prepAny, err := a.prepare(ctx)
	if err != nil {
		return externalIdentity{}, err
	}
	pr := prepAny.(*oidcPrep)
	defer pr.close()
	sec, err := a.s.clientSecret(a.p)
	if err != nil {
		return externalIdentity{}, err
	}
	tok, err := exchangeCode(ctx, pr.clients.main, a.config(pr.meta, r.redirect, sec), r)
	if err != nil {
		return externalIdentity{}, err
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		return externalIdentity{}, flowErr("token response without id_token")
	}
	// The key set carries its own 256 KiB client (D57); every go-oidc call
	// gets a client context, so nothing falls back to http.DefaultClient.
	keySet := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, pr.clients.jwks), pr.meta.JWKS)
	v := oidc.NewVerifier(*a.p.issuer, keySet, &oidc.Config{
		ClientID: a.p.clientID, SupportedSigningAlgs: slices.Clone(a.p.algs), SkipExpiryCheck: true,
	})
	idt, err := v.Verify(oidc.ClientContext(ctx, pr.clients.main), rawID)
	if err != nil {
		// go-oidc's error text can embed the JWKS response (review R4).
		reason := errClass(err)
		if reason == "request failed" {
			reason = "signature, algorithm, issuer or audience refused"
		}
		return externalIdentity{}, flowErr("id token: " + reason)
	}
	if idt.Issuer != *a.p.issuer {
		return externalIdentity{}, flowErr("id token issuer")
	}
	var c idClaims
	if err := idt.Claims(&c); err != nil {
		return externalIdentity{}, flowErr("id token claims")
	}
	if c.Azp != "" || len(idt.Audience) > 1 || a.p.azpRequired {
		if c.Azp != a.p.clientID {
			return externalIdentity{}, flowErr("azp")
		}
	}
	if subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(r.nonce)) != 1 {
		return externalIdentity{}, flowErr("nonce")
	}
	now := a.s.clock.Now()
	exp, ok := unixOf(c.Exp)
	if !ok || !now.Before(exp.Add(OAuthSkew)) {
		return externalIdentity{}, flowErr("exp")
	}
	iat, ok := unixOf(c.Iat)
	if !ok || iat.After(now.Add(OAuthSkew)) {
		return externalIdentity{}, flowErr("iat")
	}
	if c.Nbf != nil {
		nbf, ok := unixOf(c.Nbf)
		if !ok || nbf.After(now.Add(OAuthSkew)) {
			return externalIdentity{}, flowErr("nbf")
		}
	}
	ext := externalIdentity{
		issuer: idt.Issuer, subject: idt.Subject, email: c.Email, emailVerified: verifiedFlag(c.EmailVerified),
		name: c.Name, username: c.Username,
	}
	if r.sudo {
		at, ok := unixOf(c.AuthTime)
		if !ok || at.Before(r.started.Truncate(time.Second)) {
			return externalIdentity{}, flowErr("auth_time before the sudo start")
		}
		ext.authTime = at
	}
	if pr.meta.UserInfo != "" {
		var ui struct {
			Sub           string          `json:"sub"`
			Email         string          `json:"email"`
			EmailVerified json.RawMessage `json:"email_verified"`
			Name          string          `json:"name"`
			Username      string          `json:"preferred_username"`
		}
		if err := getJSON(ctx, pr.clients.main, pr.meta.UserInfo, secret.New(tok.AccessToken), "application/json", &ui); err != nil {
			return externalIdentity{}, err
		}
		if ui.Sub != idt.Subject {
			return externalIdentity{}, flowErr("userinfo sub differs from the id token")
		}
		if ui.Email != "" {
			ext.email, ext.emailVerified = ui.Email, verifiedFlag(ui.EmailVerified)
		}
		if ext.name == "" {
			ext.name = ui.Name
		}
		if ext.username == "" {
			ext.username = ui.Username
		}
	}
	return ext, nil
}

// Discord, GitHub, Facebook, X and Bitbucket.

type oauthAdapter struct {
	s *Service
	p providerRow
}

func (a *oauthAdapter) endpoint() (auth, token string, api []string) {
	e := a.s.endpoints
	switch a.p.kind {
	case KindDiscord:
		return e.discordAuth, e.discordExchange, []string{e.discordUser}
	case KindFacebook:
		return e.facebookAuth, e.facebookExchange, []string{e.facebookUser}
	case KindX:
		return e.xAuth, e.xExchange, []string{e.xUser}
	case KindBitbucket:
		return e.bitbucketAuth, e.bitbucketExchange, []string{e.bitbucketUser, e.bitbucketEmails}
	}
	return e.githubAuth, e.githubExchange, []string{e.githubUser, e.githubEmails}
}

func (a *oauthAdapter) config(redirect string, sec secret.Secret) *oauth2.Config {
	auth, token, _ := a.endpoint()
	style := oauth2.AuthStyleInParams
	if a.p.kind == KindX || a.p.kind == KindBitbucket {
		// Both document HTTP Basic for a client with a secret.
		style = oauth2.AuthStyleInHeader
	}
	return &oauth2.Config{
		ClientID: a.p.clientID, ClientSecret: sec.Reveal(), RedirectURL: redirect, Scopes: a.p.scopes,
		Endpoint: oauth2.Endpoint{AuthURL: auth, TokenURL: token, AuthStyle: style},
	}
}

func (a *oauthAdapter) prepare(context.Context) (any, error) { return nil, nil }

func (a *oauthAdapter) authURL(_ any, r authRequest) (string, error) {
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(r.verifier)}
	if r.sudo && a.p.kind == KindFacebook {
		// D100: Facebook asks for the password again. The callback does not
		// prove it (the residual risk of D64).
		opts = append(opts, oauth2.SetAuthURLParam("auth_type", "reauthenticate"))
	}
	return checkLocation(a.config(r.redirect, secret.Secret{}).AuthCodeURL(r.state, opts...))
}

var discordID = regexp.MustCompile(`^[0-9]{1,20}$`)

func (a *oauthAdapter) exchange(ctx context.Context, r callbackRequest) (externalIdentity, error) {
	_, token, api := a.endpoint()
	clients, err := a.s.clientsFor(ctx, a.p, append([]string{token}, api...)...)
	if err != nil {
		return externalIdentity{}, clientErr(err)
	}
	defer clients.Close()
	sec, err := a.s.clientSecret(a.p)
	if err != nil {
		return externalIdentity{}, err
	}
	tok, err := exchangeCode(ctx, clients.main, a.config(r.redirect, sec), r)
	if err != nil {
		return externalIdentity{}, err
	}
	access := secret.New(tok.AccessToken)
	switch a.p.kind {
	case KindFacebook:
		return facebookUser(ctx, clients.main, api[0], access, sec)
	case KindX:
		return xUser(ctx, clients.main, api[0], access)
	case KindBitbucket:
		return bitbucketUser(ctx, clients.main, api[0], api[1], access)
	case KindDiscord:
		var u struct {
			ID         string `json:"id"`
			Username   string `json:"username"`
			GlobalName string `json:"global_name"`
			Email      string `json:"email"`
			Verified   bool   `json:"verified"`
		}
		if err := getJSON(ctx, clients.main, api[0], access, "application/json", &u); err != nil {
			return externalIdentity{}, err
		}
		if !discordID.MatchString(u.ID) {
			return externalIdentity{}, flowErr("discord user id")
		}
		name := u.GlobalName
		if name == "" {
			name = u.Username
		}
		return externalIdentity{
			issuer: DomainDiscord, subject: u.ID, email: u.Email, emailVerified: u.Verified && u.Email != "",
			name: name, username: u.Username,
		}, nil
	}
	const accept = "application/vnd.github+json"
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := getJSON(ctx, clients.main, api[0], access, accept, &u); err != nil {
		return externalIdentity{}, err
	}
	if u.ID <= 0 {
		return externalIdentity{}, flowErr("github user id")
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := getJSON(ctx, clients.main, api[1], access, accept, &emails); err != nil {
		return externalIdentity{}, err
	}
	ext := externalIdentity{issuer: DomainGitHub, subject: strconv.FormatInt(u.ID, 10), name: u.Name, username: u.Login}
	if ext.name == "" {
		ext.name = u.Login
	}
	for _, e := range emails {
		if e.Primary && e.Verified && e.Email != "" {
			ext.email, ext.emailVerified = e.Email, true
		}
	}
	return ext, nil
}
