package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Facebook, X and Bitbucket Cloud (SPEC-0009 D99, D100; TASK-0547): the three
// providers the panel reaches through an adapter with fixed endpoints.
//
// Each path is the provider's own behind a first segment that is its host, so
// a test points an adapter here by replacing "https://" with "<issuer>/":
//
//	/www.facebook.com/<version>/dialog/oauth          /graph.facebook.com/<version>/oauth/access_token
//	/graph.facebook.com/<version>/me                  /x.com/i/oauth2/authorize
//	/api.x.com/2/oauth2/token                         /api.x.com/2/users/me
//	/bitbucket.org/site/oauth2/authorize              /bitbucket.org/site/oauth2/access_token
//	/api.bitbucket.org/2.0/user                       /api.bitbucket.org/2.0/user/emails
//
// What differs from OpenID Connect, as documented in December 2026:
//
//   - none has a nonce, an ID token or an iss parameter in the callback;
//   - Facebook takes the client in the parameters and answers errors as an
//     object in "error"; its dialog appends #_=_ to the callback. This fake is
//     an app with "Require App Secret" on, so /me needs appsecret_proof;
//   - X requires PKCE and HTTP Basic, gives a code 30 seconds and wraps the user
//     in "data";
//   - Meta documents PKCE for its OpenID Connect flow only, not for this one, and
//     Bitbucket ignores it: both take a code with any verifier here;
//   - the email list of Bitbucket has 10 entries per page unless pagelen asks for
//     more, and the primary address is the last one here.
//
// Facebook and X return an email here although the panel asks for none: the
// adapters must not use it. An error repeats the code and the client secret it
// was given, which a log must not.

// headerName is the end user's display name (optional).
const headerName = "X-Fakeidp-Name"

// xCodeTTL is the lifetime of a code of X.
const xCodeTTL = 30 * time.Second

// bitbucketPage is the default page length of the Bitbucket API and the number
// of secondary addresses before the primary one.
const bitbucketPage = 10

func (p *provider) socialRoutes() {
	p.mux.HandleFunc("GET /www.facebook.com/{version}/dialog/oauth", p.socialAuthorize("facebook"))
	p.mux.HandleFunc("GET /graph.facebook.com/{version}/oauth/access_token", p.socialToken("facebook"))
	p.mux.HandleFunc("POST /graph.facebook.com/{version}/oauth/access_token", p.socialToken("facebook"))
	p.mux.HandleFunc("GET /graph.facebook.com/{version}/me", p.facebookUser)
	p.mux.HandleFunc("GET /x.com/i/oauth2/authorize", p.socialAuthorize("x"))
	p.mux.HandleFunc("POST /api.x.com/2/oauth2/token", p.socialToken("x"))
	p.mux.HandleFunc("GET /api.x.com/2/users/me", p.xUser)
	p.mux.HandleFunc("GET /bitbucket.org/site/oauth2/authorize", p.socialAuthorize("bitbucket"))
	p.mux.HandleFunc("POST /bitbucket.org/site/oauth2/access_token", p.socialToken("bitbucket"))
	p.mux.HandleFunc("GET /api.bitbucket.org/2.0/user", p.bitbucketUser)
	p.mux.HandleFunc("GET /api.bitbucket.org/2.0/user/emails", p.bitbucketEmails)
}

// socialScopes are the scopes a sign-in with the user API needs.
var socialScopes = map[string][]string{
	"facebook":  {"public_profile"},
	"x":         {"tweet.read", "users.read"},
	"bitbucket": {"account", "email"},
}

// socialRefuse answers an error in the provider's own form and counts reason.
func (p *provider) socialRefuse(w http.ResponseWriter, r *http.Request, kind string, status int, code, reason string) {
	p.mu.Lock()
	p.stats.Refused[kind+"."+reason]++
	p.mu.Unlock()
	p.log.Warn("refused", "provider", kind, "reason", reason)
	text := reason + " code=" + r.Form.Get("code") + " client_secret=" + p.clientSecret
	if kind == "facebook" {
		writeJSON(w, status, map[string]any{"error": map[string]any{"message": text, "type": "OAuthException", "code": 100, "fbtrace_id": "AbCdEf"}})
		return
	}
	writeJSON(w, status, map[string]string{"error": code, "error_description": text})
}

func (p *provider) socialAuthorize(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.count(kind + ".authorize")
		_ = r.ParseForm()
		refuse := func(reason string) {
			p.socialRefuse(w, r, kind, http.StatusBadRequest, "invalid_request", reason)
		}
		q := r.Form
		redirect, ok := p.redirectURI(q.Get("redirect_uri"))
		scopes := strings.Fields(q.Get("scope"))
		slices.Sort(scopes)
		switch {
		case q.Get("response_type") != "code":
			refuse("response_type")
			return
		case q.Get("client_id") != p.clientID:
			refuse("client_id")
			return
		case !ok:
			refuse("redirect_uri")
			return
		case !opaquePattern.MatchString(q.Get("state")):
			refuse("state")
			return
		case !slices.Equal(scopes, socialScopes[kind]):
			// The panel asks for these scopes and no others.
			refuse("scope")
			return
		case q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43:
			// Only X insists, but the panel sends PKCE to all three (D99).
			refuse("pkce")
			return
		}
		u := user{Subject: r.Header.Get(headerSubject), Email: r.Header.Get(headerEmail), EmailVerified: r.Header.Get(headerEmailVerified) == "true", Name: r.Header.Get(headerName)}
		if u.Subject == "" || len(u.Subject) > 512 {
			p.socialRefuse(w, r, kind, http.StatusForbidden, "access_denied", "no_end_user")
			return
		}
		ttl := codeTTL
		if kind == "x" {
			ttl = xCodeTTL
		}
		code := randomToken()
		p.mu.Lock()
		p.codes[code] = grant{user: u, kind: kind, redirectURI: redirect, challenge: q.Get("code_challenge"), expires: p.now().Add(ttl)}
		p.mu.Unlock()
		location := redirect + "?" + url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
		if kind == "facebook" {
			location += "#_=_"
		}
		w.Header().Set("Location", location)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusFound)
	}
}

func (p *provider) socialToken(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.count(kind + ".token")
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			p.socialRefuse(w, r, kind, http.StatusBadRequest, "invalid_request", "form")
			return
		}
		_, _, basic := r.BasicAuth()
		if kind != "facebook" && !basic {
			p.socialRefuse(w, r, kind, http.StatusUnauthorized, "unauthorized_client", "client_basic")
			return
		}
		if kind == "facebook" && (basic || r.Form.Get("client_id") != p.clientID ||
			subtle.ConstantTimeCompare([]byte(r.Form.Get("client_secret")), []byte(p.clientSecret)) != 1) ||
			kind != "facebook" && !p.clientAuthenticated(r) {
			p.socialRefuse(w, r, kind, http.StatusUnauthorized, "invalid_client", "client_auth")
			return
		}
		if kind != "facebook" && r.Form.Get("grant_type") != "authorization_code" {
			p.socialRefuse(w, r, kind, http.StatusBadRequest, "unsupported_grant_type", "grant_type")
			return
		}
		code := r.Form.Get("code")
		p.mu.Lock()
		g, ok := p.codes[code]
		delete(p.codes, code) // single use, also when the rest fails
		p.mu.Unlock()
		if !ok || g.kind != kind || p.now().After(g.expires) {
			p.socialRefuse(w, r, kind, http.StatusBadRequest, "invalid_grant", "code")
			return
		}
		if r.Form.Get("redirect_uri") != g.redirectURI {
			p.socialRefuse(w, r, kind, http.StatusBadRequest, "invalid_grant", "redirect_uri")
			return
		}
		verifier := r.Form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		if kind == "x" && (!verifierPattern.MatchString(verifier) || subtle.ConstantTimeCompare([]byte(b64(sum[:])), []byte(g.challenge)) != 1) {
			p.socialRefuse(w, r, kind, http.StatusBadRequest, "invalid_grant", "pkce_verifier")
			return
		}
		// The prefix lets a test look for tokens in a log.
		access := "fakeidp-access-" + randomToken()
		p.mu.Lock()
		p.access[access] = g.user
		p.stats.Tokens++
		p.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"access_token": access, "token_type": "bearer", "expires_in": int(tokenTTL.Seconds())})
	}
}

// bearerUser is the end user of the request's access token.
func (p *provider) bearerUser(w http.ResponseWriter, r *http.Request, kind, endpoint string) (user, string, bool) {
	p.count(kind + "." + endpoint)
	_ = r.ParseForm()
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	p.mu.Lock()
	u, found := p.access[token]
	p.mu.Unlock()
	if !ok || !found {
		p.socialRefuse(w, r, kind, http.StatusUnauthorized, "invalid_token", "access_token")
		return user{}, "", false
	}
	return u, token, true
}

// id is the subject as the user API returns it: a string, or with the prefix
// "json:" that JSON value, for a provider that changes the type of its IDs.
func (u user) id() any {
	if raw, ok := strings.CutPrefix(u.Subject, "json:"); ok {
		return json.RawMessage(raw)
	}
	return u.Subject
}

func (p *provider) facebookUser(w http.ResponseWriter, r *http.Request) {
	u, token, ok := p.bearerUser(w, r, "facebook", "user")
	if !ok {
		return
	}
	proof := hmac.New(sha256.New, []byte(p.clientSecret))
	proof.Write([]byte(token))
	if !hmac.Equal([]byte(r.Form.Get("appsecret_proof")), []byte(hex.EncodeToString(proof.Sum(nil)))) {
		p.socialRefuse(w, r, "facebook", http.StatusBadRequest, "", "appsecret_proof")
		return
	}
	if r.Form.Get("fields") != "id,name" {
		p.socialRefuse(w, r, "facebook", http.StatusBadRequest, "", "fields")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": u.id(), "name": u.Name, "email": u.Email})
}

func (p *provider) xUser(w http.ResponseWriter, r *http.Request) {
	u, _, ok := p.bearerUser(w, r, "x", "user")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"id": u.id(), "name": u.Name, "username": strings.ReplaceAll(u.Name, " ", "_"), "confirmed_email": u.Email,
	}})
}

func (p *provider) bitbucketUser(w http.ResponseWriter, r *http.Request) {
	u, _, ok := p.bearerUser(w, r, "bitbucket", "user")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"type": "user", "uuid": u.id(), "display_name": u.Name, "nickname": strings.ReplaceAll(u.Name, " ", "_"),
		"account_id": "557058:00000000-0000-4000-8000-000000000000",
	})
}

func (p *provider) bitbucketEmails(w http.ResponseWriter, r *http.Request) {
	u, _, ok := p.bearerUser(w, r, "bitbucket", "emails")
	if !ok {
		return
	}
	entry := func(email string, primary, confirmed bool) map[string]any {
		return map[string]any{"type": "email", "email": email, "is_primary": primary, "is_confirmed": confirmed}
	}
	list := make([]map[string]any, 0, bitbucketPage+1)
	for i := range bitbucketPage {
		// Confirmed, but not the primary address.
		list = append(list, entry("secondary-"+string(rune('a'+i))+"."+u.Email, false, true))
	}
	list = append(list, entry(u.Email, true, u.EmailVerified))
	page := map[string]any{"pagelen": 100, "size": len(list), "page": 1, "values": list}
	if r.Form.Get("pagelen") != "100" {
		page["pagelen"], page["values"] = bitbucketPage, list[:bitbucketPage]
		page["next"] = p.issuer + r.URL.Path + "?page=2"
	}
	writeJSON(w, http.StatusOK, page)
}
