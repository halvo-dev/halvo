package eggs_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// childSource is the export of an egg that takes its config files from another
// egg, and with own false its stop, started detection and installer too.
func childSource(name, description string, own bool) string {
	parts := `"copy_script_from":7,"config":{"files":"{}","startup":"{}","logs":"{}","stop":""},"scripts":{"installation":{"script":null,"container":"alpine:3.4","entrypoint":"ash"}}`
	if own {
		parts = `"config":{"files":"{}","startup":"{\"done\":\"Ready\"}","logs":"{}","stop":"end"},"scripts":{"installation":{"script":"echo own","container":"ghcr.io/pterodactyl/installers:alpine","entrypoint":"ash"}}`
	}
	return `{"meta":{"version":"PTDL_v2","update_url":"https://example.com/files/` + name + `"},"name":"` + name + `","author":"a@example.test","description":"` + description + `","config_from":7,` + parts + `,
	"docker_images":{"Java 21":"ghcr.io/pterodactyl/yolks:java_21"},"startup":"java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}",
	"variables":[{"name":"Jar","env_variable":"SERVER_JARFILE","default_value":"server.jar","user_viewable":true,"user_editable":true,"rules":"required|string"}]}`
}

// saved confirms a preview and returns the egg.
func (e *env) saved(res paneltest.Response, body map[string]any) record {
	e.t.Helper()
	p := e.previewOf(res)
	if p.ErrorCount != 0 {
		e.t.Fatalf("preview: %s", res.Body)
	}
	if res = e.confirm(p.ID, body); res.Status != http.StatusCreated && res.Status != http.StatusOK {
		e.t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	var r record
	res.JSON(e.t, &r)
	return r
}

// child imports the source name with its parent.
func (e *env) child(name, parent string, own bool) string {
	e.t.Helper()
	e.putRaw(name, childSource(name, "one", own))
	return e.saved(e.fromURL(name, parent), nil).ID
}

func (e *env) fromURL(name string, parent any) paneltest.Response {
	e.t.Helper()
	return e.do(http.MethodPost, "/api/application/egg-imports",
		map[string]any{"source_kind": "url", "content": nil, "url": "https://example.com/files/" + name, "parent_egg_id": parent})
}

// The daily check marks an egg with a parent like any other. Neither it nor a
// bulk update knows the parent: the bulk update asks for a review, and the
// source imported with a parent then updates the same egg.
//
// Task: TASK-0673 AC-02
func TestUpdateOfEggWithParent(t *testing.T) {
	e := newEnv(t)
	parent := e.saved(e.importContent(sourceEgg("Parent", "P")), nil)
	id := e.child("child", parent.ID, false)
	want := func(step, state string) {
		t.Helper()
		if got := e.marker(id).String(); got != state {
			t.Errorf("%s: %s, want %s", step, got, state)
		}
	}
	e.check()
	want("same source", "current")
	e.putRaw("child", childSource("child", "one", false)+"\n")
	e.later()
	e.check()
	want("only another file", "current")

	e.putRaw("child", childSource("child", "two", false))
	e.later()
	var logged bytes.Buffer
	if err := e.service(eggs.Deps{Logger: slog.New(slog.NewTextHandler(&logged, nil))}).CheckUpdates(t.Context()); err != nil {
		t.Fatal(err)
	}
	want("newer source", "newer")
	if out := logged.String(); strings.Count(out, "needs its parent egg") != 1 || !strings.Contains(out, "egg_id="+id) {
		t.Errorf("the log does not say why the egg is not updated: %q", out)
	}
	before := e.marker(id)
	if got := e.bulk(id)[0].String(); got != "needs_review v1" {
		t.Errorf("bulk update: %s", got)
	}

	p := e.previewOf(e.do(http.MethodPost, "/api/application/eggs/"+id+"/refresh", nil))
	unresolved := 0
	for _, i := range p.Issues {
		if i.Severity == "error" && i.Code == "inheritance_unresolved" {
			unresolved++
		}
	}
	if unresolved == 0 || p.Match == nil || p.Match.EggID != id {
		t.Errorf("refresh without the parent: %+v", p)
	}
	if after := e.marker(id); after.Version != 1 || !bytes.Equal(after.Definition, before.Definition) {
		t.Error("the egg changed without a review")
	}

	r := e.saved(e.fromURL("child", parent.ID), map[string]any{"target_egg_id": id, "expected_version": 1})
	got, from := e.definition(r.Definition), e.definition(parent.Definition)
	if r.ID != id || r.Version != 2 || got.Description != "two" || len(got.ConfigFiles) != 1 ||
		got.ConfigFiles[0].Path != from.ConfigFiles[0].Path || got.Install.Script != from.Install.Script {
		t.Errorf("update with the parent: %s v%d %s", r.ID, r.Version, r.Definition)
	}
	e.check()
	want("after the update", "current")
}

// A source with values of its own only gets a warning that its config files are
// those of the parent. A bulk update must not drop the copied files unseen; an
// egg that was imported without the parent has none to lose.
//
// Task: TASK-0673 AC-02
func TestBulkUpdateKeepsFilesOfParent(t *testing.T) {
	e := newEnv(t)
	parent := e.saved(e.importContent(sourceEgg("Parent", "P")), nil)
	e.putRaw("without", childSource("without", "one", true))
	with, without := e.child("with", parent.ID, true), e.saved(e.fromURL("without", nil), nil).ID
	files := func(id string) int { return len(e.definition(e.marker(id).Definition).ConfigFiles) }
	if files(with) != 1 || files(without) != 0 {
		t.Fatalf("%d and %d config files, want 1 and 0", files(with), files(without))
	}
	e.putRaw("with", childSource("with", "two", true))
	e.putRaw("without", childSource("without", "two", true))
	got := e.bulk(with, without)
	if got[0].String() != "needs_review v1" || got[1].String() != "updated v2" {
		t.Errorf("bulk update: %v", got)
	}
	if files(with) != 1 {
		t.Error("the bulk update dropped the config files of the parent")
	}
}

// The files that the parent denies are only in the egg because it was imported
// with the parent. A bulk update must not allow them again unseen, also when the
// egg has config files of its own.
//
// Task: TASK-0673 AC-02
func TestBulkUpdateKeepsDeniedFilesOfParent(t *testing.T) {
	e := newEnv(t)
	denies := func(source, list string) string {
		return strings.Replace(source, `"meta":`, `"file_denylist":[`+list+`],"meta":`, 1)
	}
	child := func(name, description, list string) string {
		return denies(strings.Replace(childSource(name, description, true), `"files":"{}"`,
			`"files":"{\"own.properties\":{\"parser\":\"properties\",\"find\":{\"a\":\"b\"}}}"`, 1), list)
	}
	parent := e.saved(e.importContent(denies(sourceEgg("Parent", "P"), `"secret.txt"`)), nil)
	for _, name := range []string{"with", "without"} {
		e.putRaw(name, child(name, "one", `"own.txt"`))
	}
	with, without := e.saved(e.fromURL("with", parent.ID), nil).ID, e.saved(e.fromURL("without", nil), nil).ID
	denied := func(id string) string { return strings.Join(e.definition(e.marker(id).Definition).FileDenylist, " ") }
	if denied(with) != "secret.txt own.txt" || denied(without) != "own.txt" {
		t.Fatalf("denied files %q and %q", denied(with), denied(without))
	}
	for _, name := range []string{"with", "without"} {
		e.putRaw(name, child(name, "two", `"own.txt"`))
	}
	got := e.bulk(with, without)
	if got[0].String() != "needs_review v1" || got[1].String() != "updated v2" {
		t.Errorf("bulk update: %v", got)
	}
	if denied(with) != "secret.txt own.txt" {
		t.Errorf("the bulk update left %q", denied(with))
	}

	// An exception is no lost entry, but it can allow a denied file as well.
	e.putRaw("without", child("without", "three", `"own.txt","!own.txt"`))
	if got := e.bulk(without)[0].String(); got != "needs_review v2" {
		t.Errorf("bulk update with an exception: %s", got)
	}
}

// S-01: the server decides who may name an egg as a parent, also when the
// import is meant to update an egg. The refusal stores no preview and names
// nothing of the parent.
//
// Task: TASK-0673 AC-02
func TestUpdateRefusesUnreadableParent(t *testing.T) {
	e := newEnv(t)
	parent := e.saved(e.importContent(sourceEgg("Secret parent", "P")), nil)
	id := e.child("child", parent.ID, false)
	previews := func() (n int) {
		if err := e.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM eggs.import_previews`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	open, fetched := previews(), e.fetches("child")
	svc := e.service(eggs.Deps{})
	svc.Authz = authz.New(eggGrants{permissions.AdminEggsManage})
	p, err := svc.Import(t.Context(), paneltest.Subject(e.root), eggs.ImportInput{URL: "https://example.com/files/child", ParentEggID: parent.ID})
	if problem.CodeOf(err) != "forbidden" || p.ID != "" || strings.Contains(err.Error(), "Secret parent") {
		t.Errorf("import: %+v, %v", p, err)
	}
	if previews() != open || e.fetches("child") != fetched {
		t.Error("the refused import stored a preview or fetched the source")
	}
	if m := e.marker(id); m.Version != 1 {
		t.Errorf("the egg has version %d", m.Version)
	}
}
