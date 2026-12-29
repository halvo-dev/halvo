package servers_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

const ownLine = `sh prepare.sh && exec ./srv --port {{server.container_port}} --motd "{{var.HALVO_TEST_GREETING}}"`

// newShellWorld is a lifecycle world with a v1.13 node and a shell egg, whose
// SECRET_TOKEN is hidden from the owner.
func newShellWorld(t *testing.T) (*lw, string) {
	t.Helper()
	negotiateV113(t)
	w := newLW(t)
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	def := shellEgg()
	for i := range def.Variables {
		if def.Variables[i].EnvName == "SECRET_TOKEN" {
			def.Variables[i].UserAccess = "hidden"
		}
	}
	return w, w.p.CreateEgg(w.root, def).ID
}

// patchStartup sends an admin startup update with the current generation.
func (w *lw) patchStartup(srv string, body map[string]any) paneltest.Response {
	w.t.Helper()
	full := map[string]any{"expected_generation": w.config(srv)}
	for k, v := range body {
		full[k] = v
	}
	return w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"), full)
}

type adminStartup struct {
	Line    *string `json:"startup_command"`
	Skip    bool    `json:"skip_install"`
	Install struct {
		State string `json:"state"`
	} `json:"install"`
}

func (w *lw) adminStartup(srv string) adminStartup {
	w.t.Helper()
	res := w.do(w.admin, http.MethodGet, w.adminPath(srv, ""), nil)
	okStatus(w.t, "admin read", res, http.StatusOK)
	for _, member := range []string{`"startup_command":`, `"skip_install":`} {
		if !strings.Contains(string(res.Body), member) {
			w.t.Fatalf("the admin read has no %s", member)
		}
	}
	var out adminStartup
	res.JSON(w.t, &out)
	return out
}

// builtSpec is the spec as the panel builds it. GetServer refuses one in shell
// mode until the daemon runs it (nodelink.ForContract, TASK-0564).
func (w *lw) builtSpec(srv string) *daemonv1.ServerSpec {
	w.t.Helper()
	tx, err := w.p.Pool.Begin(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.t.Context()) }()
	spec, err := w.p.App.Servers.ServerSpec(w.t.Context(), tx, w.d.NodeID, srv)
	if err != nil {
		w.t.Fatal(err)
	}
	return spec
}

func (w *lw) startupArgv(cookie, srv string) []string {
	w.t.Helper()
	res := w.do(cookie, http.MethodGet, w.clientPath(srv, "/startup"), nil)
	okStatus(w.t, "startup page", res, http.StatusOK)
	var out struct {
		Argv []string `json:"startup_argv"`
	}
	res.JSON(w.t, &out)
	return out.Argv
}

// A server's own startup line is stored per server, takes the place of the
// egg's line on the startup page and in the spec, and goes back with null. No
// variable value ever enters it (S-05, S-12): a value with shell text and
// placeholders travels in the environment only.
//
// Task: TASK-0535 AC-01
func TestOwnStartupCommand(t *testing.T) {
	w, egg := newShellWorld(t)
	const hostile = `"; $(id) {{var.SECRET_TOKEN}} {{server.id}}`
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg, "startup_command": ownLine,
		"variables": []map[string]any{{"env_name": "HALVO_TEST_GREETING", "value": hostile}, {"env_name": "SECRET_TOKEN", "value": hiddenMarker}}})
	plain := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg, "startup_command": nil})
	inForce := func(what, id, line string, own bool) {
		t.Helper()
		if got := w.adminStartup(id).Line; (got != nil) != own || own && *got != line {
			t.Errorf("%s: the admin read has %v, want %q", what, got, line)
		}
		for who, cookie := range map[string]string{"admin": w.admin, "owner": w.ownerSession} {
			if got := w.startupArgv(cookie, id); !slices.Equal(got, []string{line}) {
				t.Errorf("%s: the startup page of the %s has %q, want %q", what, who, got, line)
			}
		}
		spec := w.builtSpec(id)
		if spec.GetStartupMode() != daemonv1.StartupMode_STARTUP_MODE_SHELL || !slices.Equal(spec.GetStartupArgv(), []string{line}) {
			t.Errorf("%s: the spec has %v %q, want %q", what, spec.GetStartupMode(), spec.GetStartupArgv(), line)
		}
	}
	inForce("created", srv, ownLine, true)
	inForce("another server of the egg", plain, shellLine, false)
	if got := w.builtSpec(srv).GetEnvironment()["HALVO_TEST_GREETING"]; got != hostile {
		t.Errorf("the environment has %q", got)
	}

	const next = "./other.sh\t--token {{var.SECRET_TOKEN}}"
	res := w.patchStartup(srv, map[string]any{"startup_command": next})
	okStatus(t, "update", res, http.StatusOK)
	if !strings.Contains(string(res.Body), `"startup_command":"./other.sh\t--token {{var.SECRET_TOKEN}}"`) {
		t.Errorf("result %s", res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerStartup, activitytest.Server(srv), activitytest.Props(map[string]any{"changed": []string{"startup_command"}}))
	inForce("updated", srv, next, true)
	// The line names the hidden variable, never its value.
	noHidden(t, "startup page", w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, "/startup"), nil), hiddenMarker)
	okStatus(t, "an unrelated change", w.patchStartup(srv, map[string]any{"variables": map[string]string{"HALVO_TEST_GREETING": "hi"}}), http.StatusOK)
	inForce("after an unrelated change", srv, next, true)
	res = w.patchStartup(srv, map[string]any{"startup_command": nil})
	okStatus(t, "back to the egg", res, http.StatusOK)
	if !strings.Contains(string(res.Body), `"startup_command":null`) {
		t.Errorf("result %s", res.Body)
	}
	inForce("back to the egg", srv, shellLine, false)
}

// Free text is refused for an argv egg, on create and on change, and so is
// every line the daemon could not render: nothing of the request is stored.
//
// Task: TASK-0535 AC-01
func TestOwnStartupCommandIsValidated(t *testing.T) {
	w, egg := newShellWorld(t)
	argv := w.p.CreateEgg(w.root, writableEgg()).ID
	body := func(egg string, line any) map[string]any {
		return map[string]any{"owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg, "startup_command": line}
	}
	srv := w.ownedServer(body(egg, ownLine))
	plain := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": argv})
	all, gen := w.count(`SELECT count(*) FROM servers.servers`), w.config(srv)

	wantPointer(t, w.createWith(nil, body(argv, "./srv")), "/startup_command")
	wantPointer(t, w.patchStartup(plain, map[string]any{"startup_command": "./srv"}), "/startup_command")
	wantPointer(t, w.patchStartup(srv, map[string]any{"egg_id": argv, "startup_command": "./srv"}), "/startup_command")
	okStatus(t, "null for an argv egg", w.patchStartup(plain, map[string]any{"startup_command": nil}), http.StatusOK)
	for name, line := range map[string]any{
		"empty": "", "blank": " \t ", "line break": "./a\n./b", "carriage return": "./a\r", "NUL": "./a\x00", "C1 control": "./a\u0085",
		"too long": strings.Repeat("a", 4097), "number": 5, "unknown key": "./a {{node.token}}", "undeclared variable": "./a {{var.NOPE}}",
		"open placeholder": "./a {{", "nested placeholder": "./a {{var.{{server.id}}}}",
	} {
		if res := w.createWith(nil, body(egg, line)); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("create, %s: %d %s", name, res.Status, res.Body)
		} else {
			wantPointer(t, res, "/startup_command")
		}
		if res := w.patchStartup(srv, map[string]any{"startup_command": line, "skip_install": true}); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("update, %s: %d %s", name, res.Status, res.Body)
		} else {
			wantPointer(t, res, "/startup_command")
		}
	}
	okStatus(t, "the longest line", w.patchStartup(srv, map[string]any{"expected_generation": gen, "startup_command": strings.Repeat("ä", 2048)}), http.StatusOK)
	if got := w.count(`SELECT count(*) FROM servers.servers`); got != all {
		t.Errorf("%d servers of refused creates are stored", got-all)
	}
	if w.adminStartup(srv).Skip {
		t.Error("a refused update stored its other value")
	}
}

// Another egg clears the line, which was written for the old one, unless the
// same request sets one.
//
// Task: TASK-0535 AC-01
func TestEggChangeClearsTheOwnStartupCommand(t *testing.T) {
	w, egg := newShellWorld(t)
	def := shellEgg()
	def.Name = "Second shell egg"
	second := w.p.CreateEgg(w.root, def).ID
	argv := w.p.CreateEgg(w.root, writableEgg()).ID
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg, "startup_command": ownLine})
	okStatus(t, "egg change with a line", w.patchStartup(srv, map[string]any{"egg_id": second, "startup_command": "./second"}), http.StatusOK)
	if got := w.adminStartup(srv).Line; got == nil || *got != "./second" {
		t.Fatalf("the line of the request is lost: %v", got)
	}
	okStatus(t, "egg change", w.patchStartup(srv, map[string]any{"egg_id": egg}), http.StatusOK)
	if got := w.adminStartup(srv).Line; got != nil {
		t.Fatalf("the line of the old egg stays: %q", *got)
	}
	okStatus(t, "own line again", w.patchStartup(srv, map[string]any{"startup_command": ownLine}), http.StatusOK)
	okStatus(t, "to an argv egg", w.patchStartup(srv, map[string]any{"egg_id": argv}), http.StatusOK)
	if got := w.adminStartup(srv).Line; got != nil || !slices.Equal(w.builtSpec(srv).GetStartupArgv(), writableEgg().Startup[0].Argv) {
		t.Fatalf("an argv egg runs %q with the line %v", w.builtSpec(srv).GetStartupArgv(), got)
	}
}

// An update of the egg that a stored line could not follow is refused and
// names the server: neither losing the admin's line nor a server that cannot
// start is right. Other updates keep the line.
//
// Task: TASK-0535 AC-01
func TestEggUpdateRespectsOwnStartupCommands(t *testing.T) {
	w, egg := newShellWorld(t)
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg, "startup_command": ownLine})
	other := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg})
	version := int64(1)
	update := func(def format.Definition) error {
		_, err := w.p.App.Eggs.Update(t.Context(), paneltest.Subject(w.root), egg, version, def)
		return err
	}
	argv := writableEgg()
	noVariable := shellEgg()
	noVariable.Startup[0].Argv = []string{"./srv"}
	noVariable.Variables = slices.DeleteFunc(noVariable.Variables, func(v format.Variable) bool { return v.EnvName == "HALVO_TEST_GREETING" })
	for name, def := range map[string]format.Definition{"argv mode": argv, "a variable less": noVariable} {
		gen := w.gen(other)
		err := update(def)
		var refused *problem.Error
		if !errors.As(err, &refused) || refused.Code != apierrors.EggUpdateIncompatible || !strings.Contains(refused.Detail, srv) || strings.Contains(refused.Detail, other) {
			t.Errorf("%s: %+v", name, refused)
		}
		if w.gen(other) != gen || !slices.Equal(w.builtSpec(srv).GetStartupArgv(), []string{ownLine}) {
			t.Errorf("%s: a refused update changed a server", name)
		}
	}
	changed := shellEgg()
	changed.Startup[0].Argv = []string{"./new-line"}
	if err := update(changed); err != nil {
		t.Fatal(err)
	}
	if got := w.builtSpec(srv).GetStartupArgv(); !slices.Equal(got, []string{ownLine}) {
		t.Errorf("the update replaced the own line: %q", got)
	}
	if got := w.builtSpec(other).GetStartupArgv(); !slices.Equal(got, []string{"./new-line"}) {
		t.Errorf("the other server runs %q", got)
	}
	okStatus(t, "back to the egg", w.patchStartup(srv, map[string]any{"startup_command": nil}), http.StatusOK)
	version++
	if err := update(argv); err != nil {
		t.Errorf("without a stored line: %v", err)
	}
}

// The daemon takes an argv egg's elements as program arguments, so a line
// that is stored nevertheless, as a panel before this task can leave it by an
// egg update, never becomes one (S-12). The next change removes it.
//
// Task: TASK-0535 AC-01
func TestOwnStartupCommandNeverRunsAsArgv(t *testing.T) {
	w := newLW(t)
	egg := w.p.CreateEgg(w.root, startupEgg()).ID
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg})
	want := w.spec(srv).GetStartupArgv()
	w.exec(`UPDATE servers.servers SET startup_command = 'sh -c id' WHERE id = $1`, srv)
	if got := w.spec(srv).GetStartupArgv(); !slices.Equal(got, want) {
		t.Errorf("the spec has %q", got)
	}
	if got := w.startupArgv(w.ownerSession, srv); !slices.Equal(got, want) {
		t.Errorf("the startup page has %q", got)
	}
	if got := w.adminStartup(srv).Line; got != nil {
		t.Errorf("the admin read shows %q as in force", *got)
	}
	okStatus(t, "any change", w.patchStartup(srv, map[string]any{"skip_install": true}), http.StatusOK)
	if n := w.count(`SELECT count(*) FROM servers.servers WHERE startup_command IS NOT NULL`); n != 0 {
		t.Error("the line stays stored")
	}
}

// roleAdmin creates an admin with one role per permission, each on its own
// nodes, and returns the session.
func roleAdmin(t *testing.T, p *paneltest.Panel, root paneltest.User, name string, grants map[string]authz.NodeScope) string {
	t.Helper()
	user := p.CreateUser(name, false)
	var roles []string
	for perm, scope := range grants {
		title := name + " " + perm
		role, err := p.App.Roles.Create(t.Context(), paneltest.Subject(root), authz.RoleInput{Name: &title, Permissions: &[]string{perm}, Nodes: &scope})
		if err != nil {
			t.Fatal(err)
		}
		roles = append(roles, role.ID)
	}
	if _, err := p.App.Roles.AssignRoles(t.Context(), paneltest.Subject(root), user.ID, roles); err != nil {
		t.Fatal(err)
	}
	return p.Login(user)
}

// Setting the line at create needs admin.servers.startup as well (S-01): on
// the named node, and for automatic placement on every node that may be
// picked. Null needs nothing.
//
// Task: TASK-0535 AC-01
func TestOwnStartupCommandNeedsItsPermission(t *testing.T) {
	negotiateV113(t)
	w := newDW(t)
	a := w.node("a", 65536, []string{"eu"}, "192.0.2.1", "25565-25569")
	b := w.node("b", 16384, []string{"eu"}, "192.0.2.2", "25565-25569")
	for _, d := range []*paneltest.Daemon{a, b} {
		d.Contract = "v1.13"
		d.MustHello(t)
	}
	egg := w.p.CreateEgg(w.root, shellEgg()).ID
	creator := roleAdmin(t, w.p, w.root, "creator", map[string]authz.NodeScope{"admin.servers.create": authz.AllNodes()})
	onB := roleAdmin(t, w.p, w.root, "on-b", map[string]authz.NodeScope{"admin.servers.create": authz.AllNodes(), "admin.servers.startup": authz.OnNodes(b.NodeID)})
	apart := roleAdmin(t, w.p, w.root, "apart", map[string]authz.NodeScope{"admin.servers.create": authz.OnNodes(a.NodeID), "admin.servers.startup": authz.OnNodes(b.NodeID)})
	body := func(node string, line any) map[string]any {
		out := deployBody("own line", 512, map[string]any{"tags": []string{"eu"}})
		if node != "" {
			delete(out, "deploy")
			out["node_id"] = node
		}
		out["egg"], out["egg_id"], out["startup_command"] = "egg_id", egg, line
		return out
	}
	for name, c := range map[string]struct {
		cookie, node string
		line         any
		want         int
		on           string
	}{
		"node, no permission":            {creator, a.NodeID, ownLine, http.StatusForbidden, ""},
		"node, permission on another":    {onB, a.NodeID, ownLine, http.StatusForbidden, ""},
		"node, permission":               {onB, b.NodeID, ownLine, http.StatusCreated, b.NodeID},
		"node, null":                     {creator, a.NodeID, nil, http.StatusCreated, a.NodeID},
		"deploy, no permission":          {creator, "", ownLine, http.StatusForbidden, ""},
		"deploy, no node with both":      {apart, "", ownLine, http.StatusForbidden, ""},
		"deploy, permission on one node": {onB, "", ownLine, http.StatusCreated, b.NodeID},
		"deploy, null":                   {creator, "", nil, http.StatusCreated, a.NodeID},
	} {
		var before, after int
		count := func(n *int) {
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM servers.servers`).Scan(n); err != nil {
				t.Fatal(err)
			}
		}
		count(&before)
		res := w.create(c.cookie, body(c.node, c.line))
		count(&after)
		if res.Status != c.want {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
			continue
		}
		if c.want == http.StatusForbidden {
			if after != before || strings.Contains(string(res.Body), a.NodeID) {
				t.Errorf("%s: a refused create stored a server or names a node: %s", name, res.Body)
			}
			continue
		}
		var got created
		if res.JSON(t, &got); got.NodeID != c.on {
			t.Errorf("%s: on %s, want %s", name, got.NodeID, c.on)
		}
	}
}

// While skip_install is stored, the spec has no install script, and an
// install or reinstall ends as skipped. Changing it alone starts nothing; with
// a reinstall in the same request the new value already applies.
//
// Task: TASK-0535 AC-01
func TestSkipInstall(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	def := startupEgg()
	def.Install = paneltest.EggDefinition().Install
	egg := w.p.CreateEgg(w.root, def).ID
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg, "skip_install": true})
	untouched := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg})
	script := func(id string) bool { return w.spec(id).GetInstall().GetScript() != "" }
	if !w.adminStartup(srv).Skip || script(srv) || w.adminStartup(untouched).Skip || !script(untouched) {
		t.Fatal("create did not store the switch, or it changes another server")
	}
	finish := func(cmd string, exit *int32, want string) {
		t.Helper()
		result := paneltest.Result(cmd, "")
		if exit != nil {
			result = installResult(cmd, "", exit)
		}
		for _, msg := range []*daemonv1.ConnectRequest{paneltest.Accepted(cmd, w.p.Clock.Now()), result} {
			if err := w.process(msg); err != nil {
				t.Fatal(err)
			}
		}
		if got := w.adminStartup(srv).Install.State; got != want {
			t.Fatalf("the install ended as %s, want %s", got, want)
		}
	}
	res := w.do(w.admin, http.MethodPost, w.adminPath(srv, "/reinstall"), nil)
	okStatus(t, "reinstall", res, http.StatusAccepted)
	// The result of the install is read with the switch it was queued with.
	wantStatus(t, "off during an install", w.patchStartup(srv, map[string]any{"skip_install": false}), http.StatusConflict, "server_installing")
	okStatus(t, "the same value during an install", w.patchStartup(srv, map[string]any{"skip_install": true}), http.StatusOK)
	finish(w.lastCommand(srv, "reinstall"), nil, "skipped")

	n, gen := len(w.commands(srv)), w.gen(srv)
	okStatus(t, "off", w.patchStartup(srv, map[string]any{"skip_install": false}), http.StatusOK)
	if got := w.commands(srv); len(got) != n || w.gen(srv) != gen+1 || w.adminStartup(srv).Install.State != "skipped" {
		t.Fatalf("the change alone queued %v or did not reach the spec", got)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerStartup, activitytest.Server(srv), activitytest.Props(map[string]any{"changed": []string{"skip_install"}}))
	if !script(srv) {
		t.Fatal("the spec has no script after the switch went off")
	}
	okStatus(t, "reinstall", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/reinstall"), nil), http.StatusAccepted)
	finish(w.lastCommand(srv, "reinstall"), ptr[int32](0), "succeeded")

	w.p.Clock.Advance(1)
	res = w.patchStartup(srv, map[string]any{"skip_install": true, "reinstall": true})
	okStatus(t, "on with a reinstall", res, http.StatusOK)
	if script(srv) || !strings.Contains(string(res.Body), `"skip_install":true`) {
		t.Fatalf("the reinstall of the same request runs the script: %s", res.Body)
	}
	finish(w.lastCommand(srv, "reinstall"), nil, "skipped")
	okStatus(t, "another change", w.patchStartup(srv, map[string]any{"variables": map[string]string{"PLAYERS": "25"}}), http.StatusOK)
	if !w.adminStartup(srv).Skip {
		t.Fatal("a change without the switch cleared it")
	}
}

// A writable installer sets nothing in a spec without an installer, and the
// server's own line keeps the egg's other labels out of the spec.
//
// Task: TASK-0535 AC-01
func TestSpecWithoutAnInstaller(t *testing.T) {
	t.Parallel()
	def := shellEgg()
	srv := servers.Server{ID: "srv_01m834d12we2e8b2v8d8353hcz", Generation: 1, ContainerPort: 25565, ImageLabel: def.Images[0].Label,
		StartupLabel: def.Startup[0].Label, Limits: servers.Limits{MemoryMiB: 1024, CPUPercent: 100, DiskMiB: 1024}, SkipInstall: true, StartupCommand: ptr(ownLine)}
	spec, err := servers.BuildSpec(srv, def, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if spec.GetInstall() != nil || !slices.Equal(spec.GetStartupArgv(), []string{ownLine}) {
		t.Fatalf("spec: %v", spec)
	}
}
