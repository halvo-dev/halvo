package http_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// indexWeb serves the egg index fixtures behind safehttp's public client.
type indexWeb struct {
	mu    sync.Mutex
	files map[string][]byte
	web   *paneltest.FakeWeb
}

func (w *indexWeb) set(path string, data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if data == nil {
		delete(w.files, path)
		return
	}
	w.files[path] = data
}

func newIndexWeb(t *testing.T) *indexWeb {
	w := &indexWeb{files: map[string][]byte{}}
	w.web = paneltest.NewFakeWeb(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		data, ok := w.files[r.URL.Path]
		w.mu.Unlock()
		if !ok {
			http.NotFound(rw, r)
			return
		}
		_, _ = rw.Write(data)
	}))
	w.web.PublicHost()
	return w
}

func plcnEgg(name string) []byte {
	return []byte(`{"meta":{"version":"PLCN_v3"},"uuid":"5da37ef6-58da-4169-90a6-e683e1721247","name":"` + name + `","author":"a@example.test","description":"d",
	"docker_images":{"Java 21":"ghcr.io/pterodactyl/yolks:java_21"},
	"startup_commands":{"Default":"java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}"},
	"config":{"files":{},"startup":{"done":"Done"},"stop":"stop"},
	"scripts":{"installation":{"script":"echo hi","container":"ghcr.io/pterodactyl/installers:alpine","entrypoint":"ash"}},
	"variables":[{"name":"Jar","env_variable":"SERVER_JARFILE","default_value":"server.jar","user_viewable":true,"user_editable":true,"rules":["required","string"]}]}`)
}

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func indexDoc(issued, expires time.Time, entries ...map[string]any) []byte {
	if entries == nil {
		entries = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"schema": 1, "eggs": entries, "issued_at": issued.UTC().Format(time.RFC3339), "expires_at": expires.UTC().Format(time.RFC3339)})
	return b
}

func entry(id, eggURL, sum string) map[string]any {
	return map[string]any{"id": id, "name": "Egg " + id, "description": "Line one\nline two", "tags": []string{"minecraft"},
		"egg_url": eggURL, "sha256": sum, "format": "PLCN_v3"}
}

type indexEnv struct {
	p     *paneltest.Panel
	web   *indexWeb
	key   *releasetest.Key
	root  paneltest.User
	admin string
}

func newIndexEnv(t *testing.T) *indexEnv {
	t.Helper()
	web := newIndexWeb(t)
	key := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	checker := func(data, sigs []byte) error {
		_, err := v.VerifySigned(data, sigs, eggindex.MaxIndexBytes)
		return err
	}
	p := paneltest.New(t, paneltest.Options{EggFetch: web.web.Config, EggIndexChecker: checker})
	root := p.CreateUser("root", true)
	return &indexEnv{p: p, web: web, key: key, root: root, admin: p.Login(root)}
}

func (e *indexEnv) do(t *testing.T, method, path string, body any) paneltest.Response {
	t.Helper()
	return e.p.Do(paneltest.Request{Method: method, Path: path, Cookie: e.admin, Body: body})
}

func (e *indexEnv) sign(data []byte) []byte {
	return releasetest.Sigs(e.key.Entry(data, releasetest.TrustedComment(data)))
}

type sourceOut struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Default bool   `json:"default"`
	State   struct {
		State     string  `json:"state"`
		ErrorCode *string `json:"error_code"`
		EggCount  int     `json:"egg_count"`
	} `json:"state"`
}

func (e *indexEnv) sources(t *testing.T) map[string]sourceOut {
	t.Helper()
	res := e.do(t, http.MethodGet, "/api/application/egg-index/sources", nil)
	if res.Status != http.StatusOK {
		t.Fatalf("list sources: %d %s", res.Status, res.Body)
	}
	var out struct{ Data []sourceOut }
	res.JSON(t, &out)
	m := map[string]sourceOut{}
	for _, s := range out.Data {
		m[s.Name] = s
	}
	return m
}

type eggOut struct {
	ID       string `json:"id"`
	SourceID string `json:"source_id"`
	Signed   bool   `json:"signed"`
	Desc     string `json:"description"`
}

func (e *indexEnv) eggs(t *testing.T, query string) ([]eggOut, *string) {
	t.Helper()
	res := e.do(t, http.MethodGet, "/api/application/egg-index/eggs"+query, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("list eggs: %d %s", res.Status, res.Body)
	}
	var out struct {
		Data       []eggOut `json:"data"`
		NextCursor *string  `json:"next_cursor"`
	}
	res.JSON(t, &out)
	return out.Data, out.NextCursor
}

func (e *indexEnv) addSource(t *testing.T, name, url string) string {
	t.Helper()
	res := e.do(t, http.MethodPost, "/api/application/egg-index/sources", map[string]any{"name": name, "url": url})
	if res.Status != http.StatusCreated {
		t.Fatalf("add source: %d %s", res.Status, res.Body)
	}
	var s sourceOut
	res.JSON(t, &s)
	return s.ID
}

// SPEC-0012 AC-06, D24, D38(13), D47(5), T-B12: signed and unsigned
// sources through safehttp, the freshness rules and limits, a failing source
// that keeps its last accepted index, import only through the SPEC-0002
// preview with the SHA-256 checked, and the source events.
// AC: SPEC-0012 AC-06
func TestEggIndexSourcesAndImport(t *testing.T) {
	e := newIndexEnv(t)
	now := e.p.Clock.Now()
	egg := plcnEgg("Paper")
	e.web.set("/eggs/paper.json", egg)
	e.web.set("/eggs/bad.json", plcnEgg("Other"))

	// The default source exists (placeholder URL, unreachable here).
	src := e.sources(t)
	if d, ok := src["Halvo"]; !ok || !d.Default || d.State.State != eggindex.StateNeverFetched {
		t.Fatalf("default source: %+v", src)
	}

	// Validation and the source events.
	if r := e.do(t, http.MethodPost, "/api/application/egg-index/sources", map[string]any{"name": "Plain", "url": "http://example.com/i.json"}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("http URL: %d %s", r.Status, r.Body)
	}
	unsigned := e.addSource(t, "Community", "https://example.com/community.json")
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggIndexSourceAdd, activitytest.HasSubject("egg_index_source", unsigned),
		activitytest.Prop("name", "Community"), activitytest.Prop("enabled", true), activitytest.Actor(genactivity.UserActor, e.root.ID))
	if r := e.do(t, http.MethodPost, "/api/application/egg-index/sources", map[string]any{"name": "Community", "url": "https://example.com/other.json"}); r.Status != http.StatusConflict {
		t.Fatalf("duplicate name: %d", r.Status)
	}
	signed := e.addSource(t, "Signed", "https://example.com/signed.json")

	paperURL := "https://example.com/eggs/paper.json"
	community := indexDoc(now.Add(-time.Hour), now.Add(48*time.Hour), entry("paper", paperURL, digest(egg)), entry("bad", "https://example.com/eggs/bad.json", digest(egg)))
	e.web.set("/community.json", community)
	signedDoc := indexDoc(now.Add(-time.Hour), now.Add(48*time.Hour), entry("paper", paperURL, digest(egg)))
	e.web.set("/signed.json", signedDoc)
	e.web.set("/signed.json.sigs", e.sign(signedDoc))

	list, _ := e.eggs(t, "")
	got := map[string]eggOut{}
	for _, eg := range list {
		got[eg.SourceID+"/"+eg.ID] = eg
	}
	if len(list) != 3 || got[unsigned+"/paper"].Signed || !got[signed+"/paper"].Signed || got[unsigned+"/paper"].Desc != "Line one\nline two" {
		t.Fatalf("eggs: %+v", list)
	}
	src = e.sources(t)
	if src["Community"].State.State != eggindex.StateUnsigned || src["Signed"].State.State != eggindex.StateSigned || src["Halvo"].State.State != eggindex.StateUnreachable || src["Signed"].State.EggCount != 1 {
		t.Fatalf("states: %+v", src)
	}

	// Pagination by source and entry.
	page1, next := e.eggs(t, "?limit=2")
	if len(page1) != 2 || next == nil {
		t.Fatalf("page 1: %+v %v", page1, next)
	}
	page2, next2 := e.eggs(t, "?limit=2&cursor="+*next)
	if len(page2) != 1 || next2 != nil {
		t.Fatalf("page 2: %+v %v", page2, next2)
	}
	if only, _ := e.eggs(t, "?source_id="+signed); len(only) != 1 {
		t.Fatalf("source filter: %+v", only)
	}

	// Import: only through the preview, SHA-256 checked.
	r := e.do(t, http.MethodPost, "/api/application/egg-index/eggs/bad/import", map[string]any{"source_id": unsigned})
	if r.Status != http.StatusUnprocessableEntity || r.Code() != string(apierrors.EggSourceInvalid) {
		t.Fatalf("SHA-256 mismatch: %d %s", r.Status, r.Body)
	}
	r = e.do(t, http.MethodPost, "/api/application/egg-index/eggs/missing/import", map[string]any{"source_id": unsigned})
	if r.Status != http.StatusNotFound {
		t.Fatalf("unknown entry: %d", r.Status)
	}
	var before int
	if err := e.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM eggs.eggs`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, http.MethodPost, "/api/application/egg-index/eggs/paper/import", map[string]any{"source_id": signed})
	if r.Status != http.StatusCreated {
		t.Fatalf("import: %d %s", r.Status, r.Body)
	}
	var preview struct {
		ID     string `json:"id"`
		SHA256 string `json:"sha256"`
	}
	r.JSON(t, &preview)
	if preview.SHA256 != digest(egg) || !strings.HasPrefix(preview.ID, "eim_") {
		t.Fatalf("preview: %s", r.Body)
	}
	activitytest.AssertRecorded(t, e.p.Pool, genactivity.AdminEggImport, activitytest.Prop("name", "Paper"))
	var installed int
	if err := e.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM eggs.eggs`).Scan(&installed); err != nil || installed != before {
		t.Fatalf("an egg was installed before the preview was confirmed: %d %v", installed, err)
	}

	// After an hour the sources are fetched again. A stripped signature, an
	// older index and an expired one are refused; the last accepted index
	// stays listed.
	e.p.Clock.Advance(eggindex.RefreshAfter)
	now = e.p.Clock.Now()
	e.web.set("/signed.json", indexDoc(now, now.Add(48*time.Hour)))
	e.web.set("/signed.json.sigs", nil)
	e.web.set("/community.json", indexDoc(now.Add(-3*time.Hour), now.Add(48*time.Hour)))
	list, _ = e.eggs(t, "")
	if len(list) != 3 {
		t.Fatalf("a failing source dropped its accepted index: %+v", list)
	}
	src = e.sources(t)
	if s := src["Signed"]; s.State.State != eggindex.StateInvalid || s.State.ErrorCode == nil || *s.State.ErrorCode != "signature_invalid" {
		t.Fatalf("stripped signature: %+v", s)
	}
	if s := src["Community"]; s.State.State != eggindex.StateInvalid || *s.State.ErrorCode != "index_rollback" {
		t.Fatalf("older index: %+v", s)
	}

	// An index past expires_at: neither listed nor imported.
	e.p.Clock.Advance(48 * time.Hour)
	e.admin = e.p.Login(e.root)
	if l, _ := e.eggs(t, "?source_id="+unsigned); len(l) != 0 {
		t.Fatalf("entries of an expired index are listed: %+v", l)
	}
	if r := e.do(t, http.MethodPost, "/api/application/egg-index/eggs/paper/import", map[string]any{"source_id": unsigned}); r.Status != http.StatusNotFound {
		t.Fatalf("import from an expired index: %d", r.Status)
	}

	// Delete: the event, then 404; imported eggs stay (none confirmed).
	if r := e.do(t, http.MethodDelete, "/api/application/egg-index/sources/"+unsigned, nil); r.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggIndexSourceDelete, activitytest.HasSubject("egg_index_source", unsigned), activitytest.Prop("name", "Community"))
	if r := e.do(t, http.MethodDelete, "/api/application/egg-index/sources/"+unsigned, nil); r.Status != http.StatusNotFound {
		t.Fatalf("second delete: %d", r.Status)
	}

	// T-B12: every fetch went through safehttp's public client.
	for _, d := range e.web.web.Dials() {
		if d != "93.184.215.14:443" {
			t.Fatalf("dial outside the public route: %s", d)
		}
	}
}

// SPEC-0012 D38(13), S-07: the index limits and the entry rules.
func TestEggIndexLimits(t *testing.T) {
	e := newIndexEnv(t)
	now := e.p.Clock.Now()
	id := e.addSource(t, "Limits", "https://example.com/limits.json")
	check := func(name string, doc []byte, code string) {
		t.Helper()
		e.web.set("/limits.json", doc)
		if _, err := e.p.App.EggIndex.Refresh(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		s := e.sources(t)["Limits"]
		if s.State.ErrorCode == nil || *s.State.ErrorCode != code {
			t.Fatalf("%s: %+v, want %s", name, s.State, code)
		}
	}
	sum := digest([]byte("x"))
	many := make([]map[string]any, eggindex.MaxEntries+1)
	for i := range many {
		many[i] = entry(fmt.Sprintf("egg-%d", i), "https://example.com/e.json", sum)
	}
	check("too many entries", indexDoc(now, now.Add(time.Hour), many...), "too_many_entries")
	check("over 1 MiB", []byte(`{"schema":1,"eggs":[],"pad":"`+strings.Repeat("a", eggindex.MaxIndexBytes)+`"}`), "too_large")
	check("http egg_url", indexDoc(now, now.Add(time.Hour), entry("a", "http://example.com/e.json", sum)), "entry_invalid")
	check("duplicate id", indexDoc(now, now.Add(time.Hour), entry("a", "https://example.com/e.json", sum), entry("a", "https://example.com/f.json", sum)), "entry_invalid")
	check("schema 2", []byte(`{"schema":2,"eggs":[],"issued_at":"2026-11-23T10:00:00Z","expires_at":"2026-11-30T10:00:00Z"}`), "schema_unsupported")
	check("unknown field", []byte(`{"schema":1,"eggs":[],"issued_at":"2026-11-23T10:00:00Z","expires_at":"2026-11-30T10:00:00Z","x":1}`), "malformed")
	check("expired", indexDoc(now.Add(-2*time.Hour), now.Add(-time.Hour)), "index_expired")
	check("from the future", indexDoc(now.Add(eggindex.MaxFutureSkew+time.Minute), now.Add(48*time.Hour)), "index_from_future")
	check("unreachable", nil, "not_found")
	// Within 24 h in the future is accepted.
	e.web.set("/limits.json", indexDoc(now.Add(eggindex.MaxFutureSkew-time.Minute), now.Add(48*time.Hour), entry("ok", "https://example.com/e.json", sum)))
	if s, err := e.p.App.EggIndex.Refresh(context.Background(), id); err != nil || s.State != eggindex.StateUnsigned || s.EggCount != 1 {
		t.Fatalf("index within the skew: %+v %v", s, err)
	}
}

// SPEC-0012 D24, review F7: with release keys, the default source is never
// accepted unsigned, also on its first fetch.
func TestEggIndexDefaultSourceNeedsASignature(t *testing.T) {
	e := newIndexEnv(t)
	now := e.p.Clock.Now()
	doc := indexDoc(now, now.Add(48*time.Hour), entry("paper", "https://example.com/eggs/paper.json", digest(plcnEgg("Paper"))))
	e.web.set("/default.json", doc)
	if _, err := e.p.Pool.Exec(context.Background(), `UPDATE egg_index.sources SET url = 'https://example.com/default.json' WHERE id = $1`, eggindex.DefaultSourceID); err != nil {
		t.Fatal(err)
	}
	s, err := e.p.App.EggIndex.Refresh(context.Background(), eggindex.DefaultSourceID)
	if err != nil || s.State != eggindex.StateInvalid || s.ErrorCode == nil || *s.ErrorCode != "signature_invalid" || s.EggCount != 0 {
		t.Fatalf("unsigned default index: %+v %v", s, err)
	}
	e.web.set("/default.json.sigs", e.sign(doc))
	if s, err = e.p.App.EggIndex.Refresh(context.Background(), eggindex.DefaultSourceID); err != nil || s.State != eggindex.StateSigned {
		t.Fatalf("signed default index: %+v %v", s, err)
	}
}

// Review F8: a list request spends at most its fetch budget on stale
// sources; a slow source does not fail the list, and its failure is stored
// even though the request's fetch ended.
func TestEggIndexListKeepsItsFetchBudget(t *testing.T) {
	e := newIndexEnv(t)
	slow := make(chan struct{})
	t.Cleanup(func() { close(slow) })
	e.web.web.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/slow") {
			select {
			case <-slow:
			case <-r.Context().Done():
			}
			return
		}
		e.web.mu.Lock()
		data, ok := e.web.files[r.URL.Path]
		e.web.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	})
	if _, err := e.p.Pool.Exec(context.Background(), `UPDATE egg_index.sources SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	e.addSource(t, "Slow one", "https://example.com/slow-1.json")
	e.addSource(t, "Slow two", "https://example.com/slow-2.json")
	e.p.App.EggIndex.ListBudget = 2 * time.Second
	start := time.Now()
	list, _ := e.eggs(t, "")
	if len(list) != 0 || time.Since(start) > 10*time.Second {
		t.Fatalf("list %v after %v", list, time.Since(start))
	}
	src := e.sources(t)
	var fetched int
	for _, name := range []string{"Slow one", "Slow two"} {
		if s := src[name]; s.State.State == eggindex.StateUnreachable {
			fetched++
		}
	}
	if fetched != 1 {
		t.Fatalf("one slow source within the budget, the other left for later: %+v", src)
	}
}
