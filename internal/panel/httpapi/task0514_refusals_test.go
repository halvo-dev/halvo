package httpapi_test

import (
	"bytes"
	"net/http"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The panel cannot act on the avatar settings and on reCAPTCHA yet: every
// change of their keys and the captcha kind recaptcha are 422 with one field
// error per key, and nothing of the update is saved. The root-only rule still
// comes first, and the other captcha kinds stay available.
//
// Task: TASK-0514 AC-03 AC-05
func TestTASK0514SettingsAreRefused(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	patch := func(cookie string, values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Body: map[string]any{"values": values}})
	}
	list := func() paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings", Cookie: cookie})
	}
	before := list()

	// Every value of each key, in the order of the field errors.
	const secretValue = "planted-recaptcha-secret"
	set := []struct {
		key    string
		values []any
	}{
		{"app.avatars.provider", []any{"initials", "gravatar", "uiavatars", nil}},
		{"app.avatars.upload", []any{true, false, nil}},
		{"auth.captcha", []any{"recaptcha"}},
		{"auth.recaptcha.secret_key", []any{secretValue, "", nil}},
		{"auth.recaptcha.site_key", []any{"site-key", "", nil}},
	}
	all, pointers := map[string]any{}, []string(nil)
	for _, s := range set {
		pointer := "/values/" + s.key
		all[s.key], pointers = s.values[0], append(pointers, pointer)
		if got := patch(cookie, map[string]any{s.key: s.values[0]}); got.Status != http.StatusForbidden || got.Code() != string(apierrors.SudoRequired) {
			t.Errorf("%s without sudo: %d %s, want sudo_required", s.key, got.Status, got.Body)
		}
		for _, value := range s.values {
			for name, values := range map[string]map[string]any{"alone": {s.key: value}, "with another": {s.key: value, "app.name": "Renamed"}} {
				got := patch(sudo, values)
				if !refusesField(got, pointer) {
					t.Errorf("%s = %v %s: %d %s, want 422 validation_failed for the key", s.key, value, name, got.Status, got.Body)
				}
				if bytes.Contains(got.Body, []byte(secretValue)) {
					t.Errorf("%s: the answer repeats the secret", s.key)
				}
			}
		}
	}
	if got := patch(sudo, all); !refusesField(got, pointers...) {
		t.Errorf("all: %d %s, want one field error per key", got.Status, got.Body)
	}
	if after := list(); after.Status != http.StatusOK || !bytes.Equal(before.Body, after.Body) {
		t.Errorf("a refused update changed the settings:\nbefore %s\nafter  %s", before.Body, after.Body)
	}
	for _, kind := range []any{"pow", "off", nil} {
		if got := patch(sudo, map[string]any{"auth.captcha": kind}); got.Status != http.StatusOK {
			t.Errorf("auth.captcha = %v: %d %s, want 200", kind, got.Status, got.Body)
		}
	}
}

// The new provider kinds are refused at /kind and nothing is stored, so no
// login page offers them; a captcha solution of the new kind is refused before
// the password is looked at.
//
// Task: TASK-0514 AC-03
func TestTASK0514KindsAreRefused(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	const providers = "/api/application/identity-providers"
	create := func(kind string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: providers, Cookie: sudo, Body: map[string]any{"kind": kind, "name": "Provider", "client_id": "client", "client_secret": "planted-client-secret"}})
	}
	for _, kind := range []string{"facebook", "x", "bitbucket"} {
		got := create(kind)
		if !refusesField(got, "/kind") {
			t.Errorf("%s: %d %s, want 422 validation_failed at /kind", kind, got.Status, got.Body)
		}
		if bytes.Contains(got.Body, []byte("planted-client-secret")) {
			t.Errorf("%s: the answer repeats the client secret", kind)
		}
	}
	var stored struct {
		Data []struct {
			Kind string `json:"kind"`
		} `json:"data"`
	}
	p.Do(paneltest.Request{Method: http.MethodGet, Path: providers, Cookie: sudo}).JSON(t, &stored)
	if len(stored.Data) != 0 {
		t.Errorf("stored providers: %+v", stored.Data)
	}
	if got := create("github"); got.Status != http.StatusCreated {
		t.Errorf("github: %d %s, want 201", got.Status, got.Body)
	}

	login := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]any{
		"identifier": root.Username, "password": root.Password, "captcha": map[string]any{"kind": "recaptcha", "token": "token"},
	}})
	if !refusesField(login, "/captcha/kind") || sessionCookie(login) != "" {
		t.Errorf("login with a reCAPTCHA token: %d %s, want 422 validation_failed at /captcha/kind", login.Status, login.Body)
	}
}
