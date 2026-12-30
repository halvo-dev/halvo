package eggs_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	eggsjobs "github.com/halvo/halvo/internal/panel/eggs/jobs"
	"github.com/halvo/halvo/internal/panel/httpapi"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

const plcnUUID = "5da37ef6-58da-4169-90a6-e683e1721247"

// sourceEgg is a PLCN_v3 egg with a source UUID; marker appears only in
// source-only fields (it must never be stored).
func sourceEgg(name, marker string) string {
	return `{"_comment":"` + marker + `","exported_at":"` + marker + `","meta":{"version":"PLCN_v3","update_url":"https://example.com/egg.json"},
	"uuid":"` + plcnUUID + `","name":"` + name + `","author":"a@example.test","description":"d",
	"docker_images":{"Java 21":"ghcr.io/pterodactyl/yolks:java_21"},
	"startup_commands":{"Default":"java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}"},
	"config":{"files":{"server.properties":{"parser":"properties","find":{"server-port":"{{server.build.default.port}}"}}},
		"startup":{"done":"Done"},"stop":"stop"},
	"scripts":{"installation":{"script":"echo hi","container":"ghcr.io/pterodactyl/installers:alpine","entrypoint":"ash"}},
	"variables":[{"name":"Jar","env_variable":"SERVER_JARFILE","default_value":"server.jar","user_viewable":true,"user_editable":true,
		"rules":["required","string"]},{"name":"Token","env_variable":"TOKEN","default_value":"` + marker + `-hidden","user_viewable":false,
		"user_editable":false,"rules":["nullable","string"]}]}`
}

type env struct {
	t     *testing.T
	p     *paneltest.Panel
	web   *paneltest.FakeWeb
	root  paneltest.User
	admin string
	// serve is what the fake web serves at /egg.json.
	mu    sync.Mutex
	serve string
	// files is what it serves below /files/ (TASK-0570); hits
	// counts the requests, onFile runs before an answer.
	files  map[string]string
	hits   map[string]int
	onFile func(r *http.Request, name string)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, files: map[string]string{}, hits: map[string]int{}}
	e.web = paneltest.NewFakeWeb(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		body := e.serve
		e.mu.Unlock()
		if name, ok := strings.CutPrefix(r.URL.Path, "/files/"); ok {
			e.mu.Lock()
			e.hits[name]++
			file, found, hook := e.files[name], e.files[name] != "", e.onFile
			e.mu.Unlock()
			if hook != nil {
				hook(r, name)
			}
			if !found {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(file))
			return
		}
		switch r.URL.Path {
		case "/egg.json":
			_, _ = w.Write([]byte(body))
		case "/icon.png":
			_, _ = w.Write(icontest.PNG(t, icontest.Solid(40, 60, icontest.Red)))
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat(" ", eggs.MaxFetchBytes+1)))
		case "/missing":
			http.NotFound(w, r)
		case "/slow":
			<-r.Context().Done()
		default:
			if n, ok := strings.CutPrefix(r.URL.Path, "/redirect/"); ok {
				var k int
				_, _ = fmt.Sscanf(n, "%d", &k)
				target := "/egg.json"
				if k > 1 {
					target = fmt.Sprintf("/redirect/%d", k-1)
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
			if to, ok := strings.CutPrefix(r.URL.Path, "/to/"); ok {
				http.Redirect(w, r, "https://"+to+"/egg.json", http.StatusFound) //nolint:gosec // the test server redirects to the hosts under test on purpose
				return
			}
			http.NotFound(w, r)
		}
	}))
	e.web.PublicHost()
	e.p = paneltest.New(t, paneltest.Options{EggFetch: e.web.Config})
	e.root = e.p.CreateUser("root", true)
	e.admin = e.p.Login(e.root)
	e.serve = sourceEgg("Served", "SRC-MARKER")
	return e
}

func (e *env) do(method, path string, body any) paneltest.Response {
	e.t.Helper()
	return e.p.Do(paneltest.Request{Method: method, Path: path, Cookie: e.admin, Body: body})
}

// delegate returns the session of a new admin whose role has only keys.
func (e *env) delegate(name string, keys ...string) string {
	e.t.Helper()
	res := e.do(http.MethodPost, "/api/application/roles", map[string]any{"name": name, "permissions": keys})
	var role struct {
		ID string `json:"id"`
	}
	res.JSON(e.t, &role)
	if res.Status != http.StatusCreated {
		e.t.Fatalf("role %s: %d %s", name, res.Status, res.Body)
	}
	u := e.p.CreateUser(name, false)
	if _, err := e.p.App.Roles.AssignRoles(context.Background(), paneltest.Subject(e.root), u.ID, []string{role.ID}); err != nil {
		e.t.Fatal(err)
	}
	return e.p.Login(u)
}

func (e *env) importContent(content string) paneltest.Response {
	e.t.Helper()
	return e.do(http.MethodPost, "/api/application/egg-imports", map[string]any{"source_kind": "content", "content": content, "url": nil})
}

func (e *env) importURL(u string) paneltest.Response {
	e.t.Helper()
	return e.do(http.MethodPost, "/api/application/egg-imports", map[string]any{"source_kind": "url", "content": nil, "url": u})
}

type preview struct {
	ID         string          `json:"id"`
	Format     string          `json:"format"`
	Definition json.RawMessage `json:"definition"`
	Issues     []struct {
		Severity string `json:"severity"`
		Code     string `json:"code"`
	} `json:"issues"`
	ErrorCount int `json:"error_count"`
	Match      *struct {
		EggID   string `json:"egg_id"`
		Version int    `json:"version"`
	} `json:"match"`
	SourceUUID *string `json:"source_uuid"`
	UpdateURL  *string `json:"update_url"`
}

type record struct {
	ID          string          `json:"id"`
	Version     int             `json:"version"`
	Definition  json.RawMessage `json:"definition"`
	ServerCount int             `json:"server_count"`
	Source      *struct {
		Format     string  `json:"format"`
		SourceUUID *string `json:"source_uuid"`
		SHA256     string  `json:"sha256"`
	} `json:"source"`
}

func (e *env) previewOf(res paneltest.Response) preview {
	e.t.Helper()
	if res.Status != http.StatusCreated {
		e.t.Fatalf("import: %d %s", res.Status, res.Body)
	}
	var p preview
	res.JSON(e.t, &p)
	return p
}

func (e *env) confirm(id string, body map[string]any) paneltest.Response {
	e.t.Helper()
	b := map[string]any{"target_egg_id": nil, "expected_version": nil, "definition": nil}
	for k, v := range body {
		b[k] = v
	}
	return e.do(http.MethodPost, "/api/application/egg-imports/"+id+"/confirm", b)
}

// AC: SPEC-0002 AC-12
func TestLegacyPelicanPreviewConfirm(t *testing.T) {
	for _, c := range []struct{ marker, file string }{
		{"PLCN_v1", "importer/testdata/corpus/derived--pelican-eggs-minecraft--vanilla--plcn-v1.json"},
		{"PLCN_v2", "importer/testdata/corpus/derived--pelican-eggs-minecraft--vanilla--plcn-v2.yaml"},
	} {
		t.Run(c.marker, func(t *testing.T) {
			e := newEnv(t)
			data, err := os.ReadFile(c.file)
			if err != nil {
				t.Fatal(err)
			}
			p := e.previewOf(e.importContent(string(data)))
			if p.Format != c.marker || p.ErrorCount != 0 || p.SourceUUID == nil || *p.SourceUUID != plcnUUID {
				t.Fatalf("preview: %+v", p)
			}
			res := e.confirm(p.ID, nil)
			if res.Status != http.StatusCreated {
				t.Fatalf("confirm: %d %s", res.Status, res.Body)
			}
			var r record
			res.JSON(t, &r)
			if r.Source == nil || r.Source.Format != c.marker || r.Source.SourceUUID == nil || *r.Source.SourceUUID != plcnUUID ||
				string(r.Definition) != string(p.Definition) {
				t.Fatalf("stored source: %s", res.Body)
			}
			p2 := e.previewOf(e.importContent(string(data)))
			if p2.Match == nil || p2.Match.EggID != r.ID || p2.Match.Version != 1 {
				t.Fatalf("source UUID match: %+v", p2.Match)
			}
		})
	}
}

// AC-12: preview and confirm (§ Behavior 3).
// AC: SPEC-0002 AC-12
func TestPreviewConfirm(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.previewOf(e.importContent(sourceEgg("First", "SRC-MARKER")))
	if p.Format != "PLCN_v3" || p.ErrorCount != 0 || len(p.Definition) < 10 || *p.SourceUUID != plcnUUID || p.Match != nil {
		t.Fatalf("preview: %+v", p)
	}
	// No raw source anywhere: the marker of the source-only fields is not
	// stored, and the response is the translation.
	var stored string
	if err := e.p.Pool.QueryRow(ctx, "SELECT p::text FROM eggs.import_previews p WHERE id = $1", p.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, `SRC-MARKER"`) || strings.Contains(stored, `SRC-MARKER\"`) {
		t.Fatalf("the raw source is stored: %s", stored)
	}
	// GET returns the same preview; another admin's GET is not_found.
	if res := e.do(http.MethodGet, "/api/application/egg-imports/"+p.ID, nil); res.Status != http.StatusOK {
		t.Fatalf("get preview: %d", res.Status)
	}
	other := e.p.Login(e.p.CreateUser("other", true))
	if res := e.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/egg-imports/" + p.ID, Cookie: other}); res.Status != http.StatusNotFound {
		t.Fatalf("foreign preview: %d", res.Status)
	}
	if res := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-imports/" + p.ID + "/confirm", Cookie: other,
		Body: map[string]any{"target_egg_id": nil, "expected_version": nil, "definition": nil}}); res.Status != http.StatusNotFound {
		t.Fatalf("foreign confirm: %d", res.Status)
	}
	// Confirm saves exactly the previewed definition; the preview is gone.
	res := e.confirm(p.ID, nil)
	if res.Status != http.StatusCreated {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	var r record
	res.JSON(t, &r)
	if string(r.Definition) != string(p.Definition) || r.Version != 1 || r.Source == nil || r.Source.Format != "PLCN_v3" || *r.Source.SourceUUID != plcnUUID {
		t.Fatalf("stored egg: %s", res.Body)
	}
	if res := e.do(http.MethodGet, "/api/application/egg-imports/"+p.ID, nil); res.Status != http.StatusNotFound {
		t.Fatalf("preview after confirm: %d", res.Status)
	}
	// SPEC-0008 D5: the preview records admin:egg.import, its confirmation
	// the created egg.
	root := activitytest.Actor(genactivity.UserActor, e.root.ID)
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggImport, root, activitytest.Props(map[string]any{"name": "First"}))
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggCreate, root, activitytest.HasSubject("egg", r.ID), activitytest.Props(map[string]any{"name": "First"}))
	// Upsert by source UUID: the next import matches the egg and version.
	p2 := e.previewOf(e.importContent(sourceEgg("Second", "SRC-MARKER")))
	if p2.Match == nil || p2.Match.EggID != r.ID || p2.Match.Version != 1 {
		t.Fatalf("match: %+v", p2.Match)
	}
	if res := e.confirm(p2.ID, map[string]any{"expected_version": 7}); res.Status != http.StatusConflict || res.Code() != "conflict" {
		t.Fatalf("stale expected_version: %d %s", res.Status, res.Body)
	}
	if res := e.confirm(p2.ID, nil); res.Status != http.StatusConflict {
		t.Fatalf("match without expected_version: %d %s", res.Status, res.Body)
	}
	res = e.confirm(p2.ID, map[string]any{"expected_version": 1})
	if res.Status != http.StatusOK {
		t.Fatalf("update by match: %d %s", res.Status, res.Body)
	}
	res.JSON(t, &r)
	if r.Version != 2 || !strings.Contains(string(r.Definition), `"name":"Second"`) {
		t.Fatalf("updated egg: %s", res.Body)
	}
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggImport, activitytest.HasSubject("egg", r.ID), activitytest.Props(map[string]any{"name": "Second"}))
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggUpdate, root, activitytest.HasSubject("egg", r.ID), activitytest.Props(map[string]any{"changed": []string{"definition", "source"}}))
	// An explicit target egg (here a fresh one without a source).
	target := e.p.CreateEgg(e.root, format.TestServer())
	p3 := e.previewOf(e.importContent(strings.Replace(sourceEgg("Third", "X"), plcnUUID, "6da37ef6-58da-4169-90a6-e683e1721247", 1)))
	if res := e.confirm(p3.ID, map[string]any{"target_egg_id": target.ID}); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("target without expected_version: %d %s", res.Status, res.Body)
	}
	res = e.confirm(p3.ID, map[string]any{"target_egg_id": target.ID, "expected_version": 1})
	if res.Status != http.StatusOK {
		t.Fatalf("explicit target: %d %s", res.Status, res.Body)
	}
	res.JSON(t, &r)
	if r.ID != target.ID || r.Version != 2 || !strings.Contains(string(r.Definition), `"name":"Third"`) {
		t.Fatalf("explicit target: %s", res.Body)
	}
	// Errors without a valid edit → egg_import_invalid; with an edit that
	// validates → saved; an invalid edit → validation_failed with pointers.
	broken := strings.Replace(sourceEgg("Broken", "X"), `"stop":"stop"`, `"stop":"stop\nnow"`, 1)
	broken = strings.Replace(broken, plcnUUID, "7da37ef6-58da-4169-90a6-e683e1721247", 1)
	p4 := e.previewOf(e.importContent(broken))
	if p4.ErrorCount == 0 {
		t.Fatal("no errors in the broken preview")
	}
	if res := e.confirm(p4.ID, nil); res.Status != http.StatusUnprocessableEntity || res.Code() != "egg_import_invalid" {
		t.Fatalf("errors without edit: %d %s", res.Status, res.Body)
	}
	var edited map[string]any
	_ = json.Unmarshal(p4.Definition, &edited)
	edited["stop"] = map[string]any{"kind": "signal", "signal": "SIGTERM", "command": nil}
	bad := map[string]any{}
	for k, v := range edited {
		bad[k] = v
	}
	bad["default_port"] = 80
	if res := e.confirm(p4.ID, map[string]any{"definition": bad}); res.Status != http.StatusUnprocessableEntity ||
		!strings.Contains(string(res.Body), `"pointer":"/definition/default_port"`) {
		t.Fatalf("invalid edit: %d %s", res.Status, res.Body)
	}
	if res := e.confirm(p4.ID, map[string]any{"definition": edited}); res.Status != http.StatusCreated {
		t.Fatalf("valid edit: %d %s", res.Status, res.Body)
	}
	// Expiry: a preview past 1 h is not_found and pruned.
	p5 := e.previewOf(e.importContent(strings.Replace(sourceEgg("Late", "X"), plcnUUID, "8da37ef6-58da-4169-90a6-e683e1721247", 1)))
	e.p.Clock.Advance(eggs.PreviewTTL + time.Second)
	e.admin = e.p.Login(e.root)
	if res := e.confirm(p5.ID, nil); res.Status != http.StatusNotFound {
		t.Fatalf("expired confirm: %d", res.Status)
	}
	if err := e.p.App.Eggs.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = e.p.Pool.QueryRow(ctx, "SELECT count(*) FROM eggs.import_previews").Scan(&n)
	if n != 0 {
		t.Fatalf("%d previews left after prune", n)
	}
	// Logs never contain the source (S-13).
	if strings.Contains(e.p.Logs.String(), "SRC-MARKER") || strings.Contains(e.p.Logs.String(), "X-hidden") {
		t.Fatal("source text in the logs")
	}
}

// AC-12 (D26, S-11): with 19 open previews, two parallel imports give
// exactly one 201 and one 429.
// AC: SPEC-0002 AC-12
func TestPreviewQuotaRace(t *testing.T) {
	e := newEnv(t)
	native, _ := format.Canonical(format.TestServer())
	for range eggs.MaxOpenPreviews - 1 {
		e.previewOf(e.importContent(string(native)))
	}
	var created, limited atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 2 {
		wg.Go(func() {
			<-start
			res := e.importContent(string(native))
			switch {
			case res.Status == http.StatusCreated:
				created.Add(1)
			case res.Status == http.StatusTooManyRequests && res.Code() == "rate_limited" && res.Header.Get("Retry-After") != "":
				limited.Add(1)
			default:
				t.Errorf("import: %d %s", res.Status, res.Body)
			}
		})
	}
	close(start)
	wg.Wait()
	if created.Load() != 1 || limited.Load() != 1 {
		t.Fatalf("created %d, limited %d", created.Load(), limited.Load())
	}
}

// AC-12 (D26, S-09): at most 30 imports per minute per user, never a
// global key.
// AC: SPEC-0002 AC-12
func TestImportRateLimit(t *testing.T) {
	e := newEnv(t)
	for i := range eggs.ImportsPerMinute {
		if res := e.importContent("not an egg"); res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("import %d: %d %s", i, res.Status, res.Body)
		}
	}
	res := e.importContent("not an egg")
	if res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
		t.Fatalf("31st import: %d %s", res.Status, res.Body)
	}
	other := e.p.Login(e.p.CreateUser("other", true))
	if res := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-imports", Cookie: other,
		Body: map[string]any{"source_kind": "content", "content": "x", "url": nil}}); res.Status == http.StatusTooManyRequests {
		t.Fatal("another user is limited by the first user's imports")
	}
	e.p.Clock.Advance(time.Minute)
	e.admin = e.p.Login(e.root)
	if res := e.importContent("not an egg"); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("after the window: %d", res.Status)
	}
}

// AC-12: the import request shape and the per-route body limits of § Limits.
// AC: SPEC-0002 AC-12
func TestImportRequestAndBodyLimits(t *testing.T) {
	e := newEnv(t)
	for name, body := range map[string]map[string]any{
		"kind mismatch":   {"source_kind": "url", "content": "x", "url": nil},
		"both":            {"source_kind": "content", "content": "x", "url": "https://example.com/x"},
		"neither":         {"source_kind": "content", "content": nil, "url": nil},
		"unknown kind":    {"source_kind": "file", "content": "x", "url": nil},
		"missing url key": {"source_kind": "content", "content": "x"},
		"empty content":   {"source_kind": "content", "content": "", "url": nil},
		"extra member":    {"source_kind": "content", "content": "x", "url": nil, "x": 1},
	} {
		if res := e.do(http.MethodPost, "/api/application/egg-imports", body); res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	// Content of 2 MiB + 1 is rejected, 2 MiB of content fits the 4 MiB route.
	big := strings.Repeat("a", eggs.MaxContentBytes+1)
	if res := e.importContent(big); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), "/content") {
		t.Errorf("content over 2 MiB: %d", res.Status)
	}
	if res := e.importContent(big[:eggs.MaxContentBytes]); res.Status != http.StatusUnprocessableEntity || res.Code() != "egg_source_invalid" {
		t.Errorf("2 MiB of content: %d %s", res.Status, res.Body)
	}
	const importBody = 4 << 20 // a literal, so that a changed constant fails here
	if httpapi.ImportBodyLimit != importBody {
		t.Errorf("import body limit %d, want %d", httpapi.ImportBodyLimit, importBody)
	}
	over := `{"source_kind":"content","url":null,"content":"` + strings.Repeat("a", importBody) + `"}`
	if res := e.do(http.MethodPost, "/api/application/egg-imports", over); res.Status != http.StatusBadRequest {
		t.Errorf("body over 4 MiB: %d", res.Status)
	}
	overEgg := `{"definition":{"name":"` + strings.Repeat("a", httpapi.EggBodyLimit) + `"}}`
	if res := e.do(http.MethodPost, "/api/application/eggs", overEgg); res.Status != http.StatusBadRequest {
		t.Errorf("egg body over 1 MiB: %d", res.Status)
	}
	for op, want := range map[string]int64{"createEgg": 1 << 20, "updateEgg": 1 << 20, "createEggImport": 4 << 20,
		"confirmEggImport": 1 << 20, "getEgg": 64 << 10, "refreshEgg": 64 << 10, "reinstallServer": 64 << 10, "login": 8 << 10} {
		if got := httpapi.BodyLimit(op); got != want {
			t.Errorf("body limit of %s: %d, want %d", op, got, want)
		}
	}
}

// AC-13 (D27, T-B12): URL import and refresh only through safehttp.NewPublic.
// AC: SPEC-0002 AC-13
func TestURLImport(t *testing.T) {
	e := newEnv(t)
	host := "example.com"
	// A public https URL works; confirm never fetches again (the URL now
	// serves other content).
	p := e.previewOf(e.importURL("https://" + host + "/egg.json"))
	e.mu.Lock()
	e.serve = sourceEgg("Changed", "Y")
	e.mu.Unlock()
	res := e.confirm(p.ID, nil)
	var r record
	res.JSON(t, &r)
	if res.Status != http.StatusCreated || !strings.Contains(string(r.Definition), `"name":"Served"`) {
		t.Fatalf("confirm after the source changed: %d %s", res.Status, res.Body)
	}
	// Three redirects are followed, a fourth is not.
	e.previewOf(e.importURL("https://" + host + "/redirect/3"))
	e.web.Resolve("loop.example", "127.0.0.1")
	e.web.Resolve("private.example", "10.1.2.3")
	e.web.Resolve("mixed.example", "93.184.215.14", "192.168.1.1")
	before := len(e.web.Dials())
	for name, u := range map[string]string{
		"http":                 "http://" + host + "/egg.json",
		"loopback":             "https://127.0.0.1/egg.json",
		"private":              "https://10.0.0.1/egg.json",
		"link-local":           "https://169.254.10.10/egg.json",
		"metadata":             "https://169.254.169.254/latest/meta-data",
		"IPv4-mapped":          "https://[::ffff:127.0.0.1]/egg.json",
		"IPv6 loopback":        "https://[::1]/egg.json",
		"loopback via DNS":     "https://loop.example/egg.json",
		"private via DNS":      "https://private.example/egg.json",
		"one private answer":   "https://mixed.example/egg.json",
		"redirect to loopback": "https://" + host + "/to/127.0.0.1",
		"redirect to metadata": "https://" + host + "/to/169.254.169.254",
		"redirect to DNS loop": "https://" + host + "/to/loop.example",
		"fourth redirect":      "https://" + host + "/redirect/4",
		"body over 2 MiB":      "https://" + host + "/big",
		"non-200":              "https://" + host + "/missing",
		"user info":            "https://user:token@" + host + "/egg.json",
		"unknown host":         "https://nowhere.example/egg.json",
	} {
		res := e.importURL(u)
		if res.Status != http.StatusBadGateway || res.Code() != "egg_fetch_failed" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
		if strings.Contains(string(res.Body), "token") || strings.Contains(e.p.Logs.String(), "user:token") {
			t.Errorf("%s: URL echoed or logged", name)
		}
	}
	// The fake dialer proves no connection to a non-public address.
	for _, d := range e.web.Dials()[before:] {
		if d != "93.184.215.14:443" {
			t.Errorf("dialed a non-public address: %s", d)
		}
	}
	// Refresh: without update_url conflict; with it a preview matching the
	// egg (the served egg's update_url is https://example.com/egg.json).
	plain := e.p.CreateEgg(e.root, format.TestServer())
	if res := e.do(http.MethodPost, "/api/application/eggs/"+plain.ID+"/refresh", nil); res.Status != http.StatusConflict {
		t.Fatalf("refresh without update_url: %d %s", res.Status, res.Body)
	}
	res = e.do(http.MethodPost, "/api/application/eggs/"+r.ID+"/refresh", nil)
	rp := e.previewOf(res)
	if rp.Match == nil || rp.Match.EggID != r.ID || rp.Match.Version != 1 || !strings.Contains(string(rp.Definition), `"name":"Changed"`) {
		t.Fatalf("refresh preview: %s", res.Body)
	}
	if res := e.confirm(rp.ID, map[string]any{"expected_version": 1}); res.Status != http.StatusOK {
		t.Fatalf("confirm refresh: %d %s", res.Status, res.Body)
	}
	// SPEC-0008 D56: admin:egg.refresh of the egg; the refused refresh
	// records nothing.
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggRefresh, activitytest.HasSubject("egg", r.ID), activitytest.Actor(genactivity.UserActor, e.root.ID), activitytest.Props(map[string]any{}))
	activitytest.AssertNotRecorded(t, e.p.Pool, genactivity.AdminEggRefresh, activitytest.HasSubject("egg", plain.ID))
}

// AC-13: a response slower than the fetch timeout is egg_fetch_failed (the
// production timeout is 20 s; the test shortens it for the same client).
// AC: SPEC-0002 AC-13
func TestURLImportSlow(t *testing.T) {
	e := newEnv(t)
	if eggs.FetchTimeout != 20*time.Second {
		t.Fatal("the fetch timeout is not 20 s")
	}
	client, err := safehttp.NewPublic(safehttp.PublicConfig{MaxRedirects: 3, RootCAs: e.web.Config.RootCAs,
		Resolver: e.web.Config.Resolver, Dialer: e.web.Config.Dialer})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := eggs.NewService(eggs.Deps{Pool: e.p.Pool, Clock: e.p.Clock, Authz: e.p.App.Authz, Fetcher: client.Unary(), FetchTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Import(context.Background(), paneltest.Subject(e.root), eggs.ImportInput{URL: "https://example.com/slow"})
	if problem.CodeOf(err) != "egg_fetch_failed" {
		t.Fatalf("slow response: %v", err)
	}
}

func eggBody(def format.Definition) map[string]any {
	var m map[string]any
	b, _ := format.Canonical(def)
	_ = json.Unmarshal(b, &m)
	return m
}

// AC-14: egg CRUD (§ Behavior 4).
// AC: SPEC-0002 AC-14
func TestEggCRUD(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	def := paneltest.EggDefinition()
	res := e.do(http.MethodPost, "/api/application/eggs", map[string]any{"definition": eggBody(def)})
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	var r record
	res.JSON(t, &r)
	canon, _ := format.Canonical(def)
	if r.Version != 1 || string(r.Definition) != string(canon) || r.Source != nil || r.ServerCount != 0 {
		t.Fatalf("created: %s", res.Body)
	}
	bad := eggBody(def)
	bad["startup"] = []any{map[string]any{"label": "x", "argv": []any{"/bin/sh", "-c", "java"}}}
	if res := e.do(http.MethodPost, "/api/application/eggs", map[string]any{"definition": bad}); res.Status != http.StatusUnprocessableEntity ||
		!strings.Contains(string(res.Body), `"pointer":"/definition/startup/0/argv/0"`) {
		t.Fatalf("program rule: %d %s", res.Status, res.Body)
	}
	bad = eggBody(def)
	bad["extra"] = true
	if res := e.do(http.MethodPost, "/api/application/eggs", map[string]any{"definition": bad}); res.Status != http.StatusUnprocessableEntity ||
		!strings.Contains(string(res.Body), `"pointer":"/definition/extra"`) {
		t.Fatalf("unknown member: %d %s", res.Status, res.Body)
	}
	if res := e.do(http.MethodGet, "/api/application/eggs/"+r.ID, nil); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"definition":{"format":"halvo.egg/v1"`) {
		t.Fatalf("get: %d %s", res.Status, res.Body)
	}
	// List: summaries in ID order, cursor pagination.
	for range 3 {
		e.p.CreateEgg(e.root, format.TestServer())
	}
	res = e.do(http.MethodGet, "/api/application/eggs?limit=2", nil)
	var list struct {
		Data []struct {
			ID         string   `json:"id"`
			Name       string   `json:"name"`
			ImageCount int      `json:"image_count"`
			Tags       []string `json:"tags"`
		} `json:"data"`
		NextCursor *string `json:"next_cursor"`
	}
	res.JSON(t, &list)
	if len(list.Data) != 2 || list.NextCursor == nil || list.Data[0].ID != r.ID || list.Data[0].Name != "Test egg" || list.Data[0].ImageCount != 1 || list.Data[0].Tags == nil {
		t.Fatalf("list: %s", res.Body)
	}
	if strings.Contains(string(res.Body), "definition") {
		t.Fatal("the list contains definitions")
	}
	res = e.do(http.MethodGet, "/api/application/eggs?limit=2&cursor="+*list.NextCursor, nil)
	res.JSON(t, &list)
	if len(list.Data) != 2 || list.NextCursor != nil {
		t.Fatalf("second page: %s", res.Body)
	}
	// A server of the egg: update bumps its generation, refuses an
	// incompatible definition without any change; delete is egg_in_use.
	d := e.p.EnrollNode("crud")
	d.MustHello(t)
	srv := e.server(d.NodeID, r.ID, "Hello")
	gen := func() int64 {
		var g int64
		_ = e.p.Pool.QueryRow(ctx, "SELECT generation FROM servers.servers WHERE id = $1", srv).Scan(&g)
		return g
	}
	upd := def
	upd.Description = "changed"
	if res := e.do(http.MethodPut, "/api/application/eggs/"+r.ID, map[string]any{"expected_version": 5, "definition": eggBody(upd)}); res.Status != http.StatusConflict {
		t.Fatalf("stale version: %d", res.Status)
	}
	res = e.do(http.MethodPut, "/api/application/eggs/"+r.ID, map[string]any{"expected_version": 1, "definition": eggBody(upd)})
	if res.Status != http.StatusOK {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	res.JSON(t, &r)
	if r.Version != 2 || r.ServerCount != 1 || gen() != 2 {
		t.Fatalf("after update: version %d count %d generation %d", r.Version, r.ServerCount, gen())
	}
	snapshot := func() string {
		var s string
		_ = e.p.Pool.QueryRow(ctx, `SELECT (SELECT definition::text || version FROM eggs.eggs WHERE id = $1) ||
			(SELECT string_agg(env_name || value, ',' ORDER BY env_name) FROM servers.server_variables WHERE server_id = $2) ||
			(SELECT generation::text FROM servers.servers WHERE id = $2)`, r.ID, srv).Scan(&s)
		return s
	}
	before := snapshot()
	incompatible := upd
	incompatible.Variables = append([]format.Variable(nil), upd.Variables...)
	incompatible.Variables[0].Rules.Patterns = []string{"^Bye$"}
	incompatible.Variables[0].Default = "Bye"
	if res := e.do(http.MethodPut, "/api/application/eggs/"+r.ID, map[string]any{"expected_version": 2, "definition": eggBody(incompatible)}); res.Status != http.StatusUnprocessableEntity || res.Code() != "egg_update_incompatible" {
		t.Fatalf("incompatible: %d %s", res.Status, res.Body)
	}
	if after := snapshot(); after != before {
		t.Fatalf("an incompatible update changed something:\n%s\n%s", before, after)
	}
	// D17: a removed label falls back to the first, a removed variable's
	// value is deleted, a new variable gets its default.
	next := upd
	next.Images = []format.Image{{Label: "New", Ref: "ghcr.io/pterodactyl/yolks:java_21"}}
	next.Variables = []format.Variable{upd.Variables[0], {EnvName: "NEW_VAR", Name: "New", Default: "d", UserAccess: "read",
		Rules: format.Rules{Type: "string"}}}
	if res := e.do(http.MethodPut, "/api/application/eggs/"+r.ID, map[string]any{"expected_version": 2, "definition": eggBody(next)}); res.Status != http.StatusOK {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	var label, vars string
	_ = e.p.Pool.QueryRow(ctx, `SELECT image_label, (SELECT string_agg(env_name || '=' || value, ',' ORDER BY env_name) FROM servers.server_variables WHERE server_id = $1)
		FROM servers.servers WHERE id = $1`, srv).Scan(&label, &vars)
	if label != "New" || vars != "HALVO_TEST_GREETING=Hello,NEW_VAR=d" || gen() != 3 {
		t.Fatalf("D17: label %s vars %s generation %d", label, vars, gen())
	}
	if res := e.do(http.MethodDelete, "/api/application/eggs/"+r.ID, nil); res.Status != http.StatusConflict || res.Code() != "egg_in_use" {
		t.Fatalf("delete in use: %d %s", res.Status, res.Body)
	}
	empty := e.p.CreateEgg(e.root, format.TestServer())
	if res := e.do(http.MethodDelete, "/api/application/eggs/"+empty.ID, nil); res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d", res.Status)
	}
	if res := e.do(http.MethodGet, "/api/application/eggs/"+empty.ID, nil); res.Status != http.StatusNotFound {
		t.Fatalf("get after delete: %d", res.Status)
	}
	root := activitytest.Actor(genactivity.UserActor, e.root.ID)
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggCreate, root, activitytest.HasSubject("egg", r.ID), activitytest.Props(map[string]any{"name": "Test egg"}))
	activitytest.AssertRecorded(t, e.p.Pool, genactivity.AdminEggUpdate, root, activitytest.HasSubject("egg", r.ID), activitytest.Props(map[string]any{"changed": []string{"definition"}}))
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggDelete, root, activitytest.HasSubject("egg", empty.ID))
	activitytest.AssertNotRecorded(t, e.p.Pool, genactivity.AdminEggDelete, activitytest.HasSubject("egg", r.ID)) // egg_in_use: no event
}

func (e *env) server(nodeID, eggID, greeting string) string {
	e.t.Helper()
	res := e.do(http.MethodPost, "/api/application/servers", map[string]any{"name": "s", "node_id": nodeID, "egg": "egg_id", "egg_id": eggID,
		"limits":    map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048},
		"variables": []any{map[string]any{"env_name": "HALVO_TEST_GREETING", "value": greeting}}})
	if res.Status != http.StatusCreated {
		e.t.Fatalf("create server: %d %s", res.Status, res.Body)
	}
	var s struct {
		ID string `json:"id"`
	}
	res.JSON(e.t, &s)
	return s.ID
}

// AC-14: delete racing a server create never leaves a server with a
// deleted egg; an update racing a create never stores values validated
// against the old definition.
// AC: SPEC-0002 AC-14
func TestEggRaces(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := e.p.EnrollNode("race")
	d.MustHello(t)
	pause := func(set func(func(context.Context, pgx.Tx) error)) (locked, release chan struct{}) {
		locked, release = make(chan struct{}), make(chan struct{})
		set(func(context.Context, pgx.Tx) error {
			close(locked)
			<-release
			return nil
		})
		return locked, release
	}
	// 1. The create holds FOR SHARE; the delete waits and then sees the server.
	egg := e.p.CreateEgg(e.root, paneltest.EggDefinition())
	locked, release := pause(e.p.App.Servers.SetBeforeCommit)
	created := make(chan string, 1)
	go func() { created <- e.server(d.NodeID, egg.ID, "a") }()
	paneltest.Wait(t, locked)
	e.p.App.Servers.SetBeforeCommit(nil)
	deleted := make(chan paneltest.Response, 1)
	go func() { deleted <- e.do(http.MethodDelete, "/api/application/eggs/"+egg.ID, nil) }()
	e.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	<-created
	if res := <-deleted; res.Status != http.StatusConflict || res.Code() != "egg_in_use" {
		t.Fatalf("delete racing create: %d %s", res.Status, res.Body)
	}
	// 2. The delete holds FOR UPDATE; the create waits and then finds no egg.
	egg2 := e.p.CreateEgg(e.root, paneltest.EggDefinition())
	locked, release = pause(e.p.App.Eggs.SetBeforeCommit)
	deleted = make(chan paneltest.Response, 1)
	go func() { deleted <- e.do(http.MethodDelete, "/api/application/eggs/"+egg2.ID, nil) }()
	paneltest.Wait(t, locked)
	e.p.App.Eggs.SetBeforeCommit(nil)
	createRes := make(chan paneltest.Response, 1)
	go func() {
		createRes <- e.do(http.MethodPost, "/api/application/servers", map[string]any{"name": "s", "node_id": d.NodeID, "egg": "egg_id", "egg_id": egg2.ID,
			"limits": map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048}})
	}()
	e.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	if res := <-deleted; res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	if res := <-createRes; res.Status != http.StatusNotFound {
		t.Fatalf("create after delete: %d %s", res.Status, res.Body)
	}
	var orphans int
	_ = e.p.Pool.QueryRow(ctx, "SELECT count(*) FROM servers.servers s LEFT JOIN eggs.eggs e ON e.id = s.egg_id WHERE e.id IS NULL").Scan(&orphans)
	if orphans != 0 {
		t.Fatalf("%d servers without an egg", orphans)
	}
	// 3. The update holds FOR NO KEY UPDATE with a tightened rule; a create with a
	// value valid only under the old rules waits and is then rejected.
	egg3 := e.p.CreateEgg(e.root, paneltest.EggDefinition())
	tight := paneltest.EggDefinition()
	tight.Variables[0].Rules.Patterns = []string{"^Halvo"}
	locked, release = pause(e.p.App.Eggs.SetBeforeCommit)
	updated := make(chan paneltest.Response, 1)
	go func() {
		updated <- e.do(http.MethodPut, "/api/application/eggs/"+egg3.ID, map[string]any{"expected_version": 1, "definition": eggBody(tight)})
	}()
	paneltest.Wait(t, locked)
	e.p.App.Eggs.SetBeforeCommit(nil)
	createRes = make(chan paneltest.Response, 1)
	go func() {
		createRes <- e.do(http.MethodPost, "/api/application/servers", map[string]any{"name": "s", "node_id": d.NodeID, "egg": "egg_id", "egg_id": egg3.ID,
			"limits":    map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048},
			"variables": []any{map[string]any{"env_name": "HALVO_TEST_GREETING", "value": "Old rules only"}}})
	}()
	e.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	if res := <-updated; res.Status != http.StatusOK {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	if res := <-createRes; res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), "/variables/0/value") {
		t.Fatalf("create against the new rules: %d %s", res.Status, res.Body)
	}
	// 4. The create holds FOR SHARE with a value; the update waits and then
	// refuses the tightened rule the stored value would violate.
	egg4 := e.p.CreateEgg(e.root, paneltest.EggDefinition())
	locked, release = pause(e.p.App.Servers.SetBeforeCommit)
	go func() { created <- e.server(d.NodeID, egg4.ID, "Old rules only") }()
	paneltest.Wait(t, locked)
	e.p.App.Servers.SetBeforeCommit(nil)
	updated = make(chan paneltest.Response, 1)
	go func() {
		updated <- e.do(http.MethodPut, "/api/application/eggs/"+egg4.ID, map[string]any{"expected_version": 1, "definition": eggBody(tight)})
	}()
	e.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	<-created
	if res := <-updated; res.Status != http.StatusUnprocessableEntity || res.Code() != "egg_update_incompatible" {
		t.Fatalf("update racing create: %d %s", res.Status, res.Body)
	}

}

// pauseAt pauses the first transaction that reaches the named step until
// release is closed.
func pauseAt(svc interface{ SetTestPoint(func(string)) }, name string) (reached, release chan struct{}) {
	reached, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	svc.SetTestPoint(func(n string) {
		if n != name {
			return
		}
		once.Do(func() {
			close(reached)
			<-release
		})
	})
	return reached, release
}

// TASK-0017 review, blocker 2: confirm and delete take the egg before the
// preview (doc.go). Delete holds the egg row; confirm of a preview that
// matches it must wait for the egg without holding the preview, so the
// delete's ON DELETE SET NULL on the preview can proceed: no deadlock.
func TestConfirmDeleteLockOrder(t *testing.T) {
	e := newEnv(t)
	first := e.previewOf(e.importContent(sourceEgg("First", "X")))
	res := e.confirm(first.ID, nil)
	var egg record
	res.JSON(t, &egg)
	p := e.previewOf(e.importContent(sourceEgg("Second", "X")))
	if p.Match == nil || p.Match.EggID != egg.ID {
		t.Fatalf("no match: %+v", p.Match)
	}
	reached, release := pauseAt(e.p.App.Eggs, "delete:egg-locked")
	deleted := make(chan paneltest.Response, 1)
	go func() { deleted <- e.do(http.MethodDelete, "/api/application/eggs/"+egg.ID, nil) }()
	paneltest.Wait(t, reached)
	confirmed := make(chan paneltest.Response, 1)
	go func() { confirmed <- e.confirm(p.ID, map[string]any{"expected_version": 1}) }()
	e.p.WaitReadyOrBlocked(t, make(chan struct{}))
	select {
	case r := <-confirmed:
		t.Fatalf("confirm finished while the delete held the egg: %d %s", r.Status, r.Body)
	default:
	}
	close(release)
	e.p.App.Eggs.SetTestPoint(nil)
	if r := <-deleted; r.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}
	// The matched egg is gone: confirm creates a new egg.
	if r := <-confirmed; r.Status != http.StatusCreated {
		t.Fatalf("confirm after the delete: %d %s", r.Status, r.Body)
	}
	if strings.Contains(e.p.Logs.String(), "40P01") || strings.Contains(e.p.Logs.String(), "deadlock") {
		t.Fatal("a deadlock was detected")
	}
}

// Preview creation locks the matched egg (FOR SHARE) before the quota
// row: a preview racing the egg's delete waits and ends without a match.
func TestPreviewDeleteLockOrder(t *testing.T) {
	e := newEnv(t)
	first := e.previewOf(e.importContent(sourceEgg("First", "X")))
	res := e.confirm(first.ID, nil)
	var egg record
	res.JSON(t, &egg)
	reached, release := pauseAt(e.p.App.Eggs, "delete:egg-locked")
	deleted := make(chan paneltest.Response, 1)
	go func() { deleted <- e.do(http.MethodDelete, "/api/application/eggs/"+egg.ID, nil) }()
	paneltest.Wait(t, reached)
	imported := make(chan paneltest.Response, 1)
	go func() { imported <- e.importContent(sourceEgg("Second", "X")) }()
	e.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	e.p.App.Eggs.SetTestPoint(nil)
	if r := <-deleted; r.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}
	p := e.previewOf(<-imported)
	if p.Match != nil {
		t.Fatalf("preview matches a deleted egg: %+v", p.Match)
	}
}

func (e *env) export(eggID, query string) paneltest.Response {
	e.t.Helper()
	res := e.do(http.MethodGet, "/api/application/eggs/"+eggID+"/export"+query, nil)
	if res.Status != http.StatusOK {
		e.t.Fatalf("export %s: %d %s", query, res.Status, res.Body)
	}
	return res
}

// ADR-0048 §1: the export is a bounded download with a safe name, leaves the
// egg as it is, records no event and imports back into the same egg.
//
// Task: TASK-0569 AC-01
// AC: SPEC-0013 AC-09
func TestEggExport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	def := paneltest.EggDefinition()
	def.Name = `Ünsafe/../"Egg"`
	egg := e.p.CreateEgg(e.root, def)
	row := func() string {
		var s string
		if err := e.p.Pool.QueryRow(ctx, "SELECT (to_jsonb(g) - 'export_uuid')::text FROM eggs.eggs g WHERE id = $1", egg.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before, last := row(), activitytest.LastID(t, e.p.Pool)
	canon, _ := format.Canonical(def)

	// Concurrent first exports agree on one stored UUID.
	var wg sync.WaitGroup
	uuids := make([]string, 8)
	for i := range uuids {
		wg.Go(func() {
			var f struct {
				UUID string `json:"uuid"`
			}
			res := e.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs/" + egg.ID + "/export", Cookie: e.admin})
			_ = json.Unmarshal(res.Body, &f)
			uuids[i] = f.UUID
		})
	}
	wg.Wait()
	var stored string
	if err := e.p.Pool.QueryRow(ctx, "SELECT export_uuid FROM eggs.eggs WHERE id = $1", egg.ID).Scan(&stored); err != nil || len(stored) != 36 {
		t.Fatalf("stored UUID %q: %v", stored, err)
	}
	for _, u := range uuids {
		if u != stored {
			t.Errorf("exported UUIDs %v, stored %s", uuids, stored)
			break
		}
	}

	for _, c := range []struct{ query, contentType, file, format string }{
		{"", "application/json", "egg-nsafe-egg.json", "halvo.egg/v1"},
		{"?format=halvo&encoding=yaml", "application/yaml", "egg-nsafe-egg.yaml", "halvo.egg/v1"},
		{"?format=ptdl_v2", "application/json", "egg-nsafe-egg.json", "PTDL_v2"},
		{"?format=plcn_v3&encoding=json", "application/json", "egg-nsafe-egg.json", "PLCN_v3"},
		{"?format=plcn_v3&encoding=yaml&include_hidden_defaults=true", "application/yaml", "egg-nsafe-egg.yaml", "PLCN_v3"},
	} {
		res := e.export(egg.ID, c.query)
		for name, want := range map[string]string{"Content-Type": c.contentType, "Content-Disposition": `attachment; filename="` + c.file + `"`,
			"X-Content-Type-Options": "nosniff", "Cache-Control": "no-store"} {
			if got := res.Header.Get(name); got != want {
				t.Errorf("%s: %s is %q, want %q", c.query, name, got, want)
			}
		}
		// The import matches this egg by the exported UUID (upsert).
		p := e.previewOf(e.importContent(string(res.Body)))
		if p.Format != c.format || p.Match == nil || p.Match.EggID != egg.ID || p.SourceUUID == nil || *p.SourceUUID != stored {
			t.Errorf("%s: imported as %s, match %+v, UUID %v", c.query, p.Format, p.Match, p.SourceUUID)
		}
		if c.format == "halvo.egg/v1" && string(p.Definition) != string(canon) {
			t.Errorf("%s: another definition: %s", c.query, p.Definition)
		}
	}
	for query, ptr := range map[string]string{"?format=ptdl_v2&encoding=yaml": "/encoding", "?encoding=toml": "/encoding", "?format=ptdl_v1": "/format"} {
		res := e.do(http.MethodGet, "/api/application/eggs/"+egg.ID+"/export"+query, nil)
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" || !strings.Contains(string(res.Body), `"pointer":"`+ptr+`"`) {
			t.Errorf("%s: %d %s", query, res.Status, res.Body)
		}
	}
	if after := row(); after != before {
		t.Errorf("the export changed the egg:\n%s\n%s", before, after)
	}
	for _, name := range []genactivity.Name{genactivity.AdminEggUpdate, genactivity.AdminEggDuplicate, genactivity.AdminEggCreate} {
		activitytest.AssertNotRecorded(t, e.p.Pool, name, activitytest.After(last))
	}

	// An imported egg keeps the UUID and update URL it came with.
	imported := e.confirm(e.previewOf(e.importContent(sourceEgg("Imported", "X"))).ID, nil)
	var r record
	imported.JSON(t, &r)
	body := string(e.export(r.ID, "?format=plcn_v3").Body)
	if !strings.Contains(body, plcnUUID) || !strings.Contains(body, "https://example.com/egg.json") {
		t.Errorf("provenance of the imported egg: %s", body)
	}
	var none *string
	if err := e.p.Pool.QueryRow(ctx, "SELECT export_uuid FROM eggs.eggs WHERE id = $1", r.ID).Scan(&none); err != nil || none != nil {
		t.Errorf("an imported egg got the export UUID %v: %v", none, err)
	}
	missing := strings.Replace(egg.ID, egg.ID[4:], "01m82v7m00ee9a1gxjf9j38rc6", 1)
	for _, path := range []string{"/export", "/export/report"} {
		if res := e.do(http.MethodGet, "/api/application/eggs/"+missing+path, nil); res.Status != http.StatusNotFound || res.Code() != "not_found" {
			t.Errorf("%s of an unknown egg: %d %s", path, res.Status, res.Body)
		}
	}
}

// The report names what the download leaves out before the admin takes it.
//
// Task: TASK-0569 AC-01
// AC: SPEC-0013 AC-09
func TestEggExportReport(t *testing.T) {
	e := newEnv(t)
	var r record
	e.confirm(e.previewOf(e.importContent(sourceEgg("Report", "SRC-MARKER"))).ID, nil).JSON(t, &r)
	report := func(query string) string {
		res := e.do(http.MethodGet, "/api/application/eggs/"+r.ID+"/export/report"+query, nil)
		if res.Status != http.StatusOK {
			t.Fatalf("report %s: %d %s", query, res.Status, res.Body)
		}
		return strings.TrimSpace(string(res.Body))
	}
	blanked := `"lossy":[{"code":"hidden_default_blanked","message_key":"egg.export.hidden_default_blanked","pointer":"/variables/1/default"}],"hidden_defaults":["TOKEN"]`
	for query, want := range map[string]string{
		"":                               `{"format":"halvo",` + blanked + `}`,
		"?format=plcn_v3":                `{"format":"plcn_v3",` + blanked + `}`,
		"?include_hidden_defaults=true":  `{"format":"halvo","lossy":[],"hidden_defaults":[]}`,
		"?include_hidden_defaults=false": `{"format":"halvo",` + blanked + `}`,
	} {
		var got, exp any
		if err := json.Unmarshal([]byte(report(query)), &got); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(want), &exp)
		if fmt.Sprint(got) != fmt.Sprint(exp) {
			t.Errorf("%s: %v, want %v", query, got, exp)
		}
	}
	if res := e.do(http.MethodGet, "/api/application/eggs/"+r.ID+"/export/report?format=x", nil); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), "/format") {
		t.Errorf("unknown format: %d %s", res.Status, res.Body)
	}
}

// S-13 (AC-06): an export holds egg data only. Every value of the panel that
// must not leave it is a canary here, and none is in any export or log line.
//
// Task: TASK-0569 AC-01
// AC: SPEC-0013 AC-09
func TestEggExportHoldsNoSecret(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var r record
	src := strings.Replace(sourceEgg("Canary", "HIDDEN-CANARY"), `"name":"Jar"`, `"name":"Greeting","env_variable":"HALVO_TEST_GREETING","default_value":"hi","user_viewable":true,"user_editable":true,"rules":["nullable","string"]},{"name":"Jar"`, 1)
	e.confirm(e.previewOf(e.importContent(src)).ID, nil).JSON(t, &r)
	// A stored URL with user info (an older import) is a credential.
	if _, err := e.p.Pool.Exec(ctx, "UPDATE eggs.eggs SET source_update_url = 'https://user:URL-CANARY@example.com/egg.json' WHERE id = $1", r.ID); err != nil {
		t.Fatal(err)
	}
	d := e.p.EnrollNode("NODE-CANARY")
	d.MustHello(t)
	server := e.server(d.NodeID, r.ID, "SERVER-VALUE-CANARY")
	var sha, created string
	if err := e.p.Pool.QueryRow(ctx, "SELECT source_sha256, to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US') FROM eggs.eggs WHERE id = $1", r.ID).Scan(&sha, &created); err != nil {
		t.Fatal(err)
	}
	canaries := []string{r.ID, r.ID[4:], server, d.NodeID, e.root.ID, sha, created, "URL-CANARY", "NODE-CANARY", "SERVER-VALUE-CANARY", "egg_", "srv_", "usr_", "node_", "127.0.0.1", "localhost"}
	for _, q := range []string{"?format=halvo", "?format=halvo&encoding=yaml", "?format=ptdl_v2", "?format=plcn_v3", "?format=plcn_v3&encoding=yaml"} {
		body := string(e.export(r.ID, q).Body)
		for _, c := range append(canaries, "HIDDEN-CANARY") {
			if strings.Contains(body, c) {
				t.Errorf("%s contains %q", q, c)
			}
		}
		body = string(e.export(r.ID, q+"&include_hidden_defaults=true").Body)
		if !strings.Contains(body, "HIDDEN-CANARY-hidden") {
			t.Errorf("%s: the requested hidden default is missing", q)
		}
		for _, c := range canaries {
			if strings.Contains(body, c) {
				t.Errorf("%s with hidden defaults contains %q", q, c)
			}
		}
	}
	for _, c := range []string{"HIDDEN-CANARY", "URL-CANARY", "SERVER-VALUE-CANARY"} {
		if strings.Contains(e.p.Logs.String(), c) {
			t.Errorf("the log contains %q", c)
		}
	}
}

// AC-02: the copy is an independent egg with the new name and no servers.
//
// Task: TASK-0569 AC-02
func TestEggDuplicate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var src record
	e.confirm(e.previewOf(e.importContent(strings.Replace(sourceEgg("Original", "X"), "SERVER_JARFILE", "HALVO_TEST_GREETING", 2))).ID, nil).JSON(t, &src)
	d := e.p.EnrollNode("dup")
	d.MustHello(t)
	e.server(d.NodeID, src.ID, "Hello")
	duplicate := func(body any) paneltest.Response {
		return e.do(http.MethodPost, "/api/application/eggs/"+src.ID+"/duplicate", body)
	}

	res := duplicate(map[string]any{"name": "Copy"})
	if res.Status != http.StatusCreated {
		t.Fatalf("duplicate: %d %s", res.Status, res.Body)
	}
	var dup record
	res.JSON(t, &dup)
	want := strings.Replace(string(src.Definition), `"name":"Original"`, `"name":"Copy"`, 1)
	if dup.ID == src.ID || dup.Version != 1 || dup.ServerCount != 0 || dup.Source != nil || string(dup.Definition) != want {
		t.Fatalf("copy: %s", res.Body)
	}
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggDuplicate, activitytest.Actor(genactivity.UserActor, e.root.ID),
		activitytest.HasSubject("egg", dup.ID), activitytest.Props(map[string]any{"name": "Copy"}))

	// Independent: own export UUID, own servers and variables; changing or
	// deleting one leaves the other.
	if body := string(e.export(dup.ID, "").Body); strings.Contains(body, plcnUUID) || strings.Contains(body, "example.com") {
		t.Errorf("the copy exports the original's provenance: %s", body)
	}
	e.server(d.NodeID, dup.ID, "Copy server")
	var changed map[string]any
	_ = json.Unmarshal(dup.Definition, &changed)
	changed["description"] = "changed"
	if res := e.do(http.MethodPut, "/api/application/eggs/"+dup.ID, map[string]any{"expected_version": 1, "definition": changed}); res.Status != http.StatusOK {
		t.Fatalf("update of the copy: %d %s", res.Status, res.Body)
	}
	var now record
	e.do(http.MethodGet, "/api/application/eggs/"+src.ID, nil).JSON(t, &now)
	if string(now.Definition) != string(src.Definition) || now.Version != 1 || now.ServerCount != 1 || now.Source == nil {
		t.Errorf("the original changed: %+v", now)
	}
	second := duplicate(map[string]any{"name": "Copy"}) // names are not unique
	var again record
	second.JSON(t, &again)
	if second.Status != http.StatusCreated || again.ID == dup.ID {
		t.Fatalf("second copy: %d %s", second.Status, second.Body)
	}
	if res := e.do(http.MethodDelete, "/api/application/eggs/"+again.ID, nil); res.Status != http.StatusNoContent {
		t.Errorf("delete of a copy: %d %s", res.Status, res.Body)
	}

	var before, after int
	_ = e.p.Pool.QueryRow(ctx, "SELECT count(*) FROM eggs.eggs").Scan(&before)
	for name, body := range map[string]any{"empty name": map[string]any{"name": ""}, "long name": map[string]any{"name": strings.Repeat("n", 65)},
		"control character": map[string]any{"name": "a\nb"}, "no name": map[string]any{}, "no text": map[string]any{"name": 1}} {
		if res := duplicate(body); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"pointer":"/name"`) {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	if res := duplicate(map[string]any{"name": "x", "extra": 1}); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"pointer":"/extra"`) {
		t.Errorf("unknown member: %d %s", res.Status, res.Body)
	}
	if res := e.do(http.MethodPost, "/api/application/eggs/egg_01m82v7m00ee9a1gxjf9j38rc6/duplicate", map[string]any{"name": "x"}); res.Status != http.StatusNotFound {
		t.Errorf("unknown egg: %d %s", res.Status, res.Body)
	}
	_ = e.p.Pool.QueryRow(ctx, "SELECT count(*) FROM eggs.eggs").Scan(&after)
	if after != before {
		t.Errorf("a refused duplicate left %d eggs, before %d", after, before)
	}
}

// S-01: export and report need admin.eggs.read, duplicate admin.eggs.manage;
// a user without a role and a delegated admin without the key are refused.
//
// Task: TASK-0569 AC-01 AC-02
// AC: SPEC-0013 AC-09
func TestEggExportPermissions(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer())
	for _, c := range []struct {
		name, cookie      string
		export, duplicate int
	}{
		{"user", e.p.Login(e.p.CreateUser("user", false)), http.StatusForbidden, http.StatusForbidden},
		{"other role", e.delegate("nodes", "admin.nodes.read"), http.StatusForbidden, http.StatusForbidden},
		{"egg reader", e.delegate("reader", "admin.eggs.read"), http.StatusOK, http.StatusForbidden},
		{"egg manager", e.delegate("manager", "admin.eggs.read", "admin.eggs.manage"), http.StatusOK, http.StatusCreated},
		{"no session", "", http.StatusUnauthorized, http.StatusUnauthorized},
	} {
		for _, path := range []string{"/export", "/export?format=ptdl_v2&include_hidden_defaults=true", "/export/report"} {
			res := e.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs/" + egg.ID + path, Cookie: c.cookie})
			if res.Status != c.export || (c.export != http.StatusOK && strings.Contains(string(res.Body), format.TestServerEggName)) {
				t.Errorf("%s %s: %d %s", c.name, path, res.Status, res.Body)
			}
		}
		res := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/eggs/" + egg.ID + "/duplicate", Cookie: c.cookie, Body: map[string]any{"name": c.name}})
		if res.Status != c.duplicate {
			t.Errorf("%s duplicate: %d %s", c.name, res.Status, res.Body)
		}
	}
}

// shellSource is sourceEgg with a startup line that needs a shell.
func shellSource(name string) string {
	return strings.Replace(sourceEgg(name, "X"), `"java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}"`, `"./update.sh && java -jar {{SERVER_JARFILE}} | tee $(date +%F).log"`, 1)
}

const shellTemplate = `./update.sh && java -jar {{var.SERVER_JARFILE}} | tee $(date +%F).log`

// modeOf reads the startup mode and the installer rootfs of a definition.
func modeOf(t *testing.T, raw json.RawMessage) (mode, rootfs, line string) {
	t.Helper()
	var d struct {
		StartupMode string `json:"startup_mode"`
		Install     *struct {
			Rootfs string `json:"rootfs"`
		} `json:"install"`
		Startup []struct {
			Argv []string `json:"argv"`
		} `json:"startup"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if d.Install != nil {
		rootfs = d.Install.Rootfs
	}
	return d.StartupMode, rootfs, strings.Join(d.Startup[0].Argv, "\x00")
}

// negotiateV113 adds v1.13 for one test, as the release that builds all of
// its features will. The tests that use it do not run in parallel.
func negotiateV113(t *testing.T) {
	t.Helper()
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
}

// AC-02: an egg reaches shell mode only by an admin with admin.eggs.manage
// who confirms a preview that shows it, or sets it through the egg API. An
// import and an update from the source change no egg by themselves, and the
// mode is visible in the preview, the egg and the list (SPEC-0002 D63, D67).
// Task: TASK-0564 AC-02
func TestEggShellMode(t *testing.T) {
	e := newEnv(t)
	manager := e.delegate("manager", "admin.eggs.read", "admin.eggs.manage")
	reader := e.delegate("reader", "admin.eggs.read")
	as := func(cookie, method, path string, body any) paneltest.Response {
		return e.p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
	}
	get := func(id string) record {
		t.Helper()
		var r record
		res := e.do(http.MethodGet, "/api/application/eggs/"+id, nil)
		if res.Status != http.StatusOK {
			t.Fatalf("get egg: %d %s", res.Status, res.Body)
		}
		res.JSON(t, &r)
		return r
	}
	listed := func() map[string]string {
		t.Helper()
		var list struct {
			Data []struct {
				ID          string  `json:"id"`
				StartupMode *string `json:"startup_mode"`
			} `json:"data"`
		}
		res := e.do(http.MethodGet, "/api/application/eggs", nil)
		res.JSON(t, &list)
		out := map[string]string{}
		for _, r := range list.Data {
			if out[r.ID] = "absent"; r.StartupMode != nil {
				out[r.ID] = *r.StartupMode
			}
		}
		return out
	}

	// An argv egg with a source URL and a server.
	e.mu.Lock()
	e.serve = sourceEgg("Served", "X")
	e.mu.Unlock()
	res := e.confirm(e.previewOf(e.importURL("https://example.com/egg.json")).ID, nil)
	var egg record
	res.JSON(t, &egg)
	if res.Status != http.StatusCreated {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	if mode, rootfs, _ := modeOf(t, egg.Definition); mode != "" || rootfs != "" || listed()[egg.ID] != "absent" {
		t.Fatalf("argv egg shows mode %q, rootfs %q, list %v", mode, rootfs, listed())
	}
	negotiateV113(t)
	d := e.p.EnrollNode("shell")
	d.Contract = "v1.12"
	d.MustHello(t)
	res = e.do(http.MethodPost, "/api/application/servers", map[string]any{"name": "s", "node_id": d.NodeID, "egg": "egg_id", "egg_id": egg.ID,
		"limits": map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048}})
	var srv struct {
		ID         string `json:"id"`
		Generation int64  `json:"generation"`
	}
	res.JSON(t, &srv)
	if res.Status != http.StatusCreated {
		t.Fatalf("create server: %d %s", res.Status, res.Body)
	}
	generation := func() (g int64) {
		if err := e.p.Pool.QueryRow(context.Background(), "SELECT generation FROM servers.servers WHERE id = $1", srv.ID).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}

	// The source moves to a line that needs a shell. The refresh shows it and
	// changes nothing.
	e.mu.Lock()
	e.serve = shellSource("Served")
	e.mu.Unlock()
	if res := as(reader, http.MethodPost, "/api/application/eggs/"+egg.ID+"/refresh", nil); res.Status != http.StatusForbidden {
		t.Fatalf("refresh as reader: %d", res.Status)
	}
	p := e.previewOf(as(manager, http.MethodPost, "/api/application/eggs/"+egg.ID+"/refresh", nil))
	mode, rootfs, line := modeOf(t, p.Definition)
	if mode != "shell" || rootfs != "writable" || line != shellTemplate || p.ErrorCount != 0 || p.Match == nil || p.Match.EggID != egg.ID {
		t.Fatalf("preview: mode %q rootfs %q line %q errors %d match %+v", mode, rootfs, line, p.ErrorCount, p.Match)
	}
	shown := false
	for _, i := range p.Issues {
		shown = shown || i.Severity == "warning" && i.Code == "startup_shell_construct"
	}
	if !shown {
		t.Errorf("the preview does not report the shell construct: %+v", p.Issues)
	}
	if now := get(egg.ID); string(now.Definition) != string(egg.Definition) || now.Version != 1 || generation() != srv.Generation || listed()[egg.ID] != "absent" {
		t.Fatalf("the refresh alone changed the egg: %s", now.Definition)
	}

	// Without admin.eggs.manage no request sets the mode, also not on a
	// preview someone else opened.
	shell := map[string]any{}
	if err := json.Unmarshal(p.Definition, &shell); err != nil {
		t.Fatal(err)
	}
	user := e.p.Login(e.p.CreateUser("user", false))
	for who, cookie := range map[string]string{"reader": reader, "user": user} {
		for _, r := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, "/api/application/eggs", map[string]any{"definition": shell}},
			{http.MethodPut, "/api/application/eggs/" + egg.ID, map[string]any{"expected_version": 1, "definition": shell}},
			{http.MethodPost, "/api/application/egg-imports", map[string]any{"source_kind": "content", "content": shellSource("Other"), "url": nil}},
			{http.MethodPost, "/api/application/egg-imports/" + p.ID + "/confirm", map[string]any{"target_egg_id": egg.ID, "expected_version": 1, "definition": nil}},
		} {
			if res := as(cookie, r.method, r.path, r.body); res.Status != http.StatusForbidden {
				t.Errorf("%s: %s %s: %d %s", who, r.method, r.path, res.Status, res.Body)
			}
		}
	}

	// No server endpoint knows the mode or a startup line (S-01).
	for _, r := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPost, "/api/application/servers", map[string]any{"name": "s", "node_id": d.NodeID, "egg": "egg_id", "egg_id": egg.ID,
			"limits": map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048}}},
		{http.MethodPatch, "/api/application/servers/" + srv.ID + "/startup", map[string]any{}},
		{http.MethodPatch, "/api/client/servers/" + srv.ID + "/startup", map[string]any{}},
	} {
		for member, value := range map[string]any{"startup_mode": "shell", "startup": "id; ls", "argv": []string{"id; ls"}, "rootfs": "writable"} {
			body := maps.Clone(r.body)
			body[member] = value
			if res := e.do(r.method, r.path, body); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"pointer":"/`+member+`"`) {
				t.Errorf("%s %s with %s: %d %s", r.method, r.path, member, res.Status, res.Body)
			}
		}
	}
	if now := get(egg.ID); string(now.Definition) != string(egg.Definition) || generation() != srv.Generation {
		t.Fatalf("a refused request changed the egg: %s", now.Definition)
	}

	// The server's node cannot run the egg yet, so neither way in is open; the
	// answer names the server (D72).
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "/api/application/eggs/" + egg.ID, map[string]any{"expected_version": 1, "definition": shell}},
		{http.MethodPost, "/api/application/egg-imports/" + p.ID + "/confirm", map[string]any{"target_egg_id": nil, "expected_version": 1, "definition": nil}},
	} {
		res := as(manager, r.method, r.path, r.body)
		if body := string(res.Body); res.Status != http.StatusServiceUnavailable || res.Code() != "feature_unavailable" ||
			!strings.Contains(body, `"node_outdated"`) || !strings.Contains(body, srv.ID) {
			t.Errorf("%s %s on an older node: %d %s", r.method, r.path, res.Status, body)
		}
	}
	if now := get(egg.ID); string(now.Definition) != string(egg.Definition) || now.Version != 1 || generation() != srv.Generation {
		t.Fatalf("a refused update changed the egg: %s", now.Definition)
	}
	d.Contract = "v1.13"
	d.MustHello(t)

	// The admin action: confirming the preview. It is an egg update (D17).
	res = as(manager, http.MethodPost, "/api/application/egg-imports/"+p.ID+"/confirm", map[string]any{"target_egg_id": nil, "expected_version": 1, "definition": nil})
	if res.Status != http.StatusOK {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	now := get(egg.ID)
	if mode, rootfs, line := modeOf(t, now.Definition); mode != "shell" || rootfs != "writable" || line != shellTemplate || string(now.Definition) != string(p.Definition) {
		t.Fatalf("confirmed egg: %s", now.Definition)
	}
	if listed()[egg.ID] != "shell" || now.Version != 2 || generation() != srv.Generation+1 {
		t.Fatalf("list %v version %d generation %d", listed(), now.Version, generation())
	}
	updates := func(changed ...string) {
		t.Helper()
		activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggUpdate, activitytest.HasSubject("egg", egg.ID), activitytest.Props(map[string]any{"changed": changed}))
	}
	updates("definition", "source", "startup_mode")

	// The editor is the other way in and out; the explicit default is argv.
	put := func(version int, def map[string]any) {
		t.Helper()
		if res := as(manager, http.MethodPut, "/api/application/eggs/"+egg.ID, map[string]any{"expected_version": version, "definition": def}); res.Status != http.StatusOK {
			t.Fatalf("update: %d %s", res.Status, res.Body)
		}
	}
	argv := map[string]any{}
	if err := json.Unmarshal(egg.Definition, &argv); err != nil {
		t.Fatal(err)
	}
	argv["startup_mode"] = "argv"
	put(2, argv)
	if now := get(egg.ID); string(now.Definition) != string(egg.Definition) || listed()[egg.ID] != "absent" {
		t.Fatalf("argv definition after the round trip: %s", now.Definition)
	}
	updates("definition", "startup_mode")
	shell["description"] = "again"
	put(3, shell)
	shell["description"] = "same mode"
	put(4, shell)
	updates("definition")
	if listed()[egg.ID] != "shell" || generation() != srv.Generation+4 {
		t.Fatalf("list %v generation %d", listed(), generation())
	}

	// A new egg from an import is confirmed the same way.
	other := e.previewOf(e.importContent(strings.Replace(shellSource("Second"), plcnUUID, "6da37ef6-58da-4169-90a6-e683e1721247", 1)))
	if len(listed()) != 1 {
		t.Fatalf("an unconfirmed import is listed: %v", listed())
	}
	res = e.confirm(other.ID, nil)
	var second record
	res.JSON(t, &second)
	if res.Status != http.StatusCreated || listed()[second.ID] != "shell" {
		t.Fatalf("second egg: %d %s", res.Status, res.Body)
	}

	// The validator's pointers reach the editor.
	for pointer, mut := range map[string]func(d map[string]any){
		"/definition/startup_mode":         func(d map[string]any) { d["startup_mode"] = "bash" },
		"/definition/startup/0/argv":       func(d map[string]any) { d["startup"] = []any{map[string]any{"label": "x", "argv": []any{"a", "b"}}} },
		"/definition/startup/0/argv/0":     func(d map[string]any) { d["startup"] = []any{map[string]any{"label": "x", "argv": []any{"a\nb"}}} },
		"/definition/variables/0/env_name": func(d map[string]any) { shellVariable(d, "BASH_ENV") },
		"/definition/runtime":              func(d map[string]any) { d["runtime"] = "jvm" },
		"/definition/install/rootfs":       func(d map[string]any) { d["install"].(map[string]any)["rootfs"] = "rw" }, //nolint:forcetypeassert // test fixture
	} {
		var def map[string]any
		if err := json.Unmarshal(second.Definition, &def); err != nil {
			t.Fatal(err)
		}
		mut(def)
		res := e.do(http.MethodPut, "/api/application/eggs/"+second.ID, map[string]any{"expected_version": 1, "definition": def})
		if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"pointer":"`+pointer+`"`) {
			t.Errorf("%s: %d %s", pointer, res.Status, res.Body)
		}
	}
}

// shellVariable renames the first variable of a definition.
func shellVariable(d map[string]any, name string) {
	d["variables"].([]any)[0].(map[string]any)["env_name"] = name //nolint:forcetypeassert // test fixture
}

// named is the definition of the update tests.
func named(name string) format.Definition {
	d := paneltest.EggDefinition()
	d.Name = name
	return d
}

// put serves def as the export file name, exported at a day of December: the
// day changes the file, not the egg.
func (e *env) put(name string, day int, def format.Definition) {
	e.t.Helper()
	canon, err := format.Canonical(def)
	if err != nil {
		e.t.Fatal(err)
	}
	id := sha256.Sum256([]byte(name))
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	e.putRaw(name, fmt.Sprintf(`{"format":"halvo.egg-export/v1","exported_at":"2026-12-%02dT00:00:00Z","uuid":"%x-%x-%x-%x-%x",
		"update_url":"https://example.com/files/%s","icon":null,"definition":%s}`, day, id[:4], id[4:6], id[6:8], id[8:10], id[10:16], name, canon))
}

func (e *env) putRaw(name, file string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.files[name] = file
}

func (e *env) fetches(name string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hits[name]
}

// imported serves the egg name and imports it.
func (e *env) imported(name string) string {
	e.t.Helper()
	e.put(name, 1, named(name))
	e.mu.Lock()
	file := e.files[name]
	e.mu.Unlock()
	res := e.confirm(e.previewOf(e.importContent(file)).ID, nil)
	var r record
	res.JSON(e.t, &r)
	if res.Status != http.StatusCreated {
		e.t.Fatalf("import %s: %d %s", name, res.Status, res.Body)
	}
	return r.ID
}

// service is an eggs service of its own on the panel of e; d sets what differs.
func (e *env) service(d eggs.Deps) *eggs.Service {
	e.t.Helper()
	if d.Fetcher == nil {
		client, err := safehttp.NewPublic(safehttp.PublicConfig{MaxRedirects: 3, RootCAs: e.web.Config.RootCAs,
			Resolver: e.web.Config.Resolver, Dialer: e.web.Config.Dialer})
		if err != nil {
			e.t.Fatal(err)
		}
		d.Fetcher = client.Unary()
	}
	if d.Pool == nil {
		d.Pool = e.p.Pool
	}
	d.Clock, d.Authz = e.p.Clock, e.p.App.Authz
	s, err := eggs.NewService(d)
	if err != nil {
		e.t.Fatal(err)
	}
	s.SetServers(e.p.App.Servers)
	return s
}

// edit replaces the definition of an egg by hand.
func (e *env) edit(id string, version int64, def format.Definition) {
	e.t.Helper()
	if res := e.do(http.MethodPut, "/api/application/eggs/"+id, map[string]any{"expected_version": version, "definition": eggBody(def)}); res.Status != http.StatusOK {
		e.t.Fatalf("edit: %d %s", res.Status, res.Body)
	}
}

type marker struct {
	Version         int64           `json:"version"`
	Definition      json.RawMessage `json:"definition"`
	UpdateAvailable *bool           `json:"update_available"`
	UpdateCheckedAt *time.Time      `json:"update_checked_at"`
}

func (m marker) String() string {
	switch {
	case m.UpdateAvailable == nil:
		return "unknown"
	case *m.UpdateAvailable:
		return "newer"
	}
	return "current"
}

// marker reads the egg and checks that the list shows the same marker.
func (e *env) marker(id string) marker {
	e.t.Helper()
	res := e.do(http.MethodGet, "/api/application/eggs/"+id, nil)
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"update_checked_at":`) {
		e.t.Fatalf("get egg: %d %s", res.Status, res.Body)
	}
	var m marker
	res.JSON(e.t, &m)
	var list struct {
		Data []struct {
			ID              string `json:"id"`
			UpdateAvailable *bool  `json:"update_available"`
		} `json:"data"`
	}
	e.do(http.MethodGet, "/api/application/eggs?limit=100", nil).JSON(e.t, &list)
	for _, l := range list.Data {
		if l.ID == id {
			if in := (marker{UpdateAvailable: l.UpdateAvailable}); in.String() != m.String() {
				e.t.Errorf("the list shows %s, the egg %s", in, m)
			}
			return m
		}
	}
	e.t.Fatalf("egg %s is not in the list", id)
	return m
}

// check runs the daily job once.
func (e *env) check() {
	e.t.Helper()
	w := &eggsjobs.CheckUpdatesWorker{Service: e.p.App.Eggs}
	if err := w.Work(context.Background(), &river.Job[eggsjobs.CheckUpdatesArgs]{}); err != nil {
		e.t.Fatalf("update check: %v", err)
	}
}

// later moves the clock until every checked egg is due again.
func (e *env) later() {
	e.p.Clock.Advance(eggs.UpdateCheckAfter)
	e.admin = e.p.Login(e.root)
}

// AC-01: the job marks an egg whose source serves another definition than the
// one it was imported from, and changes nothing else. What an admin edited and
// a source that is only exported again are no newer version, and a source that
// fails keeps the last result.
// Task: TASK-0570 AC-01
func TestEggUpdateCheck(t *testing.T) {
	e := newEnv(t)
	newer, exported, edited, failing := e.imported("newer"), e.imported("exported"), e.imported("edited"), e.imported("failing")
	plain := e.p.CreateEgg(e.root, named("plain")).ID
	all := []string{newer, exported, edited, failing, plain}
	want := func(step string, states ...string) {
		t.Helper()
		for i, id := range all {
			if got := e.marker(id).String(); got != states[i] {
				t.Errorf("%s: egg %d is %s, want %s", step, i, got, states[i])
			}
		}
	}
	want("before the first check", "unknown", "unknown", "unknown", "unknown", "unknown")
	e.check()
	want("first check", "current", "current", "current", "current", "unknown")
	if m := e.marker(newer); m.UpdateCheckedAt == nil || !m.UpdateCheckedAt.Equal(e.p.Clock.Now()) {
		t.Errorf("checked at %v, want %v", m.UpdateCheckedAt, e.p.Clock.Now())
	}
	if m := e.marker(plain); m.UpdateCheckedAt != nil {
		t.Errorf("an egg without a source URL was checked at %v", m.UpdateCheckedAt)
	}

	mine := named("edited")
	mine.Description = "changed by hand"
	if res := e.do(http.MethodPut, "/api/application/eggs/"+edited, map[string]any{"expected_version": 1, "definition": eggBody(mine)}); res.Status != http.StatusOK {
		t.Fatalf("edit: %d %s", res.Status, res.Body)
	}
	next := named("newer")
	next.Description = "version 2"
	e.put("newer", 2, next)
	e.put("exported", 2, named("exported"))
	e.put("failing", 2, next)
	before := e.marker(newer)
	last := activitytest.LastID(t, e.p.Pool)
	e.check()
	if n := e.fetches("newer"); n != 1 {
		t.Errorf("%d fetches within a day, want 1", n)
	}
	want("not due", "current", "current", "current", "current", "unknown")
	e.later()
	e.check()
	want("sources changed", "newer", "current", "current", "newer", "unknown")
	if after := e.marker(newer); after.Version != before.Version || string(after.Definition) != string(before.Definition) {
		t.Error("the check changed the egg")
	}
	if now := activitytest.LastID(t, e.p.Pool); now != last+1 { // the login of later()
		for _, name := range []genactivity.Name{genactivity.AdminEggUpdate, genactivity.AdminEggRefresh, genactivity.AdminEggImport} {
			activitytest.AssertNotRecorded(t, e.p.Pool, name, activitytest.After(last))
		}
	}

	// No result, whatever the reason: the marker stays, the time moves, and
	// the job neither fails nor repeats the fetch before the next day.
	for name, file := range map[string]string{"not found": "", "no egg": "<html>", "too large": strings.Repeat(" ", eggs.MaxFetchBytes+1),
		"no valid definition": `{"format":"halvo.egg-export/v1","exported_at":null,"uuid":null,"update_url":null,"icon":null,"definition":{}}`} {
		e.putRaw("failing", file)
		e.putRaw("exported", file)
		e.later()
		n := e.fetches("failing")
		e.check()
		e.check()
		want(name, "newer", "current", "current", "newer", "unknown")
		if m := e.marker(failing); !m.UpdateCheckedAt.Equal(e.p.Clock.Now()) || e.fetches("failing") != n+1 {
			t.Errorf("%s: checked at %v with %d fetches, want %v with 1", name, m.UpdateCheckedAt, e.fetches("failing")-n, e.p.Clock.Now())
		}
	}

	// An import replaces the source, so its marker starts again.
	p := e.previewOf(e.do(http.MethodPost, "/api/application/eggs/"+newer+"/refresh", nil))
	kept := next.Clone()
	kept.Description = "merged by hand"
	if res := e.confirm(p.ID, map[string]any{"expected_version": 1, "definition": eggBody(kept)}); res.Status != http.StatusOK {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	if m := e.marker(newer); m.String() != "unknown" || m.UpdateCheckedAt != nil {
		t.Errorf("after an import: %s, checked at %v", m, m.UpdateCheckedAt)
	}
	e.check()
	if m := e.marker(newer); m.String() != "current" {
		t.Errorf("an egg confirmed with edits is %s, want current", m)
	}
}

func described(name, description string) format.Definition {
	d := named(name)
	d.Description = description
	return d
}

// AC-01: an egg that an admin edited, after or during the import, is newer
// when its source gives another definition than at the import, not when the
// source is only exported again. The first check after an edit by hand that
// may be the newer version decides again.
// Task: TASK-0570 AC-01
func TestEggUpdateCheckEdited(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	want := func(step, id, state string) {
		t.Helper()
		if got := e.marker(id).String(); got != state {
			t.Errorf("%s: %s, want %s", step, got, state)
		}
	}
	daily := func() {
		t.Helper()
		e.later()
		e.check()
	}
	baseline := func(id, sql string) {
		t.Helper()
		if _, err := e.p.Pool.Exec(ctx, "UPDATE eggs.eggs SET source_definition_sha256 = "+sql+" WHERE id = $1", id); err != nil {
			t.Fatal(err)
		}
	}

	after := e.imported("after")
	e.edit(after, 1, described("after", "by hand"))
	e.put("during", 1, named("during"))
	p := e.previewOf(e.importContent(e.files["during"]))
	var r record
	e.confirm(p.ID, map[string]any{"definition": eggBody(described("during", "by hand"))}).JSON(t, &r)
	during := r.ID
	edited := map[string]string{"after": after, "during": during}
	for name := range edited {
		e.put(name, 2, named(name))
	}
	e.check()
	for name, id := range edited {
		want("exported again before the first check, edited "+name, id, "current")
		e.put(name, 3, described(name, "version 2"))
	}
	daily()
	for name, id := range edited {
		want("a new version, edited "+name, id, "newer")
	}

	// The new version by hand ends the marker at once, another edit only
	// until the next run.
	e.edit(after, 2, described("after", "version 2"))
	want("after an edit", after, "unknown")
	e.edit(during, 1, described("during", "version 2, by hand"))
	e.check()
	want("the new version by hand", after, "current")
	want("another edit", during, "newer")
	e.edit(after, 3, described("after", "mine again"))
	want("an edit of a current egg", after, "current")
	e.put("after", 4, described("after", "version 2"))
	daily()
	want("exported again after the new version by hand", after, "current")

	// An egg from before the migration has no hash. As long as it equals its
	// source, or the file is the imported one, the check stores it.
	for _, c := range []struct {
		name  string
		edit  bool
		day   int
		first string
	}{{"equal", false, 2, "current"}, {"samefile", true, 1, "current"}, {"unknown", true, 2, "newer"}} {
		id := e.imported(c.name)
		baseline(id, "NULL")
		if c.edit {
			e.edit(id, 1, described(c.name, "by hand"))
		}
		e.put(c.name, c.day, named(c.name))
		e.check()
		want(c.name+" without a hash", id, c.first)
		if c.first == "newer" {
			continue
		}
		if !c.edit {
			e.edit(id, 1, described(c.name, "by hand"))
		}
		e.put(c.name, 5, named(c.name))
		daily()
		want(c.name+", exported again", id, "current")
		e.put(c.name, 6, described(c.name, "version 2"))
		daily()
		want(c.name+", a new version", id, "newer")
	}

	// A later panel version whose canonical form differs finds a hash that is
	// not its own. That alone makes no egg newer, and the check renews it.
	for _, edited := range []bool{false, true} {
		name := fmt.Sprintf("canonical-%v", edited)
		id := e.imported(name)
		day := 2
		if edited {
			e.edit(id, 1, described(name, "by hand"))
			day = 1
		}
		e.put(name, day, named(name))
		baseline(id, "repeat('0', 64)")
		e.check()
		want("another canonical form, "+name, id, "current")
		if !edited {
			e.edit(id, 1, described(name, "by hand"))
		}
		e.put(name, 3, named(name))
		daily()
		want("the renewed hash, "+name, id, "current")
	}
}

type panicking struct {
	eggs.Fetcher
	path string
}

func (f panicking) Do(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.Path, f.path) {
		panic("broken")
	}
	return nil, errors.New("not reached")
}

// AC-01: an egg whose check panics or that cannot be read counts as checked,
// so a full batch of them does not keep the others from their turn. An egg
// checked in the future, by a clock that was corrected, is due.
// Task: TASK-0570 AC-01
func TestEggUpdateCheckStuck(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const n = eggs.UpdateCheckBatch
	var stuck []string
	for i := range n {
		stuck = append(stuck, e.imported(fmt.Sprintf("stuck%d", i)))
	}
	if _, err := e.p.Pool.Exec(ctx, `UPDATE eggs.eggs SET definition = '{"unknown":1}' WHERE id = ANY ($1)`, stuck[:n/2]); err != nil {
		t.Fatal(err)
	}
	s := e.service(eggs.Deps{Fetcher: panicking{path: "/files/stuck"}})
	last := e.imported("last")
	checked := func() (count int) {
		t.Helper()
		if err := e.p.Pool.QueryRow(ctx, "SELECT count(*) FROM eggs.eggs WHERE update_checked_at = $1", e.p.Clock.Now()).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if err := s.CheckUpdates(ctx); err == nil || strings.Count(err.Error(), "eggs: update check of") != n {
		t.Errorf("the run reports %v, want %d eggs", err, n)
	}
	if got := checked(); got != n {
		t.Fatalf("%d eggs checked, want %d", got, n)
	}
	e.check()
	if m := e.fetches("last"); m != 1 || checked() != n+1 {
		t.Errorf("the egg behind them was fetched %d times, %d eggs checked", m, checked())
	}
	for ahead, want := range map[time.Duration]int{0: 0, time.Hour: 1} {
		if _, err := e.p.Pool.Exec(ctx, "UPDATE eggs.eggs SET update_checked_at = $2 WHERE id = $1", last, e.p.Clock.Now().Add(ahead)); err != nil {
			t.Fatal(err)
		}
		before := e.fetches("last")
		e.check()
		if got := e.fetches("last") - before; got != want {
			t.Errorf("checked %v ahead: %d fetches, want %d", ahead, got, want)
		}
	}
}

// AC-01: a check whose egg changes meanwhile stores nothing, and one that the
// panel's shutdown ends is not a failure of the source.
// Task: TASK-0570 AC-01
func TestEggUpdateCheckInterrupted(t *testing.T) {
	e := newEnv(t)
	id := e.imported("a")
	e.mu.Lock()
	e.onFile = func(*http.Request, string) {
		if _, err := e.p.Pool.Exec(context.Background(), "UPDATE eggs.eggs SET version = version + 1 WHERE id = $1", id); err != nil {
			t.Error(err)
		}
	}
	e.mu.Unlock()
	e.check()
	if m := e.marker(id); m.UpdateCheckedAt != nil || m.String() != "unknown" {
		t.Errorf("a changed egg got the marker %s, checked at %v", m, m.UpdateCheckedAt)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.mu.Lock()
	e.onFile = func(r *http.Request, _ string) {
		cancel()
		<-r.Context().Done()
	}
	e.mu.Unlock()
	if err := e.p.App.Eggs.CheckUpdates(ctx); err == nil {
		t.Error("a check without a context reports success")
	}
	if m := e.marker(id); m.UpdateCheckedAt != nil {
		t.Errorf("the shutdown counts as a check at %v", m.UpdateCheckedAt)
	}
}

// AC-01: a run takes a few eggs, the longest unchecked first, so the checks
// spread over the day; every egg is due again within 24 h.
// Task: TASK-0570 AC-01
func TestEggUpdateCheckSpread(t *testing.T) {
	e := newEnv(t)
	const n = eggs.UpdateCheckBatch + 2
	ids := make([]string, n)
	for i := range ids {
		ids[i] = e.imported(fmt.Sprintf("egg%d", i))
	}
	checked := func() (out int) {
		for i := range ids {
			out += e.fetches(fmt.Sprintf("egg%d", i))
		}
		return out
	}
	for run, want := range []int{eggs.UpdateCheckBatch, n, n} {
		e.check()
		if got := checked(); got != want {
			t.Fatalf("after run %d: %d eggs checked, want %d", run+1, got, want)
		}
		e.p.Clock.Advance(time.Minute)
	}
	// The first batch is due again before the second.
	e.p.Clock.Advance(eggs.UpdateCheckAfter - 3*time.Minute)
	e.check()
	if got := checked(); got != n+eggs.UpdateCheckBatch {
		t.Errorf("a day later: %d checks, want %d", got, n+eggs.UpdateCheckBatch)
	}
	if eggs.UpdateCheckAfter+eggs.UpdateCheckInterval > 24*time.Hour {
		t.Error("an egg is checked less than once a day")
	}
	workers := river.NewWorkers()
	eggsjobs.Register(workers, e.p.App.Eggs)
	if err := river.AddWorkerSafely(workers, &eggsjobs.CheckUpdatesWorker{}); err == nil {
		t.Error("the update check has no worker")
	}
	if len(eggsjobs.Periodic()) != 2 {
		t.Error("the update check is not scheduled")
	}
	if to := (&eggsjobs.CheckUpdatesWorker{}).Timeout(nil); to <= eggs.UpdateCheckBatch*eggs.FetchTimeout || to >= eggs.UpdateCheckInterval {
		t.Errorf("a run may take %v", to)
	}
}

type bulkItem struct {
	EggID     string  `json:"egg_id"`
	Outcome   string  `json:"outcome"`
	Version   *int64  `json:"version"`
	ErrorCode *string `json:"error_code"`
}

func (i bulkItem) String() string {
	out := i.Outcome
	if i.ErrorCode != nil {
		out += " " + *i.ErrorCode
	}
	if i.Version != nil {
		out += fmt.Sprintf(" v%d", *i.Version)
	}
	return out
}

func (e *env) bulk(ids ...string) []bulkItem {
	e.t.Helper()
	res := e.do(http.MethodPost, "/api/application/egg-updates", map[string]any{"egg_ids": ids})
	var out struct {
		Results []bulkItem `json:"results"`
	}
	res.JSON(e.t, &out)
	if res.Status != http.StatusOK || len(out.Results) != len(ids) {
		e.t.Fatalf("bulk update: %d %s", res.Status, res.Body)
	}
	for i, id := range ids {
		if got := out.Results[i].EggID; got != id {
			e.t.Fatalf("result %d is of %s, want %s", i, got, id)
		}
	}
	return out.Results
}

// AC-02: one request, one result and one transaction per egg. An egg that
// cannot be updated keeps its definition and does not stop the others.
// Task: TASK-0570 AC-02
func TestEggBulkUpdate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := e.p.EnrollNode("bulk")
	d.MustHello(t)
	names := []string{"broken", "good", "same", "writable", "shell", "invalid", "strict", "missing", "noegg", "racing", "last"}
	id := map[string]string{}
	for _, n := range names {
		id[n] = e.imported(n)
	}
	id["plain"] = e.p.CreateEgg(e.root, named("plain")).ID
	id["unknown"] = "egg_01m834d12we2e8b2v8d8353hcz"
	good, strict := e.server(d.NodeID, id["good"], "a"), e.server(d.NodeID, id["strict"], "a")
	generation := func(server string) (g int64) {
		t.Helper()
		if err := e.p.Pool.QueryRow(ctx, "SELECT generation FROM servers.servers WHERE id = $1", server).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	goodBefore, strictBefore := generation(good), generation(strict)
	next := func(name string, change func(d *format.Definition)) {
		d := named(name)
		d.Description = "version 2"
		if change != nil {
			change(&d)
		}
		e.put(name, 2, d)
	}
	for _, n := range []string{"broken", "good", "racing", "last"} {
		next(n, nil)
	}
	e.put("same", 2, named("same"))
	writable := format.RootfsWritable
	next("writable", func(d *format.Definition) { d.Install.Rootfs = &writable })
	shell := format.StartupModeShell
	next("shell", func(d *format.Definition) {
		d.StartupMode = &shell
		d.Startup = []format.StartupCommand{{Label: "Default", Argv: []string{"./start.sh && exec ./server"}}}
		if errs := format.Validate(*d); len(errs) > 0 {
			t.Fatalf("the shell egg is invalid: %v", errs)
		}
	})
	next("invalid", func(d *format.Definition) { d.Images = nil })
	next("strict", func(d *format.Definition) { d.Variables[0].Rules.Patterns = []string{"^Halvo"} })
	e.putRaw("missing", "")
	e.putRaw("noegg", "<html>")
	e.mu.Lock()
	e.onFile = func(_ *http.Request, name string) {
		if name == "racing" {
			if _, err := e.p.Pool.Exec(ctx, "UPDATE eggs.eggs SET version = 7 WHERE id = $1", id["racing"]); err != nil {
				t.Error(err)
			}
		}
	}
	e.mu.Unlock()
	// The first egg's transaction fails after all of its changes.
	e.p.App.Eggs.SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
		var broken bool
		if err := tx.QueryRow(ctx, "SELECT version = 2 FROM eggs.eggs WHERE id = $1", id["broken"]).Scan(&broken); err != nil {
			return err
		}
		if broken {
			return errors.New("broken")
		}
		return nil
	})
	order := []string{"broken", "good", "same", "writable", "shell", "invalid", "strict", "missing", "noegg", "racing", "plain", "unknown", "last"}
	request := make([]string, len(order))
	for i, n := range order {
		request[i] = id[n]
	}
	got := e.bulk(request...)
	e.p.App.Eggs.SetBeforeCommit(nil)
	for i, want := range []string{
		"failed server_busy v1", "updated v2", "unchanged v1", "needs_review v1", "needs_review v1", "needs_review v1", "failed egg_update_incompatible v1",
		"failed egg_fetch_failed v1", "failed egg_source_invalid v1", "failed conflict v7", "failed validation_failed v1", "failed not_found", "updated v2",
	} {
		if got[i].String() != want {
			t.Errorf("%s: %s, want %s", order[i], got[i], want)
		}
	}
	// Every outcome sets the marker; "unknown" is an egg without a result.
	for n, want := range map[string]string{"broken": "newer", "good": "current", "same": "current", "writable": "newer", "shell": "newer", "strict": "newer",
		"invalid": "newer", "missing": "unknown", "noegg": "unknown", "racing": "unknown", "plain": "unknown", "last": "current"} {
		m := e.marker(id[n])
		if m.String() != want || (m.UpdateCheckedAt == nil) != (n == "racing" || n == "plain") {
			t.Errorf("%s: marker %s checked at %v, want %s", n, m, m.UpdateCheckedAt, want)
		}
		if updated := strings.Contains(string(m.Definition), "version 2"); updated != (n == "good" || n == "last") {
			t.Errorf("%s: updated is %v", n, updated)
		}
		count := 0
		if n == "good" || n == "last" {
			count = 1
		}
		if c := activitytest.Count(t, e.p.Pool, genactivity.AdminEggUpdate, activitytest.HasSubject("egg", id[n])); c != count {
			t.Errorf("%s: %d admin:egg.update events, want %d", n, c, count)
		}
	}
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggUpdate, activitytest.HasSubject("egg", id["good"]),
		activitytest.Actor(genactivity.UserActor, e.root.ID), activitytest.Props(map[string]any{"changed": []string{"definition", "source"}}))
	if g := generation(good); g != goodBefore+1 {
		t.Errorf("generation of the updated server: %d, want %d", g, goodBefore+1)
	}
	if g := generation(strict); g != strictBefore {
		t.Errorf("generation of the server that refused the update: %d, want %d", g, strictBefore)
	}
	// The source is the new one: a second run finds nothing to do.
	if again := e.bulk(id["good"]); again[0].String() != "unchanged v2" {
		t.Errorf("second update: %s", again[0])
	}
}

// AC-02: a bulk update saves what a refresh and its confirmation save.
// Task: TASK-0570 AC-02
func TestEggBulkUpdateEqualsRefresh(t *testing.T) {
	e := newEnv(t)
	stored := func(id string) string {
		t.Helper()
		var s string
		if err := e.p.Pool.QueryRow(context.Background(), `SELECT (to_jsonb(e) - 'id' - 'update_checked_at' - 'update_available')::text || (SELECT string_agg(env_name, ',' ORDER BY env_name)
			FROM eggs.egg_variables v WHERE v.egg_id = e.id) FROM eggs.eggs e WHERE id = $1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	next := named("one")
	next.Variables = append(next.Variables[:1], format.Variable{EnvName: "ADDED", Name: "Added", Default: "x", UserAccess: "read",
		Rules: format.Rules{Type: "string", Patterns: []string{}, Values: []string{}}})
	id := e.imported("one")
	e.put("one", 2, next)
	if got := e.bulk(id); got[0].String() != "updated v2" {
		t.Fatalf("bulk: %s", got[0])
	}
	bulk := stored(id)
	if res := e.do(http.MethodDelete, "/api/application/eggs/"+id, nil); res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d", res.Status)
	}
	id = e.imported("one")
	e.put("one", 2, next)
	p := e.previewOf(e.do(http.MethodPost, "/api/application/eggs/"+id+"/refresh", nil))
	if res := e.confirm(p.ID, map[string]any{"expected_version": 1}); res.Status != http.StatusOK {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	if refresh := stored(id); refresh != bulk {
		t.Errorf("bulk update stored\n%s\na refresh\n%s", bulk, refresh)
	}
}

// AC-02: the request takes 1 to 50 unique egg IDs from an admin with
// admin.eggs.manage, and a user can update 300 eggs a minute.
// Task: TASK-0570 AC-02
func TestEggBulkUpdateRequest(t *testing.T) {
	e := newEnv(t)
	id := e.imported("a")
	many := make([]string, eggs.MaxBulkUpdates+1)
	for i := range many {
		many[i] = ids.New(ids.Egg)
	}
	for name, body := range map[string]map[string]any{
		"missing": {}, "null": {"egg_ids": nil}, "empty": {"egg_ids": []string{}}, "too many": {"egg_ids": many}, "duplicate": {"egg_ids": []string{id, id}},
		"no ID": {"egg_ids": []string{"x"}}, "a number": {"egg_ids": []any{1}}, "extra member": {"egg_ids": []string{id}, "x": 1},
	} {
		if res := e.do(http.MethodPost, "/api/application/egg-updates", body); res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	reader := e.delegate("reader", "admin.eggs.read")
	if res := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-updates", Cookie: reader, Body: map[string]any{"egg_ids": []string{id}}}); res.Status != http.StatusForbidden {
		t.Errorf("without admin.eggs.manage: %d", res.Status)
	}
	if n := e.fetches("a"); n != 0 {
		t.Errorf("refused requests fetched the source %d times", n)
	}
	for range eggs.BulkUpdatesPerMinute / eggs.MaxBulkUpdates {
		e.bulk(many[:eggs.MaxBulkUpdates]...)
	}
	if res := e.do(http.MethodPost, "/api/application/egg-updates", map[string]any{"egg_ids": []string{id}}); res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" {
		t.Errorf("egg 301 of a minute: %d %s", res.Status, res.Body)
	}
	if n := e.fetches("a"); n != 0 {
		t.Errorf("the refused egg was fetched %d times", n)
	}
	// The limit is one of each user (S-09).
	other := e.delegate("manager", "admin.eggs.read", "admin.eggs.manage")
	if res := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-updates", Cookie: other, Body: map[string]any{"egg_ids": []string{id}}}); res.Status != http.StatusOK {
		t.Errorf("another user in the same minute: %d %s", res.Status, res.Body)
	}
}

// fetcher answers the requests of an eggs service in this process.
type fetcher func(r *http.Request) (*http.Response, error)

func (f fetcher) Do(r *http.Request) (*http.Response, error) { return f(r) }

// local serves e.files like the fake web, but without a network. A source whose
// name starts with "slow" never answers.
func (e *env) local(r *http.Request) (*http.Response, error) {
	name := strings.TrimPrefix(r.URL.Path, "/files/")
	if strings.HasPrefix(name, "slow") {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(e.files[name]))}, nil
}

// AC-02: a bulk update has its result before the request ends: it fetches the
// sources side by side, those that do not answer leave time for the others,
// and an egg that waits for a locked server ends as server_busy.
//
// The deadlines run in a synctest bubble with the times of the panel. Its clock
// stands still while a goroutine waits for the database, and moves only when
// all of them wait for a deadline. So a busy computer cannot use up the time of
// an egg (TASK-0736).
// Task: TASK-0570 AC-02, TASK-0736 AC-01
func TestEggBulkUpdateDeadline(t *testing.T) {
	if eggs.FetchTimeout+2*time.Second >= eggs.BulkTimeout || eggs.BulkTimeout+2*time.Second >= httpserver.DefaultDeadline {
		t.Fatal("a bulk update can outlive its request")
	}
	e := newEnv(t)
	ctx := context.Background()
	update := func(s *eggs.Service, ids ...string) string {
		t.Helper()
		res, err := s.UpdateFromSources(ctx, paneltest.Subject(e.root), ids)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range res {
			i := bulkItem{Outcome: string(r.Outcome), Version: r.Version, ErrorCode: (*string)(r.ErrorCode)}
			out = append(out, i.String())
		}
		return strings.Join(out, ",")
	}
	changed := func(names ...string) (ids []string) {
		e.p.Clock.Advance(time.Minute) // the limit of imports
		for _, n := range names {
			ids = append(ids, e.imported(n))
			d := named(n)
			d.Description = "version 2"
			e.put(n, 2, d)
		}
		return ids
	}
	list := func(parts ...string) string { return strings.Join(parts, ",") }
	times := func(n int, s string) string { return strings.TrimSuffix(strings.Repeat(s+",", n), ",") }
	// inBubble updates ids and also returns how long that took on the clock of
	// the bubble. beforeCommit gets the egg of the transaction.
	inBubble := func(beforeCommit func(ctx context.Context, tx pgx.Tx, egg string) error, ids ...string) (got string, took time.Duration) {
		t.Helper()
		synctest.Test(t, func(t *testing.T) {
			s := e.service(eggs.Deps{Pool: paneltest.PoolFor(t, e.p.DBURL), Fetcher: fetcher(e.local)})
			s.SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
				var egg string
				if err := tx.QueryRow(ctx, "SELECT id FROM eggs.eggs WHERE xmin = pg_current_xact_id()::xid").Scan(&egg); err != nil {
					return err
				}
				return beforeCommit(ctx, tx, egg)
			})
			start := time.Now()
			got = update(s, ids...)
			took = time.Since(start)
		})
		return got, took
	}
	commit := func(context.Context, pgx.Tx, string) error { return nil }
	wait := func(ctx context.Context, _ pgx.Tx, _ string) error {
		<-ctx.Done()
		return ctx.Err()
	}

	// Each of three sources answers only while the other two are asked.
	var together sync.WaitGroup
	together.Add(3)
	e.mu.Lock()
	e.onFile = func(r *http.Request, _ string) {
		together.Done()
		all := make(chan struct{})
		go func() { together.Wait(); close(all) }()
		select {
		case <-all:
		case <-r.Context().Done():
		}
	}
	e.mu.Unlock()
	if got := update(e.service(eggs.Deps{}), changed("side1", "side2", "side3")...); got != times(3, "updated v2") {
		t.Errorf("side by side: %q", got)
	}

	// Twenty sources that never answer, and one behind them: if each of them
	// had the whole time of a fetch, it would have no turn before the end.
	var names []string
	for i := range 20 {
		names = append(names, fmt.Sprintf("slow%d", i))
	}
	got, took := inBubble(commit, changed(append(names, "behind")...)...)
	if want := list(times(20, "failed egg_fetch_failed v1"), "updated v2"); got != want || took > eggs.FetchTimeout {
		t.Errorf("behind slow sources: %q after %v", got, took)
	}

	// A locked server of the only egg. This wait is one of the database, so it
	// takes real time; the server stays locked, so more time changes nothing.
	d := e.p.EnrollNode("busy")
	d.MustHello(t)
	locked := changed("locked")[0]
	server := e.server(d.NodeID, locked, "a")
	tx, err := e.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT 1 FROM servers.servers WHERE id = $1 FOR UPDATE", server); err != nil {
		t.Fatal(err)
	}
	if got := update(e.service(eggs.Deps{Fetcher: fetcher(e.local), BulkTimeout: 4 * time.Second}), locked); got != "failed server_busy v1" {
		t.Errorf("a locked server: %q", got)
	}

	// Six eggs that wait do not use up the time of the last one, and get what it
	// leaves: its transaction ends their wait.
	many := changed("busy1", "busy2", "busy3", "busy4", "busy5", "busy6", "last")
	free := false
	got, took = inBubble(func(ctx context.Context, tx pgx.Tx, egg string) error {
		free = free || egg == many[6]
		if !free {
			return wait(ctx, tx, egg)
		}
		return nil
	}, many...)
	if got != times(7, "updated v2") || took >= eggs.BulkTimeout {
		t.Errorf("six eggs that wait: %q after %v", got, took)
	}

	// Eggs that all wait for ever have their results at the end of the time.
	got, took = inBubble(wait, changed("never1", "never2", "never3")...)
	if got != times(3, "failed server_busy v1") || took != eggs.BulkTimeout {
		t.Errorf("eggs that wait for ever: %q after %v", got, took)
	}

	// The time runs out while the commit is on its way: it counts if it did.
	for committed, want := range map[bool]string{true: "updated v2", false: "failed server_busy v1"} {
		got, _ := inBubble(func(ctx context.Context, tx pgx.Tx, egg string) error {
			if committed {
				if err := tx.Commit(ctx); err != nil {
					return err
				}
			}
			return wait(ctx, tx, egg)
		}, changed(fmt.Sprintf("commit-%v", committed))...)
		if got != want {
			t.Errorf("time ran out, committed %v: %s, want %s", committed, got, want)
		}
	}
}
