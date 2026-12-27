package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TASK-0547: the fake Facebook, X and Bitbucket refuse what the providers
// refuse, so a sign-in of the panel against them proves something.

// social is one of the providers with a complete, correct flow.
type social struct {
	kind, authorize, token, user, scope string
	basic                               bool
}

var socials = []social{
	{"facebook", "/www.facebook.com/v27.0/dialog/oauth", "/graph.facebook.com/v27.0/oauth/access_token", "/graph.facebook.com/v27.0/me", "public_profile", false},
	{"x", "/x.com/i/oauth2/authorize", "/api.x.com/2/oauth2/token", "/api.x.com/2/users/me", "users.read tweet.read", true},
	{"bitbucket", "/bitbucket.org/site/oauth2/authorize", "/bitbucket.org/site/oauth2/access_token", "/api.bitbucket.org/2.0/user", "account email", true},
}

type socialFake struct {
	*testing.T
	p   *provider
	now time.Time
}

func newSocialFake(t *testing.T) *socialFake {
	t.Helper()
	p, err := newProvider("https://fake.example", testClientID, testClientSecret, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	f := &socialFake{T: t, p: p, now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	p.now = func() time.Time { return f.now }
	return f
}

// do returns the status, the Location and the JSON body.
func (f *socialFake) do(r *http.Request) (int, string, map[string]any) {
	f.Helper()
	rec := httptest.NewRecorder()
	f.p.ServeHTTP(rec, r)
	var body map[string]any
	if raw := rec.Body.Bytes(); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.Fatalf("%s: %v", raw, err)
		}
	}
	return rec.Code, rec.Header().Get("Location"), body
}

func (f *socialFake) authorize(s social, challenge string, change func(q url.Values, h http.Header)) (int, string) {
	f.Helper()
	q := url.Values{
		"response_type": {"code"}, "client_id": {testClientID}, "redirect_uri": {testRedirect}, "scope": {s.scope},
		"state": {"state-0123456789abcdef"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
	r := httptest.NewRequestWithContext(f.Context(), http.MethodGet, s.authorize, nil)
	r.Header.Set(headerSubject, "1234567890")
	r.Header.Set(headerEmail, "main@example.com")
	r.Header.Set(headerEmailVerified, "true")
	r.Header.Set(headerName, "Some One")
	if change != nil {
		change(q, r.Header)
	}
	r.URL.RawQuery = q.Encode()
	status, location, _ := f.do(r)
	return status, location
}

func (f *socialFake) code(s social, challenge string) string {
	f.Helper()
	status, location := f.authorize(s, challenge, nil)
	to, err := url.Parse(location)
	if err != nil || status != http.StatusFound || to.Query().Get("state") != "state-0123456789abcdef" || to.Query().Get("code") == "" {
		f.Fatalf("%s authorize: %d %s, %v", s.kind, status, to, err)
	}
	if fragment := map[bool]string{true: "_=_"}[s.kind == "facebook"]; to.Fragment != fragment {
		f.Errorf("%s: fragment %q, want %q", s.kind, to.Fragment, fragment)
	}
	return to.Query().Get("code")
}

func (f *socialFake) exchange(s social, code, verifier string, change func(form url.Values, r *http.Request)) (int, map[string]any) {
	f.Helper()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {testRedirect}, "code_verifier": {verifier}}
	r := httptest.NewRequestWithContext(f.Context(), http.MethodPost, s.token, nil)
	if s.basic {
		r.SetBasicAuth(testClientID, testClientSecret)
	} else {
		form.Set("client_id", testClientID)
		form.Set("client_secret", testClientSecret)
	}
	if change != nil {
		change(form, r)
	}
	r.Body = io.NopCloser(strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, _, body := f.do(r)
	return status, body
}

func (f *socialFake) get(target, bearer string) (int, map[string]any) {
	f.Helper()
	r := httptest.NewRequestWithContext(f.Context(), http.MethodGet, target, nil)
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	status, _, body := f.do(r)
	return status, body
}

// refusal runs do and wants a refusal that is counted as reason.
func (f *socialFake) refusal(s social, what, reason string, do func() int) {
	f.Helper()
	before := f.p.stats.Refused[s.kind+"."+reason]
	if status := do(); status < 400 || f.p.stats.Refused[s.kind+"."+reason] != before+1 {
		f.Errorf("%s, %s: status %d, refused %v, want %s", s.kind, what, status, f.p.stats.Refused, reason)
	}
}

func proofOf(token, key string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(token))
	return hex.EncodeToString(m.Sum(nil))
}

// Task: TASK-0547 AC-01
func TestSocialUsers(t *testing.T) {
	f := newSocialFake(t)
	access := map[string]string{}
	for _, s := range socials {
		verifier, challenge := pkce()
		status, body := f.exchange(s, f.code(s, challenge), verifier, nil)
		token, _ := body["access_token"].(string)
		if status != http.StatusOK || token == "" || body["token_type"] != "bearer" {
			t.Fatalf("%s token: %d %v", s.kind, status, body)
		}
		access[s.kind] = token
	}
	facebook, x, bitbucket := socials[0], socials[1], socials[2]

	_, body := f.get(facebook.user+"?fields=id,name&appsecret_proof="+proofOf(access["facebook"], testClientSecret), access["facebook"])
	if body["id"] != "1234567890" || body["name"] != "Some One" {
		t.Errorf("facebook user %v", body)
	}
	f.refusal(facebook, "no proof", "appsecret_proof", func() int { status, _ := f.get(facebook.user+"?fields=id,name", access["facebook"]); return status })
	f.refusal(facebook, "the proof of another secret", "appsecret_proof", func() int {
		status, _ := f.get(facebook.user+"?fields=id,name&appsecret_proof="+proofOf(access["facebook"], "other"), access["facebook"])
		return status
	})
	if _, body := f.get(x.user, access["x"]); body["id"] != nil || body["data"].(map[string]any)["id"] != "1234567890" {
		t.Errorf("x user %v", body)
	}
	if _, body := f.get(bitbucket.user, access["bitbucket"]); body["uuid"] != "1234567890" || body["display_name"] != "Some One" {
		t.Errorf("bitbucket user %v", body)
	}
	for _, s := range socials {
		f.refusal(s, "an unknown token", "access_token", func() int { status, _ := f.get(s.user, "other"); return status })
	}

	// The primary address is on the second page unless the page is larger.
	primary := func(target string) (n int, email string, more bool) {
		_, body := f.get(target, access["bitbucket"])
		list, _ := body["values"].([]any)
		for _, e := range list {
			if entry := e.(map[string]any); entry["is_primary"] == true {
				email, _ = entry["email"].(string)
			}
		}
		_, more = body["next"]
		return len(list), email, more
	}
	if n, email, more := primary("/api.bitbucket.org/2.0/user/emails"); n != bitbucketPage || email != "" || !more {
		t.Errorf("the default page: %d addresses, primary %q, next %v", n, email, more)
	}
	if n, email, more := primary("/api.bitbucket.org/2.0/user/emails?pagelen=100"); n != bitbucketPage+1 || email != "main@example.com" || more {
		t.Errorf("a page of 100: %d addresses, primary %q, next %v", n, email, more)
	}
}

// Task: TASK-0547 AC-01
func TestSocialRefusals(t *testing.T) {
	f := newSocialFake(t)
	for i, s := range socials {
		verifier, challenge := pkce()
		for reason, change := range map[string]func(url.Values, http.Header){
			"response_type": func(q url.Values, _ http.Header) { q.Set("response_type", "token") },
			"client_id":     func(q url.Values, _ http.Header) { q.Set("client_id", "other") },
			"redirect_uri":  func(q url.Values, _ http.Header) { q.Set("redirect_uri", "not a url") },
			"state":         func(q url.Values, _ http.Header) { q.Del("state") },
			"scope":         func(q url.Values, _ http.Header) { q.Set("scope", s.scope+" more") },
			"pkce":          func(q url.Values, _ http.Header) { q.Del("code_challenge") },
			"no_end_user":   func(_ url.Values, h http.Header) { h.Del(headerSubject) },
		} {
			f.refusal(s, "authorize", reason, func() int { status, _ := f.authorize(s, challenge, change); return status })
		}

		exchange := func(code string, change func(url.Values, *http.Request)) func() int {
			return func() int { status, _ := f.exchange(s, code, verifier, change); return status }
		}
		used := f.code(s, challenge)
		if status := exchange(used, nil)(); status != http.StatusOK {
			t.Fatalf("%s: %d", s.kind, status)
		}
		f.refusal(s, "a used code", "code", exchange(used, nil))
		f.refusal(s, "an unknown code", "code", exchange("other", nil))
		f.refusal(s, "the code of another provider", "code", exchange(f.code(socials[(i+1)%len(socials)], challenge), nil))
		f.refusal(s, "another redirect address", "redirect_uri", exchange(f.code(s, challenge), func(form url.Values, _ *http.Request) {
			form.Set("redirect_uri", testRedirect+"/other")
		}))
		wrong := func(form url.Values, _ *http.Request) { form.Set("code_verifier", strings.Repeat("a", 43)) }
		if s.kind == "x" {
			f.refusal(s, "another verifier", "pkce_verifier", exchange(f.code(s, challenge), wrong))
		} else if status := exchange(f.code(s, challenge), wrong)(); status != http.StatusOK {
			t.Errorf("%s checks PKCE, which its documentation does not say: %d", s.kind, status)
		}
		f.refusal(s, "a wrong client secret", "client_auth", exchange(f.code(s, challenge), func(form url.Values, r *http.Request) {
			if s.basic {
				r.SetBasicAuth(testClientID, "other")
			} else {
				form.Set("client_secret", "other")
			}
		}))
		if s.basic {
			f.refusal(s, "the client in the form", "client_basic", exchange(f.code(s, challenge), func(form url.Values, r *http.Request) {
				r.Header.Del("Authorization")
				form.Set("client_id", testClientID)
				form.Set("client_secret", testClientSecret)
			}))
		}

		// A code of X lives for 30 seconds, the others for a minute.
		late := f.code(s, challenge)
		f.now = f.now.Add(xCodeTTL + time.Second)
		if s.kind == "x" {
			f.refusal(s, "a late code", "code", exchange(late, nil))
		} else if status := exchange(late, nil)(); status != http.StatusOK {
			t.Errorf("%s: a code after 31 seconds: %d", s.kind, status)
		}
	}
	// The error of Facebook is an object, those of the others are strings.
	for _, s := range socials {
		_, body := f.exchange(s, "other", "", nil)
		if _, object := body["error"].(map[string]any); object != (s.kind == "facebook") {
			t.Errorf("%s: error %v", s.kind, body)
		}
	}
}
