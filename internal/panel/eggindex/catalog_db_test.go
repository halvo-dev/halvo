package eggindex_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// TestCatalogDefaultURLAfterReAdd (review B2): deleting the seeded default
// source and adding its URL again gives a source with a new ID; it still
// needs the catalog signature, also under another spelling of the URL,
// while the same unsigned index on another URL stays an unsigned source.
// The panel also refuses a signed default index valid for over 30 days
// (review S1).
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCatalogDefaultURLAfterReAdd(t *testing.T) {
	const defaultURL = "https://example.com/catalog/index.json"
	eggindex.SetDefaultURLForTest(t, defaultURL)

	var mu sync.Mutex
	files := map[string][]byte{}
	serve := func(p string, data []byte) {
		mu.Lock()
		defer mu.Unlock()
		files[p] = data
	}
	web := paneltest.NewFakeWeb(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		data, ok := files[path.Clean(r.URL.Path)]
		mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	web.PublicHost()
	key := releasetest.NewKey(t)
	p := paneltest.New(t, paneltest.Options{EggFetch: web.Config, EggIndexChecker: catalogChecker(t, key.PublicKey())})
	admin := p.Login(p.CreateUser("root", true))
	do := func(method, path string, body any) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: method, Path: path, Cookie: admin, Body: body})
	}
	add := func(name, url string) string {
		t.Helper()
		res := do(http.MethodPost, "/api/application/egg-index/sources", map[string]any{"name": name, "url": url})
		if res.Status != http.StatusCreated {
			t.Fatalf("add %s: %d %s", url, res.Status, res.Body)
		}
		var s struct {
			ID      string `json:"id"`
			Default bool   `json:"default"`
		}
		res.JSON(t, &s)
		if s.ID == eggindex.DefaultSourceID {
			t.Fatalf("re-added source kept the seeded ID")
		}
		if want := eggindex.IsDefaultURL(url); s.Default != want {
			t.Fatalf("%s: default = %v, want %v", url, s.Default, want)
		}
		return s.ID
	}
	refresh := func(id string) eggindex.Source {
		t.Helper()
		s, err := p.App.EggIndex.Refresh(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	wantRefused := func(s eggindex.Source, code string) {
		t.Helper()
		if s.State != eggindex.StateInvalid || s.ErrorCode == nil || *s.ErrorCode != code || s.EggCount != 0 {
			t.Fatalf("%s: %+v, want invalid %s without eggs", s.URL, s, code)
		}
	}

	now := p.Clock.Now()
	doc := index(t, now, now.Add(48*time.Hour))
	serve("/catalog/index.json", doc)
	serve("/mirror/index.json", doc)

	if res := do(http.MethodDelete, "/api/application/egg-index/sources/"+eggindex.DefaultSourceID, nil); res.Status != http.StatusNoContent {
		t.Fatalf("delete the default source: %d %s", res.Status, res.Body)
	}
	readded := add("Halvo again", defaultURL)
	wantRefused(refresh(readded), "signature_invalid")
	variant := add("Halvo spelled otherwise", "https://example.com:443/catalog/./index.json")
	wantRefused(refresh(variant), "signature_invalid")

	mirror := add("Mirror", "https://example.com/mirror/index.json")
	if s := refresh(mirror); s.State != eggindex.StateUnsigned || s.EggCount != 1 {
		t.Fatalf("unsigned index on another URL: %+v", s)
	}

	serve("/catalog/index.json.sigs", key.Sign(doc))
	if s := refresh(readded); s.State != eggindex.StateSigned || s.EggCount != 1 {
		t.Fatalf("signed default index: %+v", s)
	}

	issued := now.Add(-time.Hour)
	long := index(t, issued, issued.Add(30*24*time.Hour+time.Second))
	serve("/catalog/index.json", long)
	serve("/catalog/index.json.sigs", key.Sign(long))
	if s := refresh(variant); s.State != eggindex.StateInvalid || s.ErrorCode == nil || *s.ErrorCode != "index_validity_too_long" {
		t.Fatalf("signed index valid for over 30 days: %+v", s)
	}
}

func index(t *testing.T, issued, expires time.Time) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"schema": 1, "issued_at": issued.UTC().Format(time.RFC3339), "expires_at": expires.UTC().Format(time.RFC3339),
		"eggs": []map[string]any{{"id": "paper", "name": "Paper", "description": "d", "tags": []string{"minecraft"},
			"egg_url": "https://example.com/eggs/paper.json", "sha256": "0000000000000000000000000000000000000000000000000000000000000000", "format": "PLCN_v3"}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
