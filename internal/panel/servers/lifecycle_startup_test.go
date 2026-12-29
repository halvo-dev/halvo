package servers_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

const hiddenMarker = "hidden-value-7f3a"

// startupEgg is the test-server egg with a second image, a second startup
// command, a write variable in the argv, a read and a hidden variable.
func startupEgg() format.Definition {
	d := paneltest.EggDefinition()
	d.Name = "Startup egg"
	d.Install = nil
	d.Images = append(d.Images, format.Image{Label: "Alt", Ref: "ghcr.io/halvo/test-server:alt"})
	d.Startup = append(d.Startup, format.StartupCommand{Label: "Verbose", Argv: []string{"/halvo-test-server", "--verbose"}})
	d.Startup[0].Argv = append(d.Startup[0].Argv, "--motd", "{{var.MOTD}}")
	d.Variables = append(d.Variables,
		format.Variable{EnvName: "MOTD", Name: "Message of the day", Description: "Shown on join.", Default: "hello", UserAccess: "write",
			Rules: format.Rules{Type: "string", Required: true, Patterns: []string{}, Values: []string{}}},
		format.Variable{EnvName: "PLAYERS", Name: "Players", Default: "20", UserAccess: "write",
			Rules: format.Rules{Type: "integer", Required: true, Minimum: ptr[int64](1), Maximum: ptr[int64](100), Patterns: []string{}, Values: []string{}}})
	return d
}

// SPEC-0005 AC-19 (D26, D27, D53): the admin startup (egg change only while
// offline with values kept or defaulted and the full create validation,
// custom image grammar, startup label, hidden variable, reinstall) and the
// client startup page (hidden variables absent from the raw JSON, argv
// templates unrendered) and update (write variable accepted with
// generation + 1, read 403, invalid 422, image_label 403 before the
// variables are read, the egg's labels only; no startup command change).
// AC: SPEC-0005 AC-19
func TestStartup(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	egg := w.p.CreateEgg(w.root, startupEgg()).ID
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg, "skip_install": true,
		"variables": []map[string]any{{"env_name": "SECRET_TOKEN", "value": hiddenMarker}}})
	admin := func(body map[string]any) paneltest.Response {
		full := map[string]any{"expected_generation": w.config(srv)}
		for k, v := range body {
			full[k] = v
		}
		return w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"), full)
	}

	// Client page: no hidden variable at all, templates unrendered.
	res := w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, "/startup"), nil)
	okStatus(t, "startup page", res, http.StatusOK)
	raw := string(res.Body)
	if strings.Contains(raw, "SECRET_TOKEN") || strings.Contains(raw, hiddenMarker) || strings.Contains(raw, "Secret token") {
		t.Fatalf("hidden variable on the startup page: %s", raw)
	}
	if !strings.Contains(raw, "{{var.MOTD}}") || !strings.Contains(raw, `"image_label":"Test server"`) || !strings.Contains(raw, `"custom_image":false`) {
		t.Fatalf("startup page: %s", raw)
	}
	var page struct {
		Images    []struct{ Label string } `json:"images"`
		Variables []struct {
			Env    string `json:"env_name"`
			Access string `json:"user_access"`
			Value  string `json:"value"`
		} `json:"variables"`
	}
	res.JSON(t, &page)
	if len(page.Images) != 2 || len(page.Variables) != 3 {
		t.Fatalf("startup page: %+v", page)
	}

	client := func(cookie string, body map[string]any) paneltest.Response {
		return w.do(cookie, http.MethodPatch, w.clientPath(srv, "/startup"), body)
	}
	gen := w.gen(srv)
	res = client(w.ownerSession, map[string]any{"variables": map[string]string{"MOTD": "welcome"}})
	okStatus(t, "write variable", res, http.StatusOK)
	wantJSONKeys(t, "ClientStartupUpdateResult", res, "generation", "image_label")
	noHidden(t, "client update", res, hiddenMarker, "welcome")
	if w.gen(srv) != gen+1 {
		t.Fatal("a variable change did not bump the generation")
	}
	// SPEC-0008 D3: the variable's name, never its value.
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerStartupEdit, activitytest.Server(srv), activitytest.Actor(genactivity.UserActor, w.owner.ID),
		activitytest.Props(map[string]any{"variable": "MOTD"}), activitytest.Batch(""))
	res = client(w.ownerSession, map[string]any{"variables": map[string]string{"HALVO_TEST_GREETING": "hi"}})
	wantStatus(t, "read variable", res, http.StatusForbidden, "forbidden")
	wantPointer(t, res, "/variables/HALVO_TEST_GREETING")
	res = client(w.ownerSession, map[string]any{"variables": map[string]string{"SECRET_TOKEN": "x"}})
	wantStatus(t, "hidden variable", res, http.StatusForbidden, "forbidden")
	wantPointer(t, res, "/variables/SECRET_TOKEN")
	res = client(w.ownerSession, map[string]any{"variables": map[string]string{"NOT_DECLARED": "x"}})
	wantStatus(t, "unknown variable answers like a hidden one", res, http.StatusForbidden, "forbidden")
	res = client(w.ownerSession, map[string]any{"variables": map[string]string{"PLAYERS": "1000"}})
	wantStatus(t, "invalid value", res, http.StatusUnprocessableEntity, "validation_failed")
	wantPointer(t, res, "/variables/PLAYERS")
	for _, body := range []map[string]any{{"startup_label": "Verbose"}, {"startup_argv": []string{"/bin/sh"}}, {"egg_id": egg}} {
		wantStatus(t, "no startup command change by clients", client(w.ownerSession, body), http.StatusUnprocessableEntity, "validation_failed")
	}
	if l := w.text("SELECT startup_label FROM servers.servers WHERE id = $1", srv); *l != "Default" {
		t.Fatal("a client changed the startup label")
	}

	// image_label needs server.startup.image, checked before the variables
	// (an invalid value would be 422). A new minute: 10 updates per minute.
	w.p.Clock.Advance(time.Minute)
	w.mustHello(nil)
	mate, mateSession := w.user("mate")
	w.member(srv, mate, "server.startup.update", "server.startup.read")
	res = client(mateSession, map[string]any{"image_label": "Alt", "variables": map[string]string{"PLAYERS": "not a number"}})
	wantStatus(t, "image without server.startup.image", res, http.StatusForbidden, "forbidden")
	wantStatus(t, "variables without image", client(mateSession, map[string]any{"variables": map[string]string{"PLAYERS": "30"}}), http.StatusOK, "")
	imager, imagerSession := w.user("imager")
	w.member(srv, imager, "server.startup.update", "server.startup.image")
	wantStatus(t, "unknown image", client(imagerSession, map[string]any{"image_label": "Nope"}), http.StatusUnprocessableEntity, "validation_failed")
	res = client(imagerSession, map[string]any{"image_label": "Alt"})
	okStatus(t, "image switch", res, http.StatusOK)
	if spec := w.spec(srv); spec.GetImage() != "ghcr.io/halvo/test-server:alt" {
		t.Fatalf("spec image %s", spec.GetImage())
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerStartupImage, activitytest.Server(srv), activitytest.Actor(genactivity.UserActor, imager.ID), activitytest.Props(map[string]any{"image": "Alt"}))
	reader, readerSession := w.user("reader")
	w.member(srv, reader, "server.console.read")
	wantStatus(t, "page without startup.read", w.do(readerSession, http.MethodGet, w.clientPath(srv, "/startup"), nil), http.StatusForbidden, "forbidden")
	wantStatus(t, "update without startup.update", client(readerSession, map[string]any{}), http.StatusForbidden, "forbidden")

	// Admin: every variable incl. hidden and read, startup label, custom
	// image, reinstall; a stale generation is 409.
	res = admin(map[string]any{"startup_label": "Verbose", "variables": map[string]string{"SECRET_TOKEN": "rotated-" + hiddenMarker, "HALVO_TEST_GREETING": "hey"}})
	okStatus(t, "admin startup", res, http.StatusOK)
	// SPEC-0013 D1 (TASK-0123): plus the network mode.
	wantJSONKeys(t, "StartupUpdateResult", res, "generation", "egg_id", "image_label", "custom_image", "startup_label", "startup_command", "skip_install", "reinstall_command_id", "network_mode", "network_name")
	noHidden(t, "admin startup", res, hiddenMarker)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerStartup, activitytest.Server(srv), activitytest.Actor(genactivity.UserActor, w.root.ID),
		activitytest.Props(map[string]any{"changed": []string{"startup_label", "variables"}}))
	if s := w.spec(srv); s.GetEnvironment()["SECRET_TOKEN"] != "rotated-"+hiddenMarker || s.GetStartupArgv()[1] != "--verbose" {
		t.Fatalf("spec after admin startup: %v %v", s.GetEnvironment(), s.GetStartupArgv())
	}
	wantStatus(t, "stale generation", w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"), map[string]any{"expected_generation": 1}), http.StatusConflict, "conflict")
	wantPointer(t, admin(map[string]any{"custom_image": "Not A Ref"}), "/custom_image")
	wantPointer(t, admin(map[string]any{"custom_image": "ghcr.io/x/y:1", "image_label": "Alt"}), "/custom_image")
	res = admin(map[string]any{"custom_image": "registry.example.com/team/paper:1.21"})
	okStatus(t, "custom image", res, http.StatusOK)
	var r struct {
		Image  *string `json:"image_label"`
		Custom *string `json:"custom_image"`
		Cmd    *string `json:"reinstall_command_id"`
	}
	res.JSON(t, &r)
	if r.Image != nil || r.Custom == nil || w.spec(srv).GetImage() != "registry.example.com/team/paper:1.21" {
		t.Fatalf("custom image result %+v", r)
	}
	wantStatus(t, "clients cannot undo a custom image", client(imagerSession, map[string]any{"image_label": "Alt"}), http.StatusUnprocessableEntity, "")
	res = w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, "/startup"), nil)
	if !strings.Contains(string(res.Body), `"custom_image":true`) || !strings.Contains(string(res.Body), `"image_label":null`) {
		t.Fatalf("startup page with a custom image: %s", res.Body)
	}
	wantStatus(t, "back to a label", admin(map[string]any{"image_label": "Test server"}), http.StatusOK, "")
	res = admin(map[string]any{"reinstall": true})
	okStatus(t, "reinstall", res, http.StatusOK)
	res.JSON(t, &r)
	if r.Cmd == nil {
		t.Fatal("reinstall: no command")
	}
	if a := w.text("SELECT action FROM servers.commands WHERE id = $1", *r.Cmd); *a != "reinstall" {
		t.Fatalf("reinstall queued %s", *a)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerReinstall, activitytest.Server(srv), activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Admin(true))
	for _, e := range activitytest.Events(t, w.p.Pool, "") {
		if strings.Contains(e.Raw, hiddenMarker) || strings.Contains(e.Raw, "welcome") {
			t.Fatalf("a variable value in an event: %s", e)
		}
	}
	wantStatus(t, "reinstall while installing", admin(map[string]any{"reinstall": true}), http.StatusConflict, "server_installing")
	wantStatus(t, "egg change while installing", admin(map[string]any{"egg_id": w.p.CreateEgg(w.root, func() format.Definition {
		d := startupEgg()
		d.Name = "Install race egg"
		return d
	}()).ID}), http.StatusConflict, "server_installing")
	w.exec("UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", srv)

	// Egg change: refused while running; offline, values are kept where valid
	// under the new egg, defaults otherwise.
	next := startupEgg()
	next.Name = "Next egg"
	next.Variables[len(next.Variables)-1].Rules.Maximum = ptr[int64](25) // PLAYERS=30 is invalid there
	nextEgg := w.p.CreateEgg(w.root, next).ID
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", srv)
	wantStatus(t, "egg change while running", admin(map[string]any{"egg_id": nextEgg}), http.StatusConflict, "server_must_be_offline")
	w.exec("UPDATE servers.servers SET runtime_state = 'offline' WHERE id = $1", srv)
	wantStatus(t, "egg change offline", admin(map[string]any{"egg_id": nextEgg}), http.StatusOK, "")
	env := w.spec(srv).GetEnvironment()
	if env["MOTD"] != "welcome" || env["PLAYERS"] != "20" || env["SECRET_TOKEN"] != "rotated-"+hiddenMarker {
		t.Fatalf("values after the egg change: %v", env)
	}
	if e := w.text("SELECT egg_id FROM servers.servers WHERE id = $1", srv); *e != nextEgg {
		t.Fatal("egg not changed")
	}
	wantPointer(t, admin(map[string]any{"egg_id": "egg_01m834d12we2e8b2v8d8353hcz"}), "/egg_id")
	// Full create validation: a JVM egg below 1024 MiB is 422.
	paper := paperEgg(t, w.rw, nil)
	wantPointer(t, admin(map[string]any{"egg_id": paper}), "/limits/memory_mib")
	wantStatus(t, "non-admin", w.do(w.ownerSession, http.MethodPatch, w.adminPath(srv, "/startup"), map[string]any{}), http.StatusForbidden, "forbidden")
}

// SPEC-0005 AC-48 (D51): a client PATCH that renders a planner-owned flag
// (-Xmx99G) or a D57-forbidden argument (/bin/sh) together with a valid
// second variable is 422 at the offending variable and stores neither
// value; the admin update behaves the same; the check is the create path's
// validator (test seam).
// AC: SPEC-0005 AC-48
func TestRenderCheckOnStartupChange(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	egg := paperEgg(t, w.rw, func(d *format.Definition) {
		d.Name = "Paper with options"
		d.Startup[0].Argv = []string{"java", "{{JVM_OPTS}}", "{{var.OPTS}}", "-jar", "{{var.SERVER_JARFILE}}", "nogui"}
		d.Variables = append(d.Variables, format.Variable{EnvName: "OPTS", Name: "Options", Default: "-Dx=1", UserAccess: "write",
			Rules: format.Rules{Type: "string", Required: true, Patterns: []string{}, Values: []string{}}})
	})
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg, "skip_install": true, "limits": limits(4096, 100, 4096)})
	values := func() (string, string) {
		env := w.spec(srv).GetEnvironment()
		return env["OPTS"], env["MINECRAFT_VERSION"]
	}
	opts0, ver0 := values()
	for _, bad := range []string{"-Xmx99G", "/bin/sh"} {
		before := w.p.App.Servers.RenderChecks()
		res := w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, "/startup"),
			map[string]any{"variables": map[string]string{"OPTS": bad, "MINECRAFT_VERSION": "1.21.4"}})
		wantStatus(t, "client "+bad, res, http.StatusUnprocessableEntity, "validation_failed")
		wantPointer(t, res, "/variables/OPTS")
		var p struct {
			Errors []struct{ Pointer string } `json:"errors"`
		}
		res.JSON(t, &p)
		if len(p.Errors) != 1 {
			t.Fatalf("%s: the valid variable is blamed too: %s", bad, res.Body)
		}
		if w.p.App.Servers.RenderChecks() <= before {
			t.Fatal("the client startup change did not run the create path's validator")
		}
		if o, v := values(); o != opts0 || v != ver0 {
			t.Fatalf("%s: a value was stored (%s, %s)", bad, o, v)
		}
		res = w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"),
			map[string]any{"expected_generation": w.config(srv), "variables": map[string]string{"OPTS": bad, "MINECRAFT_VERSION": "1.21.4"}})
		wantStatus(t, "admin "+bad, res, http.StatusUnprocessableEntity, "validation_failed")
		wantPointer(t, res, "/variables/OPTS")
		if o, v := values(); o != opts0 || v != ver0 {
			t.Fatalf("admin %s: a value was stored (%s, %s)", bad, o, v)
		}
	}
	wantStatus(t, "harmless", w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, "/startup"),
		map[string]any{"variables": map[string]string{"OPTS": "-Dpaper.x=2", "MINECRAFT_VERSION": "1.21.4"}}), http.StatusOK, "")
	if o, v := values(); o != "-Dpaper.x=2" || v != "1.21.4" {
		t.Fatalf("valid values not stored: %s %s", o, v)
	}
	// The create path counts on the same seam.
	before := w.p.App.Servers.RenderChecks()
	w.ownedServer(nil)
	if w.p.App.Servers.RenderChecks() != before+1 {
		t.Fatal("create does not use the shared validator")
	}
}

// SPEC-0005 D6, D51, D73 (5): eggs whose argv use server.primary_ip and
// server.primary_port pass the render check with the primary allocation in
// the context (create, client and admin startup, with and without a
// primary), and the D57 and D59 checks still run on the whole rendered
// argv around them.
func TestPrimaryKeysInRenderCheck(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "25565-25566")
	plain := startupEgg()
	plain.Name = "Primary keys egg"
	plain.Startup[0].Argv = []string{"/halvo-test-server", "--bind", "{{server.primary_ip}}:{{server.primary_port}}", "--motd", "{{var.MOTD}}"}
	egg := w.p.CreateEgg(w.root, plain).ID
	body := func(motd string) map[string]any {
		return map[string]any{"owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg, "skip_install": true,
			"variables": []map[string]any{{"env_name": "MOTD", "value": motd}}}
	}
	// D57 on the full argv at create, with a primary.
	wantPointer(t, w.createWith(explicit(w.alloc("203.0.113.9", 25566)), body("/bin/sh")), "/variables")
	srv := w.mustCreateWith(explicit(w.alloc("203.0.113.9", 25565)), body("welcome"))
	if argv := w.spec(srv).GetStartupArgv(); argv[2] != "{{server.primary_ip}}:{{server.primary_port}}" {
		t.Fatalf("the spec carries the template unrendered: %v", argv)
	}
	noPrimary := w.mustCreateWith(nil, body("welcome")) // renders ":0", as the daemon does
	for _, id := range []string{srv, noPrimary} {
		res := w.do(w.ownerSession, http.MethodPatch, w.clientPath(id, "/startup"), map[string]any{"variables": map[string]string{"MOTD": "/bin/sh"}})
		wantStatus(t, "client D57", res, http.StatusUnprocessableEntity, "validation_failed")
		wantPointer(t, res, "/variables/MOTD")
		res = w.do(w.admin, http.MethodPatch, w.adminPath(id, "/startup"), map[string]any{"expected_generation": w.config(id), "variables": map[string]string{"MOTD": "sh"}})
		wantPointer(t, res, "/variables/MOTD")
		wantStatus(t, "client harmless", w.do(w.ownerSession, http.MethodPatch, w.clientPath(id, "/startup"),
			map[string]any{"variables": map[string]string{"MOTD": "hi"}}), http.StatusOK, "")
	}

	// A JVM egg: D59 still refuses a planner-owned flag beside the keys.
	jvmEgg := paperEgg(t, w.rw, func(d *format.Definition) {
		d.Name = "Paper with primary keys"
		d.Startup[0].Argv = []string{"java", "{{JVM_OPTS}}", "-Dserver.ip={{server.primary_ip}}", "-Dserver.port={{server.primary_port}}",
			"{{var.OPTS}}", "-jar", "{{var.SERVER_JARFILE}}", "nogui"}
		d.Variables = append(d.Variables, format.Variable{EnvName: "OPTS", Name: "Options", Default: "-Dx=1", UserAccess: "write",
			Rules: format.Rules{Type: "string", Required: true, Patterns: []string{}, Values: []string{}}})
	})
	w.mustAllocs("203.0.113.10", "25565")
	paper := w.mustCreateWith(explicit(w.alloc("203.0.113.10", 25565)), map[string]any{"owner_id": w.owner.ID, "egg": "egg_id",
		"egg_id": jvmEgg, "skip_install": true, "limits": limits(4096, 100, 4096)})
	res := w.do(w.ownerSession, http.MethodPatch, w.clientPath(paper, "/startup"), map[string]any{"variables": map[string]string{"OPTS": "-Xmx9G"}})
	wantStatus(t, "client D59", res, http.StatusUnprocessableEntity, "validation_failed")
	wantPointer(t, res, "/variables/OPTS")
	wantStatus(t, "JVM harmless", w.do(w.ownerSession, http.MethodPatch, w.clientPath(paper, "/startup"),
		map[string]any{"variables": map[string]string{"OPTS": "-Dpaper.x=2"}}), http.StatusOK, "")
}
