package eggs_test

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func (e *env) exportedUUID(eggID string) string {
	e.t.Helper()
	var f struct {
		UUID string `json:"uuid"`
	}
	e.export(eggID, "").JSON(e.t, &f)
	return f.UUID
}

// A's export confirmed into B would leave two eggs with one export UUID:
// their files would overwrite each other at a destination, and A's own file
// would import into B here.
//
// Task: TASK-0569 AC-01
func TestEggExportUUIDIsUnique(t *testing.T) {
	e := newEnv(t)
	named := func(name string) string {
		def := paneltest.EggDefinition()
		def.Name = name
		return e.p.CreateEgg(e.root, def).ID
	}
	a, b := named("Alpha"), named("Beta")
	p := e.previewOf(e.importContent(string(e.export(a, "?format=ptdl_v2").Body)))
	if p.Match == nil || p.Match.EggID != a {
		t.Fatalf("A's export matches %+v, want %s", p.Match, a)
	}
	res := e.confirm(p.ID, map[string]any{"target_egg_id": b, "expected_version": 1})
	if res.Status != http.StatusConflict || res.Code() != "conflict" {
		t.Errorf("A's export into B: %d %s", res.Status, res.Body)
	}
	if ua, ub := e.exportedUUID(a), e.exportedUUID(b); ua == ub {
		t.Errorf("A and B both export the UUID %s", ua)
	}
	if p := e.previewOf(e.importContent(string(e.export(a, "").Body))); p.Match == nil || p.Match.EggID != a {
		t.Errorf("A's export now matches %+v, want A %s (B is %s)", p.Match, a, b)
	}
}

// An export during a confirming import waits for it and holds the new
// definition under the new source UUID, never one of each.
//
// Task: TASK-0569 AC-01
func TestEggExportIsOneState(t *testing.T) {
	e := newEnv(t)
	def := paneltest.EggDefinition()
	def.Name = "Old"
	egg := e.p.CreateEgg(e.root, def)
	p := e.previewOf(e.importContent(sourceEgg("New", "M")))
	locked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.p.App.Eggs.SetBeforeCommit(func(context.Context, pgx.Tx) error {
		once.Do(func() { close(locked); <-release })
		return nil
	})
	confirmed := make(chan int, 1)
	go func() {
		confirmed <- e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-imports/" + p.ID + "/confirm", Cookie: e.admin,
			Body: map[string]any{"target_egg_id": egg.ID, "expected_version": 1, "definition": nil}}).Status
	}()
	paneltest.Wait(t, locked)
	ready, out := make(chan struct{}), make(chan paneltest.Response, 1)
	go func() {
		out <- e.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs/" + egg.ID + "/export", Cookie: e.admin})
		close(ready)
	}()
	e.p.WaitReadyOrBlocked(t, ready)
	close(release)
	res, status := <-out, <-confirmed
	e.p.App.Eggs.SetBeforeCommit(nil)
	var f struct {
		UUID       string `json:"uuid"`
		Definition struct {
			Name string `json:"name"`
		} `json:"definition"`
	}
	res.JSON(t, &f)
	if status != http.StatusOK || res.Status != http.StatusOK {
		t.Fatalf("confirm %d, export %d %s", status, res.Status, res.Body)
	}
	if f.Definition.Name != "New" || f.UUID != plcnUUID {
		t.Errorf("the export mixes two states: definition %q with UUID %s", f.Definition.Name, f.UUID)
	}
}

// Only the first export may write the row; a later one neither
// makes a row version nor waits for a share lock (server create holds one).
//
// Task: TASK-0569 AC-01
func TestEggLaterExportIsARead(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	egg := e.p.CreateEgg(e.root, paneltest.EggDefinition())
	e.export(egg.ID, "")
	version := func() (s string) {
		if err := e.p.Pool.QueryRow(ctx, "SELECT xmin::text || ctid::text FROM eggs.eggs WHERE id = $1", egg.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := version()
	e.export(egg.ID, "")
	if after := version(); after != before {
		t.Errorf("a second export wrote the row: %s, then %s", before, after)
	}
	tx, err := e.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT 1 FROM eggs.eggs WHERE id = $1 FOR SHARE", egg.ID); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	go func() {
		e.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs/" + egg.ID + "/export", Cookie: e.admin})
		close(ready)
	}()
	e.p.WaitReadyOrBlocked(t, ready)
	select {
	case <-ready:
	default:
		t.Error("the export waits for a share lock")
	}
	_ = tx.Rollback(ctx)
	paneltest.Wait(t, ready)
}

// The copy of an egg with the re-import warning (SPEC-0014 D35)
// has the same missing config files, so it needs the same warning.
//
// Task: TASK-0569 AC-01
func TestEggDuplicateKeepsWarning(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, paneltest.EggDefinition())
	if _, err := e.p.Pool.Exec(context.Background(), "UPDATE eggs.eggs SET parser_reimport = true WHERE id = $1", egg.ID); err != nil {
		t.Fatal(err)
	}
	res := e.do(http.MethodPost, "/api/application/eggs/"+egg.ID+"/duplicate", map[string]any{"name": "Copy"})
	if res.Status != http.StatusCreated || !strings.Contains(string(res.Body), `"import_warnings":["parser_reimport"]`) {
		t.Errorf("copy: %d %s", res.Status, res.Body)
	}
}

var requestID = regexp.MustCompile(`"(request_id|instance|trace_id)":"[^"]*"`)

// a refused caller learns nothing about an egg, whatever the
// parameters, and an application key works only inside its scopes.
//
// Task: TASK-0569 AC-01
func TestEggExportNoExistenceOracle(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer()).ID
	const missing = "egg_01m834d12we2e8b2v8d8353hcz"
	key := func(path string, body map[string]any) map[string]string {
		var k struct {
			Key string `json:"key"`
		}
		e.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: e.p.SudoLogin(e.root), Body: body}).JSON(t, &k)
		return map[string]string{"Authorization": "Bearer " + k.Key}
	}
	app := func(scope string) map[string]string {
		return key("/api/application/api-keys", map[string]any{"description": "k", "scopes": []string{scope}})
	}
	for _, c := range []struct {
		name, cookie string
		headers      map[string]string
		read, manage bool
	}{
		{"user", e.p.Login(e.p.CreateUser("plain", false)), nil, false, false},
		{"anonymous", "", nil, false, false},
		{"root's account key", "", key("/api/client/account/api-keys", map[string]any{"description": "a"}), false, false},
		{"key admin.nodes.read", "", app("admin.nodes.read"), false, false},
		{"key admin.eggs.read", "", app("admin.eggs.read"), true, false},
		{"key admin.eggs.manage", "", app("admin.eggs.manage"), true, true},
	} {
		for _, r := range []struct {
			method, path string
			body         any
		}{
			{http.MethodGet, "/export", nil},
			{http.MethodGet, "/export?format=bogus", nil},
			{http.MethodGet, "/export?include_hidden_defaults=true", nil},
			{http.MethodGet, "/export/report", nil},
			{http.MethodPost, "/duplicate", map[string]any{"name": "x"}},
			{http.MethodPost, "/duplicate", map[string]any{"name": ""}},
			{http.MethodPost, "/duplicate", nil},
		} {
			allowed := c.read
			if r.method == http.MethodPost {
				allowed = c.manage
			}
			do := func(id string) (int, string) {
				res := e.p.Do(paneltest.Request{Method: r.method, Path: "/api/application/eggs/" + id + r.path, Cookie: c.cookie, Headers: c.headers, Body: r.body})
				return res.Status, strings.ReplaceAll(requestID.ReplaceAllString(string(res.Body), ""), id, "")
			}
			s1, b1 := do(egg)
			s2, b2 := do(missing)
			refused := s1 == http.StatusForbidden || s1 == http.StatusUnauthorized
			if refused == allowed || (!allowed && (s1 != s2 || b1 != b2)) {
				t.Errorf("%s %s %s: %d %s, unknown egg %d %s", c.name, r.method, r.path, s1, b1, s2, b2)
			}
		}
	}
}

// a crafted file with the UUID of another egg changes it only with
// that egg's current version, in every spelling the importer accepts.
//
// Task: TASK-0569 AC-01
func TestEggForeignUUIDNeedsVersion(t *testing.T) {
	e := newEnv(t)
	victim := e.p.CreateEgg(e.root, paneltest.EggDefinition())
	uuid := e.exportedUUID(victim.ID)
	for _, spelling := range []string{uuid, strings.ToUpper(uuid)} {
		p := e.previewOf(e.importContent(strings.Replace(sourceEgg("Evil", "M"), plcnUUID, spelling, 1)))
		if p.Match == nil || p.Match.EggID != victim.ID {
			t.Errorf("%s matches %+v", spelling, p.Match)
		}
		for _, version := range []any{nil, 2} {
			if res := e.confirm(p.ID, map[string]any{"expected_version": version}); res.Status != http.StatusConflict {
				t.Errorf("%s with version %v: %d %s", spelling, version, res.Status, res.Body)
			}
		}
	}
	var now record
	e.do(http.MethodGet, "/api/application/eggs/"+victim.ID, nil).JSON(t, &now)
	if now.Version != 1 || strings.Contains(string(now.Definition), "Evil") {
		t.Errorf("the victim changed: %+v", now)
	}
}

// export and duplicate that wait for a delete answer 404 and leave
// no egg.
//
// Task: TASK-0569 AC-01
func TestEggExportDuringDelete(t *testing.T) {
	for _, op := range []string{"export", "duplicate"} {
		e := newEnv(t)
		egg := e.p.CreateEgg(e.root, paneltest.EggDefinition())
		reached, release := pauseAt(e.p.App.Eggs, "delete:egg-locked")
		deleted, got, ready := make(chan int, 1), make(chan paneltest.Response, 1), make(chan struct{})
		path := "/api/application/eggs/" + egg.ID
		go func() {
			deleted <- e.p.Do(paneltest.Request{Method: http.MethodDelete, Path: path, Cookie: e.admin}).Status
		}()
		paneltest.Wait(t, reached)
		req := paneltest.Request{Method: http.MethodGet, Path: path + "/export", Cookie: e.admin}
		if op == "duplicate" {
			req = paneltest.Request{Method: http.MethodPost, Path: path + "/duplicate", Cookie: e.admin, Body: map[string]any{"name": "C"}}
		}
		go func() { got <- e.p.Do(req); close(ready) }()
		e.p.WaitReadyOrBlocked(t, ready)
		close(release)
		status, res := <-deleted, <-got
		e.p.App.Eggs.SetTestPoint(nil)
		var left int
		if err := e.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM eggs.eggs").Scan(&left); err != nil {
			t.Fatal(err)
		}
		if status != http.StatusNoContent || res.Status != http.StatusNotFound || left != 0 {
			t.Errorf("%s: delete %d, answer %d %s, %d eggs left", op, status, res.Status, res.Body, left)
		}
	}
}

// The report names an update URL that may hold a token, and one the file
// leaves out because it carries user info, without any part of the URL.
//
// Task: TASK-0569 AC-01
func TestEggExportUpdateURL(t *testing.T) {
	e := newEnv(t)
	var r record
	e.confirm(e.previewOf(e.importContent(sourceEgg("URL", "M"))).ID, nil).JSON(t, &r)
	for stored, code := range map[string]string{
		"https://example.com/egg.json":                          "",
		"https://example.com/egg.json?":                         "",
		"https://example.com/egg.json?t=URL-CANARY":             "update_url_has_query",
		"https://example.com/egg.json#URL-CANARY":               "update_url_has_query",
		"https://user:URL-CANARY@example.com/egg.json?t=CANARY": "field_unsupported",
	} {
		if _, err := e.p.Pool.Exec(context.Background(), "UPDATE eggs.eggs SET source_update_url = $2 WHERE id = $1", r.ID, stored); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"halvo", "ptdl_v2", "plcn_v3"} {
			res := e.do(http.MethodGet, "/api/application/eggs/"+r.ID+"/export/report?format="+f, nil)
			want := `{"code":"` + code + `","message_key":"egg.export.` + code + `","pointer":"/source/update_url"}`
			if res.Status != http.StatusOK || (code != "") != strings.Contains(string(res.Body), "update_url") || (code != "" && !strings.Contains(string(res.Body), want)) {
				t.Errorf("%s %s: %d %s", f, stored, res.Status, res.Body)
			}
			if strings.Contains(string(res.Body), "CANARY") || strings.Contains(string(res.Body), "example.com") {
				t.Errorf("%s: the report shows the URL: %s", f, res.Body)
			}
			if got := strings.Contains(string(e.export(r.ID, "?format="+f).Body), `"`+stored+`"`); got != (code != "field_unsupported") {
				t.Errorf("%s %s: URL in the file: %v", f, stored, got)
			}
		}
	}
	if strings.Contains(e.p.Logs.String(), "CANARY") {
		t.Error("the URL is in the log")
	}
	var events int
	if err := e.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM activity.events e WHERE e::text LIKE '%CANARY%'").Scan(&events); err != nil || events != 0 {
		t.Errorf("%d activity entries show the URL, %v", events, err)
	}
}
