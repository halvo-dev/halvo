package eggs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// inheritingEgg is a PTDL_v2 egg that takes its configuration and its
// installer from another egg.
func inheritingEgg(name string) string {
	return `{"meta":{"version":"PTDL_v2","update_url":null},"name":"` + name + `","author":"a@example.test","description":"d","config_from":1,"copy_script_from":1,
	"docker_images":{"Java 21":"ghcr.io/pterodactyl/yolks:java_21"},"startup":"java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}",
	"config":{"files":"{}","startup":"{}","logs":"{}","stop":""},"scripts":{"installation":{"script":null,"container":"alpine:3.4","entrypoint":"ash"}},
	"variables":[{"name":"Jar","env_variable":"SERVER_JARFILE","default_value":"server.jar","user_viewable":true,"user_editable":true,"rules":"required|string"}]}`
}

// importChild posts an import with parent_egg_id.
func (e *env) importChild(content string, parent any) paneltest.Response {
	e.t.Helper()
	return e.do(http.MethodPost, "/api/application/egg-imports", map[string]any{"source_kind": "content", "content": content, "url": nil, "parent_egg_id": parent})
}

func (e *env) definition(raw json.RawMessage) format.Definition {
	e.t.Helper()
	d, err := format.ParseCanonical(raw)
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

// An inheriting source imports with the values of the egg that the caller
// names, also from a URL and also when that egg got them from its own parent.
// Without the parent it cannot be confirmed.
//
// Task: TASK-0566 AC-01
func TestImportWithParent(t *testing.T) {
	e := newEnv(t)
	store := func(res paneltest.Response) record {
		t.Helper()
		p := e.previewOf(res)
		if p.ErrorCount != 0 {
			t.Fatalf("preview: %s", res.Body)
		}
		res = e.confirm(p.ID, nil)
		if res.Status != http.StatusCreated {
			t.Fatalf("confirm: %d %s", res.Status, res.Body)
		}
		var r record
		res.JSON(t, &r)
		return r
	}
	parent := store(e.importContent(sourceEgg("Parent", "P")))
	want := e.definition(parent.Definition)

	for _, res := range []paneltest.Response{e.importContent(inheritingEgg("Alone")), e.importChild(inheritingEgg("Alone"), nil)} {
		if p := e.previewOf(res); p.ErrorCount == 0 {
			t.Errorf("an inheriting egg without its parent has no error: %s", res.Body)
		} else if res := e.confirm(p.ID, nil); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("confirm without the parent: %d %s", res.Status, res.Body)
		}
	}

	check := func(name string, r record) {
		t.Helper()
		got := e.definition(r.Definition)
		if got.Name != name || !reflect.DeepEqual(got.ConfigFiles, want.ConfigFiles) || !reflect.DeepEqual(got.Started, want.Started) ||
			!reflect.DeepEqual(got.Stop, want.Stop) || !reflect.DeepEqual(got.Install, want.Install) || len(got.ConfigFiles) != 1 || got.Install.Script != "echo hi" {
			t.Errorf("%s: %s", name, r.Definition)
		}
	}
	first := store(e.importChild(inheritingEgg("Child"), parent.ID))
	check("Child", first)
	check("Grandchild", store(e.importChild(inheritingEgg("Grandchild"), first.ID)))

	e.serve = inheritingEgg("From URL")
	check("From URL", store(e.do(http.MethodPost, "/api/application/egg-imports",
		map[string]any{"source_kind": "url", "content": nil, "url": "https://example.com/egg.json", "parent_egg_id": parent.ID})))
}

// A parent that does not exist, that is no egg ID or that is the egg the
// source itself would replace is refused without a preview.
//
// Task: TASK-0566 AC-01
func TestImportWithInvalidParent(t *testing.T) {
	e := newEnv(t)
	p := e.previewOf(e.importContent(sourceEgg("Self", "S")))
	res := e.confirm(p.ID, nil)
	var self record
	res.JSON(t, &self)
	if res.Status != http.StatusCreated {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	previews := func() (n int) {
		if err := e.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM eggs.import_previews`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	open := previews()
	for name, c := range map[string]struct {
		content string
		parent  any
	}{
		"unknown":        {inheritingEgg("Child"), ids.New(ids.Egg)},
		"another kind":   {inheritingEgg("Child"), ids.New(ids.Server)},
		"empty":          {inheritingEgg("Child"), ""},
		"number":         {inheritingEgg("Child"), 7},
		"the egg itself": {sourceEgg("Self", "S"), self.ID},
	} {
		res := e.importChild(c.content, c.parent)
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" || !strings.Contains(string(res.Body), `"pointer":"/parent_egg_id"`) {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	if got := previews(); got != open {
		t.Errorf("%d previews, want %d", got, open)
	}
}

// eggGrants grants its permissions on every admin resource.
type eggGrants []permissions.Permission

func (g eggGrants) Grants(context.Context, authz.Subject, authz.Resource) ([]permissions.Permission, error) {
	return g, nil
}

// S-01: the preview shows parts of the parent, so the caller needs
// admin.eggs.read for it. The catalog lets admin.eggs.manage imply that
// permission; the service does not rely on it.
//
// Task: TASK-0566 AC-01
func TestImportParentNeedsRead(t *testing.T) {
	e := newEnv(t)
	parent := e.p.CreateEgg(e.root, format.TestServer())
	service := func(held ...permissions.Permission) *eggs.Service {
		svc := e.service(eggs.Deps{})
		svc.Authz = authz.New(eggGrants(held))
		return svc
	}
	manage, both := service(permissions.AdminEggsManage), service(permissions.AdminEggsManage, permissions.AdminEggsRead)
	subj := paneltest.Subject(e.root)
	in := eggs.ImportInput{Content: []byte(inheritingEgg("Child")), ParentEggID: parent.ID}
	if p, err := manage.Import(t.Context(), subj, in); problem.CodeOf(err) != "forbidden" || p.ID != "" {
		t.Errorf("without admin.eggs.read: %+v, %v", p, err)
	}
	in.ParentEggID = ids.New(ids.Egg)
	if _, err := manage.Import(t.Context(), subj, in); problem.CodeOf(err) != "forbidden" {
		t.Errorf("an unknown parent without admin.eggs.read: %v", err)
	}
	in.ParentEggID = ""
	if _, err := manage.Import(t.Context(), subj, in); err != nil {
		t.Errorf("without a parent: %v", err)
	}
	in.ParentEggID = parent.ID
	if _, err := both.Import(t.Context(), subj, in); err != nil {
		t.Errorf("with admin.eggs.read: %v", err)
	}
	if res := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-imports", Cookie: e.delegate("reader", "admin.eggs.read"),
		Body: map[string]any{"source_kind": "content", "content": inheritingEgg("Child"), "url": nil, "parent_egg_id": parent.ID}}); res.Status != http.StatusForbidden {
		t.Errorf("a reader imported: %d %s", res.Status, res.Body)
	}
}
