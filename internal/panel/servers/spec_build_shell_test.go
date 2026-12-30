package servers_test

import (
	"context"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/proto"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

const shellLine = `if [ -f update.sh ]; then sh update.sh; fi; exec ./srv --port {{server.container_port}} --motd "{{var.HALVO_TEST_GREETING}}"`

// shellEgg is the test egg in shell mode, with a writable installer as an
// import gives it.
func shellEgg() format.Definition {
	d := writableEgg()
	d.Name, d.StartupMode = "Shell egg", new(format.StartupModeShell)
	d.Startup[0].Argv = []string{shellLine}
	return d
}

// stopEgg is an argv egg with a stop of v1.13.
func stopEgg(name string, stop format.Stop) format.Definition {
	d := writableEgg()
	d.Name, d.Install.Rootfs, d.Stop = name+" egg", nil, stop
	return d
}

// currentNodeEggs are the eggs that only a v1.13 node can run. nodelink names
// the shell mode and the writable installer in its refusal, not the stops.
func currentNodeEggs() map[string]format.Definition {
	return map[string]format.Definition{"shell": shellEgg(), "writable installer": writableEgg(),
		"native stop": stopEgg("Native stop", format.Stop{Kind: format.StopNative}),
		"SIGABRT":     stopEgg("SIGABRT", format.Stop{Kind: format.StopSignal, Signal: new("SIGABRT")}),
		"SIGKILL":     stopEgg("SIGKILL", format.Stop{Kind: format.StopSignal, Signal: new("SIGKILL")}),
		"regex edit":  fileEgg("Regex edit", format.ConfigFile{Path: "a.yml"}, format.ConfigEdit{Key: "a", WhenCurrentMatches: new("^x$")}),
		"array edit":  fileEgg("Array edit", format.ConfigFile{Path: "a.yml"}, format.ConfigEdit{Key: "a[0]"}),
		"file name":   fileEgg("File name", format.ConfigFile{Path: "{{server.id}}.yml", PathTemplate: true}, format.ConfigEdit{Key: "a"}),
		"hytale":      hytaleEgg(),
	}
}

// hytaleEgg is an argv egg with the Hytale sign-in.
func hytaleEgg() format.Definition {
	d := writableEgg()
	d.Name, d.Install.Rootfs, d.Features = "Hytale egg", nil, []string{format.FeatureHytale}
	return d
}

// Every feature of the format has its own value in the contract, and the
// contract has no other: a feature that a list forgets never reaches a node.
//
// Task: TASK-0670 AC-01
func TestSpecFeaturesOfTheContract(t *testing.T) {
	t.Parallel()
	var want []daemonv1.EggFeature
	for n := range daemonv1.EggFeature_name {
		if n != 0 {
			want = append(want, daemonv1.EggFeature(n))
		}
	}
	slices.Sort(want)
	d := writableEgg()
	d.Features = format.Features
	if got := buildSpec(t, d, nil).GetFeatures(); !slices.Equal(got, want) {
		t.Errorf("features %v, want %v", got, want)
	}
}

// fileEgg is an argv egg with one yaml file and one edit.
func fileEgg(name string, f format.ConfigFile, e format.ConfigEdit) format.Definition {
	d := writableEgg()
	e.Value, e.Type = "$1", "auto"
	f.Parser, f.Edits = "yaml", []format.ConfigEdit{e}
	d.Name, d.Install.Rootfs, d.ConfigFiles = name+" egg", nil, []format.ConfigFile{f}
	return d
}

// The spec carries the conditions and the file name as the egg has them.
//
// Task: TASK-0566 AC-02
func TestConfigFileSpec(t *testing.T) {
	t.Parallel()
	eggs := currentNodeEggs()
	if f := buildSpec(t, eggs["regex edit"], nil).GetConfigFiles()[0]; f.GetPathTemplate() || f.GetEdits()[0].GetWhenCurrentMatches() != "^x$" || f.GetEdits()[0].WhenCurrentEquals != nil {
		t.Errorf("regex edit: %v", f)
	}
	if f := buildSpec(t, eggs["array edit"], nil).GetConfigFiles()[0]; f.GetEdits()[0].GetKey() != "a[0]" || f.GetEdits()[0].WhenCurrentMatches != nil {
		t.Errorf("array edit: %v", f)
	}
	if f := buildSpec(t, eggs["file name"], nil).GetConfigFiles()[0]; !f.GetPathTemplate() || f.GetPath() != "{{server.id}}.yml" {
		t.Errorf("file name: %v", f)
	}
}

// writableEgg is an argv egg whose installer has a writable root file system.
func writableEgg() format.Definition {
	d := paneltest.EggDefinition()
	d.Name, d.Install.Rootfs = "Writable installer egg", new(format.RootfsWritable)
	for i := range d.Variables {
		d.Variables[i].UserAccess = "write"
	}
	return d
}

func buildSpec(t *testing.T, def format.Definition, values map[string]string) *daemonv1.ServerSpec {
	t.Helper()
	if errs := format.Validate(def); len(errs) > 0 {
		t.Fatal(errs)
	}
	srv := servers.Server{ID: "srv_01m834d12we2e8b2v8d8353hcz", Generation: 1, ContainerPort: 25565, ImageLabel: def.Images[0].Label,
		StartupLabel: def.Startup[0].Label, Limits: servers.Limits{MemoryMiB: 1024, CPUPercent: 100, DiskMiB: 1024}}
	spec, err := servers.BuildSpec(srv, def, values)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// The spec of a shell-mode egg carries the mode and the startup line exactly
// as the egg has it. No variable value changes the line (S-05, S-12): values
// travel only in the environment.
//
// Task: TASK-0564 AC-03
func TestShellSpec(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "plain", "a b", "$(id)", "`id`", `";id;"`, "'", "${HOME}", "{{server.id}}", "{{var.SECRET_TOKEN}}", "-c", "/bin/sh"} {
		spec := buildSpec(t, shellEgg(), map[string]string{"HALVO_TEST_GREETING": value, "SECRET_TOKEN": value})
		if spec.GetStartupMode() != daemonv1.StartupMode_STARTUP_MODE_SHELL || !slices.Equal(spec.GetStartupArgv(), []string{shellLine}) {
			t.Fatalf("value %q: mode %v, argv %q", value, spec.GetStartupMode(), spec.GetStartupArgv())
		}
		if spec.GetInstall().GetRootfs() != daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE || spec.GetRuntime() == daemonv1.EggRuntime_EGG_RUNTIME_JVM {
			t.Fatalf("rootfs %v, runtime %v", spec.GetInstall().GetRootfs(), spec.GetRuntime())
		}
		if got := spec.GetEnvironment()["HALVO_TEST_GREETING"]; got != value {
			t.Fatalf("environment has %q, want %q", got, value)
		}
	}
}

// An argv egg's spec has neither v1.13 field, also when the definition names
// the defaults, so nodes of every version get what they always got.
//
// Task: TASK-0564 AC-01, AC-03
func TestArgvSpecIsUnchanged(t *testing.T) {
	t.Parallel()
	values := map[string]string{"HALVO_TEST_GREETING": "hi"}
	def := paneltest.EggDefinition()
	plain := buildSpec(t, def, values)
	if plain.GetStartupMode() != daemonv1.StartupMode_STARTUP_MODE_UNSPECIFIED || plain.GetInstall().GetRootfs() != daemonv1.InstallRootfs_INSTALL_ROOTFS_UNSPECIFIED {
		t.Fatalf("mode %v, rootfs %v", plain.GetStartupMode(), plain.GetInstall().GetRootfs())
	}
	if !slices.Equal(plain.GetStartupArgv(), def.Startup[0].Argv) {
		t.Fatalf("argv %q", plain.GetStartupArgv())
	}
	def.StartupMode, def.Install.Rootfs = new(format.StartupModeArgv), new(format.RootfsReadOnly)
	if named := buildSpec(t, def, values); !proto.Equal(plain, named) {
		t.Fatalf("explicit defaults change the spec:\n%v\n%v", plain, named)
	}
	for _, contract := range infra.SupportedContractVersions {
		if out, ok := nodelink.ForContract(&daemonv1.GetServerResponse{Server: plain}, contract); !ok || !slices.Equal(out.GetServer().GetStartupArgv(), def.Startup[0].Argv) {
			t.Errorf("%s: the spec is refused or changed", contract)
		}
	}
}

// Every stop kind and signal of the API contract has its own form in the spec,
// and together they use every signal of the node contract. A stop the panel
// does not know is an error.
//
// Task: TASK-0565 AC-01
func TestSpecStopsOfTheContract(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../contracts/openapi/panel.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Components struct {
			Schemas struct {
				EggStop struct {
					Properties struct {
						Kind struct{ Enum []string }
					}
				} `yaml:"EggStop"`
				EggStopSignal struct{ Enum []string } `yaml:"EggStopSignal"`
			}
		}
	}
	if err := yaml.Unmarshal(data, &contract); err != nil {
		t.Fatal(err)
	}
	kinds, signals := contract.Components.Schemas.EggStop.Properties.Kind.Enum, contract.Components.Schemas.EggStopSignal.Enum
	if len(kinds) == 0 || len(signals) == 0 {
		t.Fatalf("the contract has the kinds %q and the signals %q", kinds, signals)
	}
	stopOf := func(stop format.Stop) *daemonv1.StopMethod {
		def := paneltest.EggDefinition()
		def.Stop = stop
		return buildSpec(t, def, nil).GetStop()
	}
	sent := map[daemonv1.StopSignal]string{}
	for _, kind := range kinds {
		switch kind {
		case "command":
			if got := stopOf(format.Stop{Kind: kind, Command: new("end")}); got.GetStdinCommand() != "end" {
				t.Errorf("command: %v", got)
			}
		case "native":
			if got := stopOf(format.Stop{Kind: kind}); got.GetNative() == nil {
				t.Errorf("native: %v", got)
			}
		case "signal":
			for _, name := range signals {
				got := stopOf(format.Stop{Kind: kind, Signal: &name}).GetSignal()
				if got.String() != "STOP_SIGNAL_"+name {
					t.Errorf("%s: %v", name, got)
				}
				sent[got] = name
			}
		default:
			t.Errorf("the contract has the kind %q, which this test does not know", kind)
		}
	}
	for n, name := range daemonv1.StopSignal_name {
		if _, ok := sent[daemonv1.StopSignal(n)]; ok == (n == 0) {
			t.Errorf("%s is sent: %v", name, ok)
		}
	}
	for name, stop := range map[string]format.Stop{"no kind": {}, "unknown kind": {Kind: "kill"}, "signal without a signal": {Kind: "signal"},
		"unknown signal": {Kind: "signal", Signal: new("SIGSTOP")}, "command without a command": {Kind: "command"}} {
		def := paneltest.EggDefinition()
		def.Stop = stop
		srv := servers.Server{ID: "srv_01m834d12we2e8b2v8d8353hcz", Generation: 1, ImageLabel: def.Images[0].Label, StartupLabel: def.Startup[0].Label}
		if spec, err := servers.BuildSpec(srv, def, nil); err == nil || spec != nil {
			t.Errorf("%s: spec %v, error %v", name, spec, err)
		}
	}
}

// outdatedReason asserts D72's answer: 503 feature_unavailable with the
// reason node_outdated.
func outdatedReason(t *testing.T, what string, res paneltest.Response) {
	t.Helper()
	wantStatus(t, what, res, http.StatusServiceUnavailable, "feature_unavailable")
	if !strings.Contains(string(res.Body), `"node_outdated"`) {
		t.Errorf("%s: no reason: %s", what, res.Body)
	}
}

// A node before v1.13 never runs an egg that needs a shell, a writable
// installer or one of the newer stops: create, start, restart and every reinstall are 503, nothing is
// queued, the server shows node_outdated, and the spec does not reach the
// node. Stopping stays possible, and so does the way out: another egg. Such a
// server exists only after its node went back to an older daemon.
//
// Task: TASK-0564 AC-02, AC-03
// Task: TASK-0565 AC-01
func TestShellEggNeedsACurrentNode(t *testing.T) {
	negotiateV113(t)
	w := newLW(t)
	hello := func(contract string) {
		w.d.Contract = contract
		w.d.MustHello(t)
	}
	for name, def := range currentNodeEggs() {
		hello("v1.13")
		plain := paneltest.EggDefinition()
		plain.Name = name + " before the update"
		egg := w.p.CreateEgg(w.root, plain).ID
		body := map[string]any{"owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg}
		srv := w.mustCreateWith(nil, body)
		outdated := func() bool {
			var s struct {
				NodeOutdated bool `json:"node_outdated"`
			}
			w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, ""), nil).JSON(t, &s)
			return s.NodeOutdated
		}
		hello("v1.12")
		if outdated() {
			t.Fatalf("%s: the node is outdated for an argv egg", name)
		}
		hello("v1.13")
		if _, err := w.p.App.Eggs.Update(t.Context(), paneltest.Subject(w.root), egg, 1, def); err != nil {
			t.Fatal(err)
		}
		if outdated() {
			t.Errorf("%s: a v1.13 node is outdated", name)
		}
		hello("v1.12")
		if !outdated() {
			t.Errorf("%s: node_outdated is not set", name)
		}
		n, all, gen := w.count(`SELECT count(*) FROM servers.commands`), w.count(`SELECT count(*) FROM servers.servers`), w.gen(srv)
		power := func(action string) paneltest.Response {
			return w.do(w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]any{"action": action})
		}
		startup := func(body map[string]any) paneltest.Response {
			body["expected_generation"] = w.config(srv)
			if _, ok := body["reinstall"]; !ok {
				body["reinstall"] = true
			}
			return w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"), body)
		}
		outdatedReason(t, name+": create", w.createWith(nil, body))
		outdatedReason(t, name+": start", power("start"))
		outdatedReason(t, name+": restart", power("restart"))
		if err := w.p.App.Servers.ScheduledPower(t.Context(), paneltest.Subject(w.root), srv, "start", ids.New(ids.Command),
			func(pgx.Tx) error { return nil }); problem.CodeOf(err) != apierrors.FeatureUnavailable {
			t.Errorf("%s: scheduled start: %v", name, err)
		}
		outdatedReason(t, name+": admin reinstall", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/reinstall"), nil))
		outdatedReason(t, name+": client reinstall", w.do(w.ownerSession, http.MethodPost, w.clientPath(srv, "/reinstall"), nil))
		outdatedReason(t, name+": startup change with reinstall", startup(map[string]any{}))
		outdatedReason(t, name+": startup change", startup(map[string]any{"reinstall": false}))
		w.exec(`UPDATE servers.servers SET provisioning = 'failed', provisioning_error_code = 'internal' WHERE id = $1`, srv)
		outdatedReason(t, name+": provisioning retry", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/reinstall"), nil))
		w.exec(`UPDATE servers.servers SET provisioning = 'ready', provisioning_error_code = NULL WHERE id = $1`, srv)
		if got := w.count(`SELECT count(*) FROM servers.commands`); got != n {
			t.Errorf("%s: %d commands were queued", name, got-n)
		}
		if got := w.gen(srv); got != gen {
			t.Errorf("%s: a refused startup change raised the generation to %d", name, got)
		}
		if got := w.count(`SELECT count(*) FROM servers.servers`); got != all {
			t.Errorf("%s: a refused create stored a server", name)
		}
		if _, err := w.d.Client().GetServer(t.Context(), &daemonv1.GetServerRequest{ServerId: srv}); paneltest.ErrorCode(err) != "feature_unavailable" ||
			!strings.Contains(err.Error(), "v1.13") || (def.Shell() || def.WritableInstaller()) && !strings.Contains(err.Error(), name) {
			t.Errorf("%s: GetServer: %v", name, err)
		}
		wantStatus(t, name+": stop", power("stop"), http.StatusAccepted, "")
		// The check looks at the new egg, not at the one the server leaves.
		other := paneltest.EggDefinition()
		other.Name = name + " replacement"
		okStatus(t, name+": back to an argv egg", startup(map[string]any{"egg_id": w.p.CreateEgg(w.root, other).ID}), http.StatusOK)
		if outdated() {
			t.Errorf("%s: node_outdated stays set", name)
		}
	}
}

// Node power goes through the same gate: one server whose egg the node cannot
// run refuses the start of all of them and is named; stopping still works.
//
// Task: TASK-0564 AC-03
func TestNodePowerRefusesAShellEggOnAnOlderNode(t *testing.T) {
	negotiateV113(t)
	w, owner, srv := powerWorld(t)
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	plain := paneltest.EggDefinition()
	plain.Name = "Before the update"
	egg := w.p.CreateEgg(w.root, plain).ID
	shell := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25567)), map[string]any{"owner_id": owner.ID, "egg": "egg_id", "egg_id": egg})
	w.wantQueued("before the update", w.admin, "stop", 3)
	if _, err := w.p.App.Eggs.Update(t.Context(), paneltest.Subject(w.root), egg, 1, shellEgg()); err != nil {
		t.Fatal(err)
	}
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	for _, action := range []string{"start", "restart"} {
		res := w.nodePower(w.admin, w.d.NodeID, map[string]any{"action": action})
		outdatedReason(t, action, res)
		if body := string(res.Body); !strings.Contains(body, shell) || strings.Contains(body, srv[0]) || strings.Contains(body, srv[1]) {
			t.Errorf("%s: the answer does not name just %s: %s", action, shell, body)
		}
		if n := w.commands(action); n != 0 {
			t.Errorf("%s: %d commands queued", action, n)
		}
	}
	w.wantQueued("stop", w.admin, "stop", 3)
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

// On a v1.13 node the same actions work, and a user's value is never judged
// as part of a startup line: argv mode refuses /bin/sh as an argument (D57),
// shell mode keeps it out of the line (D65).
//
// Task: TASK-0564 AC-03
func TestShellEggRunsOnACurrentNode(t *testing.T) {
	negotiateV113(t)
	w := newLW(t)
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	egg := w.p.CreateEgg(w.root, shellEgg()).ID
	argv := w.p.CreateEgg(w.root, writableEgg()).ID
	create := func(egg, value string) paneltest.Response {
		return w.createWith(nil, map[string]any{"owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg,
			"variables": []map[string]any{{"env_name": "HALVO_TEST_GREETING", "value": value}}})
	}
	wantPointer(t, create(argv, "/bin/sh"), "/variables")
	res := create(egg, "/bin/sh")
	wantStatus(t, "create", res, http.StatusCreated, "")
	srv := serverID(t, res)
	w.exec(`UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', install_state = 'succeeded' WHERE id = $1`, srv)
	wantStatus(t, "client value", w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, "/startup"),
		map[string]any{"variables": map[string]string{"HALVO_TEST_GREETING": "$(id); sh -c 'x'"}}), http.StatusOK, "")

	got, err := w.d.Client().GetServer(t.Context(), &daemonv1.GetServerRequest{ServerId: srv})
	if err != nil {
		t.Fatal(err)
	}
	spec := got.GetServer()
	if spec.GetStartupMode() != daemonv1.StartupMode_STARTUP_MODE_SHELL || !slices.Equal(spec.GetStartupArgv(), []string{shellLine}) ||
		spec.GetInstall().GetRootfs() != daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE || spec.GetEnvironment()["HALVO_TEST_GREETING"] != "$(id); sh -c 'x'" {
		t.Fatalf("spec: %v", spec)
	}
	var s struct {
		NodeOutdated bool `json:"node_outdated"`
	}
	if w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, ""), nil).JSON(t, &s); s.NodeOutdated {
		t.Error("a v1.13 node is outdated for a shell egg")
	}
	wantStatus(t, "start", w.do(w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]any{"action": "start"}), http.StatusAccepted, "")
	wantStatus(t, "reinstall", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/reinstall"), nil), http.StatusAccepted, "")
}

// Automatic placement passes over a node that cannot run the egg, and names
// the reason when there is no other node.
//
// Task: TASK-0564 AC-03
func TestDeploySkipsOutdatedNodesForShellEggs(t *testing.T) {
	negotiateV113(t)
	w := newDW(t)
	old := w.node("old", 65536, []string{"eu"}, "192.0.2.1", "25565-25569")
	current := w.node("current", 16384, []string{"eu"}, "192.0.2.2", "25565-25569")
	current.Contract = "v1.13"
	current.MustHello(t)
	eu := map[string]any{"tags": []string{"eu"}}
	body := deployBody("shell", 512, eu)
	body["egg"], body["egg_id"] = "egg_id", w.p.CreateEgg(w.root, shellEgg()).ID
	res := w.create(w.admin, body)
	wantStatus(t, "deploy a shell egg", res, http.StatusCreated, "")
	var c created
	if res.JSON(t, &c); c.NodeID != current.NodeID {
		t.Fatalf("deployed to %s, want %s", c.NodeID, current.NodeID)
	}
	if c := w.mustDeploy(w.admin, "plain", 512, eu); c.NodeID != old.NodeID {
		t.Fatalf("an argv egg went to %s, want %s", c.NodeID, old.NodeID)
	}
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1`, current.NodeID); err != nil {
		t.Fatal(err)
	}
	body["name"] = "shell-2"
	outdatedReason(t, "only an outdated node", w.create(w.admin, body))
}

// A server of a shell egg moves only to a node that can run it.
//
// Task: TASK-0564 AC-03
func TestShellEggKeepsOffAnOlderTransferTarget(t *testing.T) {
	negotiateV113(t)
	w := newTW(t)
	w.src.Contract = "v1.13"
	w.src.MustHello(t)
	e, err := w.p.App.Eggs.Load(t.Context(), w.p.Pool, w.str(`SELECT egg_id FROM servers.servers WHERE id = $1`, w.srv))
	if err != nil {
		t.Fatal(err)
	}
	def := e.Definition
	def.StartupMode, def.Startup[0].Argv = new(format.StartupModeShell), []string{shellLine}
	if _, err := w.p.App.Eggs.Update(t.Context(), paneltest.Subject(w.root), e.ID, e.Version, def); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "older target", w.start(w.srv, nil), http.StatusServiceUnavailable, "transfer_target_unavailable")
	if n := w.n(`SELECT count(*) FROM servers.transfers`); n != 0 {
		t.Fatalf("a refused start stored %d transfers", n)
	}
	w.dst.Contract = "v1.13"
	w.dst.MustHello(t)
	w.mustStart()
}

// The initial start of a server whose egg moved to shell mode is dropped when
// its node went back to an older daemon meanwhile. The job does not retry what only a node update
// can change.
//
// Task: TASK-0564 AC-03
func TestStartOnCompletionDropsAShellEgg(t *testing.T) {
	negotiateV113(t)
	f := newEggFixture(t)
	f.d.Contract = "v1.13"
	f.d.MustHello(t)
	res := f.newServer(map[string]any{"start_on_completion": true, "skip_install": true})
	wantStatus(t, "create with initial start", res, http.StatusCreated, "")
	var srv apiServer
	res.JSON(t, &srv)
	f.srv, f.create = srv.ID, srv.LastCommand.ID
	f.send(paneltest.Result(f.create, ""))
	job := checkCompletionStart(t, f, false, true)
	if _, err := f.p.App.Eggs.Update(t.Context(), paneltest.Subject(f.adminUser), f.eggID, 1, shellEgg()); err != nil {
		t.Fatal(err)
	}
	f.d.Contract = "v1.12"
	f.d.MustHello(t)
	// The update is a change of the server, which alone closes the job; keep the
	// state the job was made for, so the egg is what decides.
	if _, err := f.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET config_generation = $2 WHERE id = $1`, srv.ID, job.ConfigGeneration); err != nil {
		t.Fatal(err)
	}
	if err := f.p.App.Servers.StartOnCompletion(t.Context(), job); err != nil {
		t.Fatalf("the job retries: %v", err)
	}
	var n int
	if err := f.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM servers.commands WHERE id = $1`, job.StartID).Scan(&n); err != nil || n != 0 || !ids.Valid(ids.Command, job.StartID) {
		t.Fatalf("%d starts queued (%v)", n, err)
	}
}

// Two ways lead a server to another definition without an install: an update
// of its egg and a switch of its egg. Both are refused while the server's node
// is too old for the result, because the node could not read the new spec,
// which its backups, restores and resource updates need too. The answer names
// the server, and nothing changes.
//
// Task: TASK-0564 AC-03
// Task: TASK-0565 AC-01
func TestServersKeepOffShellEggsOnAnOlderNode(t *testing.T) {
	negotiateV113(t)
	w := newTW(t)
	egg := w.str(`SELECT egg_id FROM servers.servers WHERE id = $1`, w.srv)
	w.allocs(w.dst.NodeID, "25590")
	other := w.server(w.dst.NodeID, w.allocID(w.dst.NodeID, 25590))
	w.src.Contract = "v1.13"
	w.src.MustHello(t)
	state := func() string {
		return w.str(`SELECT string_agg(id || ' ' || egg_id || ' ' || generation, ',' ORDER BY id) || (SELECT version FROM eggs.eggs WHERE id = $1) FROM servers.servers`, egg)
	}
	refused := func(what string, res paneltest.Response, server string) {
		t.Helper()
		outdatedReason(t, what, res)
		if body := string(res.Body); !strings.Contains(body, server) || server == other && strings.Contains(body, w.srv) {
			t.Errorf("%s: the answer does not name just %s: %s", what, server, body)
		}
	}
	admin := func(method, path string, body map[string]any) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: method, Path: "/api/application" + path, Cookie: w.admin, Body: body})
	}
	for name, def := range currentNodeEggs() {
		target := w.p.CreateEgg(w.root, def).ID
		before := state()
		refused(name+": egg update", admin(http.MethodPut, "/eggs/"+egg, map[string]any{"expected_version": 1, "definition": def}), other)
		for _, reinstall := range []bool{false, true} {
			refused(name+": egg switch", admin(http.MethodPatch, "/servers/"+other+"/startup",
				map[string]any{"egg_id": target, "expected_generation": 1, "reinstall": reinstall}), other)
		}
		if after := state(); after != before {
			t.Fatalf("%s: a refused change left %s, want %s", name, after, before)
		}
	}
	// The server on the v1.13 node can switch, and an argv definition is
	// saved for every node.
	target := w.p.CreateEgg(w.root, shellEgg()).ID
	wantStatus(t, "switch on a v1.13 node", admin(http.MethodPatch, "/servers/"+w.srv+"/startup",
		map[string]any{"egg_id": target, "expected_generation": 1}), http.StatusOK, "")
	plain := paneltest.EggDefinition()
	plain.Name = "Still argv"
	wantStatus(t, "argv update", admin(http.MethodPut, "/eggs/"+egg, map[string]any{"expected_version": 1, "definition": plain}), http.StatusOK, "")
	// Once the other node speaks v1.13 the update goes through.
	w.dst.Contract = "v1.13"
	w.dst.MustHello(t)
	wantStatus(t, "shell update", admin(http.MethodPut, "/eggs/"+egg, map[string]any{"expected_version": 2, "definition": shellEgg()}), http.StatusOK, "")
}

// A transfer with start_on_completion does not start the server when its
// target went back to an older daemon after the transfer was admitted. The
// transfer itself ends as usual.
//
// Task: TASK-0564 AC-03
func TestTransferSkipsTheStartOfAShellEgg(t *testing.T) {
	negotiateV113(t)
	w := newTW(t)
	for _, d := range []*paneltest.Daemon{w.src, w.dst} {
		d.Contract = "v1.13"
		d.MustHello(t)
	}
	if _, err := w.p.App.Eggs.Update(t.Context(), paneltest.Subject(w.root), w.str(`SELECT egg_id FROM servers.servers WHERE id = $1`, w.srv), 1, shellEgg()); err != nil {
		t.Fatal(err)
	}
	starts := func() int {
		return w.n(`SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'start'`, w.srv)
	}
	res := w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}, "start_on_completion": true})
	wantStatus(t, "start", res, http.StatusAccepted, "")
	id := w.str(`SELECT id FROM servers.transfers WHERE server_id = $1`, w.srv)
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.dst.Contract = "v1.12"
	w.dst.MustHello(t)
	w.advance(id)
	w.wantState("committed", id, servers.TransferCommitted)
	if n := starts(); n != 0 {
		t.Fatalf("%d starts queued on a node that cannot run the egg", n)
	}
}
