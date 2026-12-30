package coretest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/shared/clientip"
)

// Fixture is one recorded request with its answer. The recordings have the
// keys of an object in alphabetical order, so two bodies are compared as
// values.
type Fixture struct {
	Case     string `json:"case"`
	Panel    string `json:"dialect"` // with its version
	ID       string `json:"id"`      // of the route
	ErrorRow string `json:"error_row"`
	Request  struct {
		Method   string          `json:"method"`
		Path     string          `json:"path"`
		Query    string          `json:"query"`
		Body     json.RawMessage `json:"body"`
		BodyText *string         `json:"body_text"`
	} `json:"request"`
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    any               `json:"body"`
		// BodyText is a body that is no JSON.
		BodyText *string `json:"body_text"`
	} `json:"response"`
}

// Dialect is the one of the panel that answered.
func (f Fixture) Dialect() compat.Dialect {
	if strings.HasPrefix(f.Panel, "pelican") {
		return compat.Pelican
	}
	return compat.Pterodactyl
}

// Name is the dialect, the route and the case: "pelican A04/email-taken".
func (f Fixture) Name() string { return f.Dialect().String() + " " + f.ID + "/" + f.Case }

// Key is a key of the dialect for the API of the request.
func (f Fixture) Key() string {
	client := strings.HasPrefix(f.Request.Path, "/api/client")
	return map[bool]map[compat.Dialect]string{
		true: {compat.Pterodactyl: "ptlc_", compat.Pelican: "pacc_"}, false: {compat.Pterodactyl: "ptla_", compat.Pelican: "papp_"},
	}[client][f.Dialect()] + KeyChars
}

// Fixtures returns every recorded request. A package whose tests read them
// needs an entry in outsideReads of tools/ci/testselect/rules.go.
func Fixtures(t testing.TB) []Fixture {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repository(t), "test", "compat", "testdata", "*", "*", "*.json"))
	if err != nil || len(files) < 500 {
		t.Fatalf("%d fixtures: %v", len(files), err)
	}
	out := make([]Fixture, len(files))
	for i, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // a fixture of this repository
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &out[i]); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	return out
}

// repository is the directory of the module: a test runs in the one of its
// package.
func repository(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the package")
		}
		dir = parent
	}
}

// FixtureOf returns the one with the name.
func FixtureOf(t testing.TB, name string) Fixture {
	t.Helper()
	all := Fixtures(t)
	i := slices.IndexFunc(all, func(f Fixture) bool { return f.Name() == name })
	if i < 0 {
		t.Fatalf("no fixture %s", name)
	}
	return all[i]
}

// Replay sends the recorded request to an API whose handler of the route is
// answer, for a key that holds everything. change adapts the world first.
func (f Fixture) Replay(t testing.TB, answer core.HandlerFunc, change func(*World)) *httptest.ResponseRecorder {
	t.Helper()
	w := NewWorld()
	if answer != nil && w.Config.Handlers[f.ID] != nil {
		w.Config.Handlers[f.ID] = answer
	}
	w.Config.PublicURL = func(context.Context) (*url.URL, error) {
		return url.Parse("http://" + f.Dialect().String() + ".example.com")
	}
	kind := auth.KeyApplication
	if strings.HasPrefix(f.Request.Path, "/api/client") {
		kind = auth.KeyAccount
	}
	w.Hold(kind, permissions.All()...)
	if rest, ok := strings.CutPrefix(f.Request.Path, "/api/client/servers/"); ok {
		reference, _, _ := strings.Cut(rest, "/")
		w.Server.ID = "srv_" + reference
	}
	if change != nil {
		change(w)
	}
	api, err := core.New(w.Config)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(f.Request.Body)
	if f.Request.BodyText != nil {
		body = []byte(*f.Request.BodyText)
	}
	r := httptest.NewRequestWithContext(t.Context(), f.Request.Method, f.Request.Path, bytes.NewReader(body))
	r.URL.RawQuery = f.Request.Query
	r.Header.Set("Authorization", "Bearer "+f.Key())
	if len(body) > 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	if w.Client.IsValid() {
		r = r.WithContext(clientip.WithClientIP(r.Context(), clientip.ClientIP{Client: w.Client, Peer: w.Client}))
	}
	res := NewRecorder()
	api.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Errorf("%s reached the native API", f.Name())
	})).ServeHTTP(res, r)
	return res.ResponseRecorder
}

// stricter are the fields that the contract requires and the original panel
// did not miss in a refused request: a schedule has no default for them.
var stricter = map[string]string{"pterodactyl C42/validation": "month"}

// Recorded compares an answer with the recording. Halvo names its own code of
// an error besides.
func (f Fixture) Recorded(t testing.TB, res *httptest.ResponseRecorder) {
	t.Helper()
	if text := f.Response.BodyText; text != nil || f.Response.Body == nil {
		if text == nil {
			text = new("")
		}
		if res.Code != f.Response.Status || res.Body.String() != *text || res.Header().Get("Content-Type") != f.Response.Headers["content-type"] {
			t.Errorf("%s: %d %s\n%s\nwant %d %s\n%s", f.Name(), res.Code, res.Header().Get("Content-Type"), res.Body, f.Response.Status, f.Response.Headers["content-type"], *text)
		}
		return
	}
	var got any
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Errorf("%s: %d %q: %v", f.Name(), res.Code, res.Body, err)
		return
	}
	if body, ok := got.(map[string]any); ok {
		list, _ := body["errors"].([]any)
		for _, e := range list {
			entry := e.(map[string]any)
			meta := entry["meta"].(map[string]any)
			if delete(meta, "halvo_code"); len(meta) == 0 {
				delete(entry, "meta")
			}
		}
		if field := stricter[f.Name()]; field != "" {
			rest := slices.DeleteFunc(slices.Clone(list), func(e any) bool { return e.(map[string]any)["meta"].(map[string]any)["source_field"] == field })
			if len(rest) != len(list)-1 {
				t.Errorf("%s: %s is not refused", f.Name(), field)
			}
			body["errors"] = rest
		}
	}
	if res.Code != f.Response.Status || !reflect.DeepEqual(got, f.Response.Body) || res.Header().Get("Content-Type") != f.Response.Headers["content-type"] {
		want, _ := json.Marshal(f.Response.Body)
		t.Errorf("%s: %d %s\n%s\nwant %d %s\n%s", f.Name(), res.Code, res.Header().Get("Content-Type"), res.Body, f.Response.Status, f.Response.Headers["content-type"], want)
	}
}
