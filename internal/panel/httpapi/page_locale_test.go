package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// SPEC-0013 D16 (TASK-0124): a page load carries Accept-Language, then
// app.default_locale, as its document language; the SPA applies the
// account language and a stored choice on top (TASK-0125).
func TestPageLocale(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	lang := func(acceptLanguage string) string {
		t.Helper()
		req := paneltest.Request{Method: http.MethodGet, Path: "/servers"}
		if acceptLanguage != "" {
			req.Headers = map[string]string{"Accept-Language": acceptLanguage}
		}
		res := p.Do(req)
		body := string(res.Body)
		i := strings.Index(body, `<html lang="`)
		if res.Status != http.StatusOK || i < 0 || res.Header.Get("Vary") == "" {
			t.Fatalf("%d %v %s", res.Status, res.Header, body)
		}
		rest := body[i+len(`<html lang="`):]
		return rest[:strings.IndexByte(rest, '"')]
	}
	if got := lang(""); got != "en" {
		t.Fatalf("default: %s", got)
	}
	if got := lang("de-AT,de;q=0.9,en;q=0.5"); got != "de" {
		t.Fatalf("Accept-Language: %s", got)
	}
	if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"app.default_locale": {Value: "de"}}); err != nil {
		t.Fatal(err)
	}
	if got := lang(""); got != "de" {
		t.Fatalf("instance default: %s", got)
	}
	// Hindi is no language of Halvo; i18n's own tests have one without translations.
	if got := lang("hi"); got != "de" {
		t.Fatalf("unsupported Accept-Language: %s", got)
	}
	if got := lang("pt-BR, de;q=0.5"); got != "pt-BR" {
		t.Fatalf("a machine-translated language: %s", got)
	}
	if got := lang("en-US"); got != "en" {
		t.Fatalf("Accept-Language over the default: %s", got)
	}
}
