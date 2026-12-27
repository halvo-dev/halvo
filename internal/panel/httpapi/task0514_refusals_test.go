package httpapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// The panel cannot act on the avatar settings and on reCAPTCHA yet: every value
// for their keys and the captcha kind recaptcha are 422 with one field error
// per key, and nothing of the update is saved. Only null, which clears a key,
// is accepted. The root-only rule still comes first, and the other captcha
// kinds stay available.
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

	// Values of each key, in the order of the field errors.
	const secretValue = "planted-recaptcha-secret"
	set := []struct {
		key    string
		values []any
	}{
		{"app.avatars.provider", []any{"initials", "gravatar", "uiavatars"}},
		{"app.avatars.upload", []any{true, false}},
		{"auth.captcha", []any{"recaptcha"}},
		{"auth.recaptcha.secret_key", []any{secretValue, ""}},
		{"auth.recaptcha.site_key", []any{"site-key", ""}},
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
	if got := patch(sudo, map[string]any{"app.avatars.upload": nil, "auth.recaptcha.site_key": "site-key"}); !refusesField(got, "/values/auth.recaptcha.site_key") {
		t.Errorf("clearing one key and setting another: %d %s, want 422 for the second", got.Status, got.Body)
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

// What a newer version stored can be cleared after a rollback, so that no
// secret stays behind that nobody can remove. That includes the integrations
// of TASK-0512; only their telemetry switch is refused with null too.
//
// Task: TASK-0514 AC-03 AC-05
func TestTASK0514LeftoversCanBeCleared(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	leftovers := map[string]any{
		"app.avatars.provider": "gravatar", "app.avatars.upload": true, "auth.captcha": "recaptcha", "auth.recaptcha.secret_key": "planted-recaptcha-secret",
		"auth.recaptcha.site_key": "site-key", "integrations.paste.token": "planted-paste-token", "integrations.paste.url": "https://paste.example.com",
	}
	changes, cleared := map[string]settings.Change{}, map[string]any{}
	for key, value := range leftovers {
		changes[key], cleared[key] = settings.Change{Value: value}, nil
	}
	if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, changes); err != nil {
		t.Fatal(err)
	}
	stored := func() (n int) {
		t.Helper()
		if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM platform.settings WHERE key LIKE 'app.avatars.%' OR key LIKE 'auth.%captcha%' OR key LIKE 'integrations.%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := stored(); n != len(leftovers) {
		t.Fatalf("%d rows stored, want %d", n, len(leftovers))
	}
	patch := func(cookie string, values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Body: map[string]any{"values": values}})
	}
	if got := patch(cookie, cleared); got.Status != http.StatusForbidden || got.Code() != string(apierrors.SudoRequired) {
		t.Errorf("clearing without sudo: %d %s, want sudo_required", got.Status, got.Body)
	}
	if got := patch(sudo, map[string]any{"integrations.telemetry.enabled": nil}); !refusesField(got, "/values/integrations.telemetry.enabled") {
		t.Errorf("clearing the telemetry switch: %d %s, want 422", got.Status, got.Body)
	}
	got := patch(sudo, cleared)
	if n := stored(); got.Status != http.StatusOK || n != 0 {
		t.Fatalf("clearing: %d %s, %d rows left; want 200 and none", got.Status, got.Body, n)
	}
	var list struct {
		Data []struct {
			Key      string `json:"key"`
			HasValue bool   `json:"has_value"`
			Source   string `json:"source"`
		} `json:"data"`
	}
	got.JSON(t, &list)
	for _, s := range list.Data {
		if _, leftover := leftovers[s.Key]; leftover && s.Source != "default" {
			t.Errorf("%s after clearing: source %s", s.Key, s.Source)
		}
		if s.Key == "auth.recaptcha.secret_key" && s.HasValue {
			t.Error("the secret key still has a value")
		}
	}
}

// A panel that starts with a stored captcha kind of a newer version keeps
// asking for a captcha: a proof of work, which needs no key and no third party.
// It says so once in its log, without the value of a secret.
//
// Task: TASK-0514 AC-03 AC-05
func TestTASK0514StoredRecaptchaAsksForAProofOfWork(t *testing.T) {
	url := paneltest.DatabaseURL(t)
	if _, err := paneltest.PoolFor(t, url).Exec(context.Background(), `INSERT INTO platform.settings (key, value, updated_at)
		VALUES ('auth.captcha', '"recaptcha"', now()), ('auth.captcha.pow_difficulty', '16', now()), ('auth.recaptcha.site_key', '"planted-site-key"', now())`); err != nil {
		t.Fatal(err)
	}
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	if log := p.Logs.String(); strings.Count(log, "sign-in asks for a proof of work instead") != 1 || strings.Count(log, `"setting":"auth.captcha"`) != 1 || strings.Contains(log, "planted") {
		t.Errorf("start log, want one warning about auth.captcha without a key:\n%s", log)
	}

	user := p.CreateUser("player", false)
	login := func(captcha map[string]any) paneltest.Response {
		body := map[string]any{"identifier": user.Username, "password": user.Password}
		if captcha != nil {
			body["captcha"] = captcha
		}
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: body})
	}
	if got := login(nil); got.Status != http.StatusUnprocessableEntity || got.Code() != string(apierrors.CaptchaFailed) || sessionCookie(got) != "" {
		t.Errorf("login without a captcha: %d %s, want 422 captcha_failed", got.Status, got.Body)
	}
	var challenge struct {
		Kind       string `json:"kind"`
		Challenge  string `json:"challenge"`
		Difficulty int    `json:"difficulty"`
	}
	p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/captcha?purpose=login"}).JSON(t, &challenge)
	raw, err := base64.RawURLEncoding.DecodeString(challenge.Challenge)
	if err != nil || challenge.Kind != "pow" || len(raw) < auth.PowChallengeLen {
		t.Fatalf("challenge %+v: %v", challenge, err)
	}
	nonce := base64.RawURLEncoding.EncodeToString(auth.SolvePow(raw[:auth.PowChallengeLen], challenge.Difficulty))
	if got := login(map[string]any{"kind": "pow", "challenge": challenge.Challenge, "nonce": nonce}); got.Status != http.StatusOK || sessionCookie(got) == "" {
		t.Errorf("login with a proof of work: %d %s, want 200", got.Status, got.Body)
	}
}

// The new provider kinds are stored disabled (TASK-0547), so no login page
// offers them; a captcha solution of the new kind is refused before the password
// is looked at.
//
// Task: TASK-0514 AC-03, TASK-0547 AC-01
func TestTASK0514Kinds(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	const providers = "/api/application/identity-providers"
	create := func(kind string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: providers, Cookie: sudo, Body: map[string]any{"kind": kind, "name": "Provider", "client_id": "client", "client_secret": "planted-client-secret"}})
	}
	kinds := []string{"facebook", "x", "bitbucket"}
	for _, kind := range kinds {
		got := create(kind)
		if got.Status != http.StatusCreated {
			t.Errorf("%s: %d %s, want 201", kind, got.Status, got.Body)
		}
		if bytes.Contains(got.Body, []byte("planted-client-secret")) {
			t.Errorf("%s: the answer repeats the client secret", kind)
		}
	}
	type provider struct {
		Kind    string `json:"kind"`
		Enabled bool   `json:"enabled"`
	}
	var stored struct {
		Data []provider `json:"data"`
	}
	list := p.Do(paneltest.Request{Method: http.MethodGet, Path: providers, Cookie: sudo})
	list.JSON(t, &stored)
	if len(stored.Data) != len(kinds) || slices.ContainsFunc(stored.Data, func(s provider) bool { return s.Enabled || !slices.Contains(kinds, s.Kind) }) {
		t.Errorf("stored providers: %+v, want the three kinds, disabled", stored.Data)
	}
	if bytes.Contains(list.Body, []byte("planted-client-secret")) {
		t.Error("the list shows a client secret")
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
