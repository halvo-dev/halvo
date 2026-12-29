package i18n_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"testing"

	"go.yaml.in/yaml/v4"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/setup"
)

// notLanguages look like a language of Halvo, but are none of its codes.
var notLanguages = []string{"", "xx", "FR", "de-AT", "pt_BR", "pt-br", "zh", "en,de"}

// languageEnums collects every enum of a contract that has English and German.
func languageEnums(node any, path string, found map[string][]string) {
	switch n := node.(type) {
	case map[string]any:
		if enum, ok := n["enum"].([]any); ok {
			var values []string
			for _, v := range enum {
				if s, ok := v.(string); ok {
					values = append(values, s)
				}
			}
			if slices.Contains(values, "en") && slices.Contains(values, "de") {
				found[path] = values
			}
		}
		for k, v := range n {
			languageEnums(v, path+"/"+k, found)
		}
	case []any:
		for _, v := range n {
			languageEnums(v, path+"/-", found)
		}
	}
}

// The contract repeats the list in each schema with a language; the settings
// catalog has it once more.
//
// Task: TASK-0672 AC-03
func TestLocalesMatchTheContract(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/openapi/panel.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	languageEnums(doc, "", found)
	for _, schema := range []string{"Account", "AccountUpdate", "AdminUser", "AdminUserPreferencesUpdate", "SetupStepUpdate"} {
		if _, ok := found["/components/schemas/"+schema+"/properties/language"]; !ok {
			t.Errorf("%s has no list of languages", schema)
		}
	}
	d, ok := gensettings.Describe(gensettings.AppDefaultLocale)
	if !ok {
		t.Fatal("no app.default_locale")
	}
	found["contracts/settings.yaml app.default_locale"] = d.Values
	for path, values := range found {
		if !slices.Equal(values, i18n.Locales) {
			t.Errorf("%s has %v, want %v", path, values, i18n.Locales)
		}
	}
}

// Every language can be stored and read back wherever a language is stored:
// for the own account, for another user, in the setup and as the default
// language. Anything else is refused and changes nothing.
//
// Task: TASK-0672 AC-01
func TestEveryLanguageIsStored(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.SudoLogin(p.CreateUser("lang-root", true))
	user := p.CreateUser("lang-user", false)
	other := p.CreateUser("lang-other", false)
	session, otherSession := p.Login(user), p.Login(other)

	// The setup answers only over TLS.
	overTLS := httptest.NewUnstartedServer(p.App.Handler)
	overTLS.Config.ErrorLog = log.New(io.Discard, "", 0)
	overTLS.StartTLS()
	t.Cleanup(overTLS.Close)
	// A new setup in the finished panel.
	if _, err := p.Pool.Exec(ctx, `UPDATE setup.state SET completed_at = NULL, steps = '{}'`); err != nil {
		t.Fatal(err)
	}
	code, _, err := p.App.Setup.IssueCode(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := p.App.Setup.CreateSession(ctx, code, netip.MustParseAddr("192.0.2.50"))
	if err != nil {
		t.Fatal(err)
	}

	language := func(cookie, path string) string {
		t.Helper()
		var body struct {
			Language string `json:"language"`
		}
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
		res.JSON(t, &body)
		return body.Language
	}
	defaultLocale := func() string {
		t.Helper()
		l, err := p.App.Settings.String(ctx, nil, gensettings.AppDefaultLocale)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	places := []struct {
		name  string
		write func(string) paneltest.Response
		read  func() string
	}{
		{"account", func(l string) paneltest.Response {
			return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: session, Body: map[string]any{"language": l}})
		}, func() string { return language(session, "/api/client/account") }},
		{"another user", func(l string) paneltest.Response {
			return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/users/" + other.ID + "/preferences", Cookie: root, Body: map[string]any{"language": l}})
		}, func() string { return language(otherSession, "/api/client/account") }},
		{"default language", func(l string) paneltest.Response {
			return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: root, Body: map[string]any{"values": map[string]any{"app.default_locale": l}}})
		}, defaultLocale},
		{"setup", func(l string) paneltest.Response {
			if _, err := p.Pool.Exec(ctx, `UPDATE setup.state SET steps = '{}'`); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(map[string]any{"action": "complete", "language": l})
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, overTLS.URL+"/api/setup/steps/language", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Cookie", setup.CookieName+"="+token.Reveal())
			res, err := overTLS.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			answer, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			return paneltest.Response{Status: res.StatusCode, Body: answer}
		}, defaultLocale},
	}
	for _, place := range places {
		for _, l := range i18n.Locales {
			if res := place.write(l); res.Status >= http.StatusMultipleChoices {
				t.Errorf("%s: %s: %d %s", place.name, l, res.Status, res.Body)
			} else if got := place.read(); got != l {
				t.Errorf("%s: stored %q, want %q", place.name, got, l)
			}
		}
		before := place.read()
		for _, l := range notLanguages {
			if res := place.write(l); res.Status != http.StatusUnprocessableEntity {
				t.Errorf("%s: %q: %d %s", place.name, l, res.Status, res.Body)
			}
		}
		if got := place.read(); got != before {
			t.Errorf("%s: a refused language changed %q to %q", place.name, before, got)
		}
	}
}
