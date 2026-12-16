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

// catalogDefaultURL stands in for Halvo's index in the database tests: the
// fake web's certificate is for example.com only.
const catalogDefaultURL = "https://example.com/catalog/index.json"

// catalogEnv is a panel whose egg index fetches go to a local TLS server
// and whose checker trusts one throwaway catalog key.
type catalogEnv struct {
	t     *testing.T
	p     *paneltest.Panel
	key   *releasetest.Key
	admin string
	mu    sync.Mutex
	files map[string][]byte
}

func newCatalogEnv(t *testing.T) *catalogEnv {
	t.Helper()
	eggindex.SetDefaultURLForTest(t, catalogDefaultURL)
	e := &catalogEnv{t: t, files: map[string][]byte{}, key: releasetest.NewKey(t)}
	web := paneltest.NewFakeWeb(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		data, ok := e.files[path.Clean(r.URL.Path)]
		e.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	web.PublicHost()
	e.p = paneltest.New(t, paneltest.Options{EggFetch: web.Config, EggIndexChecker: catalogChecker(t, e.key.PublicKey())})
	e.admin = e.p.Login(e.p.CreateUser("root", true))
	return e
}

func (e *catalogEnv) serve(p string, data []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.files[p] = data
}

func (e *catalogEnv) do(method, path string, body any) paneltest.Response {
	e.t.Helper()
	return e.p.Do(paneltest.Request{Method: method, Path: path, Cookie: e.admin, Body: body})
}

type sourceJSON struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Default bool   `json:"default"`
}

// add creates a source through the API and checks its default flag.
func (e *catalogEnv) add(name, url string) string {
	e.t.Helper()
	res := e.do(http.MethodPost, "/api/application/egg-index/sources", map[string]any{"name": name, "url": url})
	if res.Status != http.StatusCreated {
		e.t.Fatalf("add %s: %d %s", url, res.Status, res.Body)
	}
	var s sourceJSON
	res.JSON(e.t, &s)
	if s.ID == eggindex.DefaultSourceID {
		e.t.Fatalf("re-added source kept the seeded ID")
	}
	if want := eggindex.IsDefaultURL(url); s.Default != want {
		e.t.Fatalf("%s: default = %v, want %v", url, s.Default, want)
	}
	return s.ID
}

// listed returns the source id as the API lists it.
func (e *catalogEnv) listed(id string) sourceJSON {
	e.t.Helper()
	res := e.do(http.MethodGet, "/api/application/egg-index/sources", nil)
	if res.Status != http.StatusOK {
		e.t.Fatalf("list sources: %d %s", res.Status, res.Body)
	}
	var out struct{ Data []sourceJSON }
	res.JSON(e.t, &out)
	for _, s := range out.Data {
		if s.ID == id {
			return s
		}
	}
	e.t.Fatalf("source %s not listed", id)
	return sourceJSON{}
}

func (e *catalogEnv) refresh(id string) eggindex.Source {
	e.t.Helper()
	s, err := e.p.App.EggIndex.Refresh(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *catalogEnv) deleteSeed() {
	e.t.Helper()
	if res := e.do(http.MethodDelete, "/api/application/egg-index/sources/"+eggindex.DefaultSourceID, nil); res.Status != http.StatusNoContent {
		e.t.Fatalf("delete the default source: %d %s", res.Status, res.Body)
	}
}

func wantRefused(t *testing.T, s eggindex.Source, code string) {
	t.Helper()
	if s.State != eggindex.StateInvalid || s.ErrorCode == nil || *s.ErrorCode != code || s.EggCount != 0 {
		t.Fatalf("%s: %+v, want invalid %s without eggs", s.URL, s, code)
	}
}

// TestCatalogDefaultURLAfterReAdd (review B2): deleting the seeded default
// source and adding its URL again gives a source with a new ID; it still
// needs the catalog signature, also under another spelling of the URL,
// while the same unsigned index on another URL stays an unsigned source.
// The panel also refuses a signed default index valid for over 30 days
// (review S1).
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCatalogDefaultURLAfterReAdd(t *testing.T) {
	e := newCatalogEnv(t)
	now := e.p.Clock.Now()
	doc := index(t, now, now.Add(48*time.Hour))
	e.serve("/catalog/index.json", doc)
	e.serve("/mirror/index.json", doc)

	e.deleteSeed()
	readded := e.add("Halvo again", catalogDefaultURL)
	wantRefused(t, e.refresh(readded), "signature_invalid")
	variant := e.add("Halvo spelled otherwise", "https://example.com:443/catalog/./index.json")
	wantRefused(t, e.refresh(variant), "signature_invalid")

	mirror := e.add("Mirror", "https://example.com/mirror/index.json")
	if s := e.refresh(mirror); s.State != eggindex.StateUnsigned || s.EggCount != 1 {
		t.Fatalf("unsigned index on another URL: %+v", s)
	}

	e.serve("/catalog/index.json.sigs", e.key.Sign(doc))
	if s := e.refresh(readded); s.State != eggindex.StateSigned || s.EggCount != 1 {
		t.Fatalf("signed default index: %+v", s)
	}

	issued := now.Add(-time.Hour)
	long := index(t, issued, issued.Add(30*24*time.Hour+time.Second))
	e.serve("/catalog/index.json", long)
	e.serve("/catalog/index.json.sigs", e.key.Sign(long))
	if s := e.refresh(variant); s.State != eggindex.StateInvalid || s.ErrorCode == nil || *s.ErrorCode != "index_validity_too_long" {
		t.Fatalf("signed index valid for over 30 days: %+v", s)
	}
}

// TestCatalogStoredNonCanonicalURL (coordinator follow-up to the
// re-review): adding a source with a non-canonical authority is refused
// (422), but a source stored before that rule keeps working: it is
// fetched in its canonical form, and when that is the default URL it is
// listed as the default and needs the catalog signature. A stored URL
// that cannot be made canonical fails with url_invalid.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestCatalogStoredNonCanonicalURL(t *testing.T) {
	e := newCatalogEnv(t)
	now := e.p.Clock.Now()
	doc := index(t, now, now.Add(48*time.Hour))
	e.serve("/catalog/index.json", doc)
	e.serve("/mirror/index.json", doc)
	e.deleteSeed()

	for _, raw := range []string{"https://EXAMPLE.com:0443/catalog/index.json", "https://example.com./catalog/index.json", "https://example.com:/x.json"} {
		if res := e.do(http.MethodPost, "/api/application/egg-index/sources", map[string]any{"name": "Refused", "url": raw}); res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("add %s: %d %s, want 422", raw, res.Status, res.Body)
		}
	}

	// Sources stored before the rule: written straight into the table.
	store := func(name, canonical, stored string) string {
		t.Helper()
		id := e.add(name, canonical)
		if _, err := e.p.Pool.Exec(context.Background(), `UPDATE egg_index.sources SET url = $2 WHERE id = $1`, id, stored); err != nil {
			t.Fatal(err)
		}
		return id
	}
	def := store("Halvo stored", "https://example.com/catalog/other.json", "https://EXAMPLE.com:0443/catalog/index.json")
	mirror := store("Mirror stored", "https://example.com/mirror/other.json", "https://Example.COM.:0443/mirror/index.json")
	broken := store("Broken stored", "https://example.com/broken.json", "https://[fe80::1%25eth0]/index.json")

	if s := e.listed(def); !s.Default || s.URL != "https://EXAMPLE.com:0443/catalog/index.json" {
		t.Fatalf("stored default spelling: %+v, want listed as the default with its stored URL", s)
	}
	wantRefused(t, e.refresh(def), "signature_invalid")
	e.serve("/catalog/index.json.sigs", e.key.Sign(doc))
	if s := e.refresh(def); s.State != eggindex.StateSigned || s.EggCount != 1 {
		t.Fatalf("stored default spelling, signed: %+v", s)
	}

	if s := e.listed(mirror); s.Default {
		t.Fatalf("stored mirror listed as the default: %+v", s)
	}
	if s := e.refresh(mirror); s.State != eggindex.StateUnsigned || s.EggCount != 1 {
		t.Fatalf("stored mirror spelling: %+v, want unsigned with its egg", s)
	}

	wantRefused(t, e.refresh(broken), "url_invalid")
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
