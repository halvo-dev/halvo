//go:build !halvo_e2e

package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/selfupdate"
)

type recordSystem struct {
	calls []string
	// fail maps a call prefix to its error.
	fail map[string]error
}

type exitStatus int

func (e exitStatus) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

func (r *recordSystem) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	r.calls = append(r.calls, call)
	for prefix, err := range r.fail {
		if strings.HasPrefix(call, prefix) {
			return nil, err
		}
	}
	if strings.HasPrefix(call, "systemctl is-active") {
		return nil, exitStatus(3) // stopped
	}
	if strings.HasPrefix(call, "dpkg-query") {
		return nil, exitStatus(1) // no panel package
	}
	return nil, nil
}

type fakeContainers struct {
	removed   []string
	removeErr error
	listErr   error
	log       *[]string
}

func (f *fakeContainers) List(context.Context) ([]runtime.Container, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return []runtime.Container{{ID: "c1", ServerID: "srv_a"}, {ID: "c2", ServerID: "srv_b"}}, nil
}
func (f *fakeContainers) ListTasks(context.Context) ([]runtime.TaskState, error) {
	return []runtime.TaskState{{ID: "t1", Name: "halvo-install-x"}}, nil
}
func (f *fakeContainers) Kill(context.Context, string) error { return nil }
func (f *fakeContainers) Remove(_ context.Context, id string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removed = append(f.removed, id)
	if f.log != nil {
		*f.log = append(*f.log, "remove "+id)
	}
	return nil
}

// purgeHost is a node whose directories live in a temp dir: the state dir
// holds the daemon's own files and one foreign file.
func purgeHost(t *testing.T) (config.Config, string) {
	t.Helper()
	base := t.TempDir()
	dirs := map[string]string{}
	for _, d := range []string{"state", "servers", "backups", "logs", "volumes", "upd", "staging"} {
		dirs[d] = filepath.Join(base, d)
		if err := os.Mkdir(dirs[d], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"node.json", "node.key", "daemon.db", HostKeyName, "foreign.txt"} {
		if err := os.WriteFile(filepath.Join(dirs["state"], f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dirs["state"], "migration"), 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse([]string{"uninstall", "--purge", "--state-dir", dirs["state"], "--servers-dir", dirs["servers"], "--backups-dir", dirs["backups"],
		"--install-log-dir", dirs["logs"], "--volume-dir", dirs["volumes"], "--update-dir", dirs["upd"], "--mount-staging-dir", dirs["staging"]})
	if err != nil {
		t.Fatal(err)
	}
	return c, base
}

func noPanel(context.Context) (bool, string) { return false, "" }

// SPEC-0012 D23, D45(2): uninstall keeps every server's data unless --purge
// is confirmed by typing "purge".
func TestUninstallKeepsData(t *testing.T) {
	sys := &recordSystem{}
	var out bytes.Buffer
	c, err := config.Parse([]string{"uninstall"})
	if err != nil {
		t.Fatal(err)
	}
	if code := Uninstall(t.Context(), UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader(""), Out: &out, System: sys}); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !slices.Equal(sys.calls, []string{"systemctl disable --now halvod.service", "dpkg --remove halvod"}) {
		t.Fatalf("calls %q", sys.calls)
	}
	if !strings.Contains(out.String(), "/var/lib/halvod/servers") || !strings.Contains(out.String(), "kept") {
		t.Fatalf("output %s", out.String())
	}
}

// Review H1, H2: --purge deletes only daemon-owned paths, after the
// containers are gone, and lists exactly what it deletes.
func TestUninstallPurgeDeletesOnlyDaemonPaths(t *testing.T) {
	c, base := purgeHost(t)
	for _, typed := range []string{"", "yes\n", "PURGE\n", "purge all\n"} {
		sys := &recordSystem{}
		var out bytes.Buffer
		if code := Uninstall(t.Context(), UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader(typed), Out: &out, System: sys, Containers: &fakeContainers{}, PanelInstalled: noPanel, EnvFile: filepath.Join(base, "halvod.env")}); code != 1 || len(sys.calls) != 0 {
			t.Fatalf("%q: exit %d, calls %q", typed, code, sys.calls)
		}
	}
	env := filepath.Join(base, "halvod.env")
	if err := os.WriteFile(env, []byte("X=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// SPEC-0012 D52, review L3: node.sh's certificate directory (with the
	// private key) goes too.
	tlsDir := filepath.Join(base, "halvod-tls")
	if err := os.Mkdir(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var order []string
	sys := &recordSystem{}
	containers := &fakeContainers{log: &order}
	var out bytes.Buffer
	o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: containers, PanelInstalled: noPanel, EnvFile: env, TLSDir: tlsDir}
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !slices.Equal(containers.removed, []string{"c1", "c2", "t1"}) {
		t.Fatalf("removed %v", containers.removed)
	}
	var rms []string
	for _, call := range sys.calls {
		if strings.HasPrefix(call, "rm ") {
			rms = append(rms, strings.TrimPrefix(call, "rm -rf --one-file-system -- "))
		}
	}
	state := c.StateDir
	want := []string{c.ServersDir, c.BackupsDir, c.InstallLogDir, c.VolumeDir, c.UpdateDir,
		filepath.Join(state, "node.json"), filepath.Join(state, "node.key"), filepath.Join(state, "daemon.db"), filepath.Join(state, HostKeyName), filepath.Join(state, "migration"), env, tlsDir}
	if !slices.Equal(rms, want) {
		t.Fatalf("deleted %q\nwant %q", rms, want)
	}
	for _, call := range sys.calls {
		if strings.Contains(call, "foreign.txt") || call == "rm -rf --one-file-system -- "+state || strings.Contains(call, c.MountStagingDir) {
			t.Fatalf("purge touches a path that is not the daemon's: %q", call)
		}
	}
	// Every listed path is printed before the prompt.
	for _, p := range want {
		if !strings.Contains(out.String(), "    "+p+"\n") {
			t.Fatalf("%s not listed:\n%s", p, out.String())
		}
	}
	// The containers go before the package and the data.
	first := slices.IndexFunc(sys.calls, func(c string) bool { return strings.HasPrefix(c, "dpkg --purge") || strings.HasPrefix(c, "rm ") })
	if len(order) != 3 || first < 0 || !slices.Equal(sys.calls[:2], []string{"systemctl disable --now halvod.service", "systemctl is-active --quiet halvod.service"}) {
		t.Fatalf("calls %q, removals %v", sys.calls, order)
	}
	// The state directory and then the env file's directory go once empty.
	if tail := sys.calls[len(sys.calls)-2:]; !slices.Equal(tail, []string{"rmdir --ignore-fail-on-non-empty -- " + state, "rmdir --ignore-fail-on-non-empty -- " + base}) {
		t.Fatalf("last calls %q", tail)
	}
}

// SPEC-0012 D53: with the default layout every daemon directory lies in the
// state root, which is also the update directory; --purge deletes the
// directories below it and its own entries, then removes the root only if
// nothing else is left in it.
func TestUninstallPurgeDefaultLayout(t *testing.T) {
	state := filepath.Join(t.TempDir(), "halvod")
	c, err := config.Parse([]string{"uninstall", "--purge", "--state-dir", state, "--update-dir", state, "--servers-dir", state + "/servers",
		"--backups-dir", state + "/backups", "--install-log-dir", state + "/install-logs", "--volume-dir", state + "/volumes", "--mount-staging-dir", state + "-staging"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"servers", "backups", "install-logs", "staging", "cache", "etc", "machine-id", "acme"} {
		if err = os.MkdirAll(filepath.Join(state, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"node.json", "node.key", "daemon.db", "update-state.json", "update-index-state.json", "halvod.pid"} {
		if err = os.WriteFile(filepath.Join(state, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sys := &recordSystem{}
	var out bytes.Buffer
	o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: &fakeContainers{}, PanelInstalled: noPanel,
		EnvFile: filepath.Join(state, "missing.env"), TLSDir: filepath.Join(state, "missing-tls")}
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	var rms []string
	for _, call := range sys.calls {
		if strings.HasPrefix(call, "rm ") {
			rms = append(rms, strings.TrimPrefix(call, "rm -rf --one-file-system -- "))
		}
	}
	want := []string{state + "/servers", state + "/backups", state + "/install-logs"}
	for _, name := range []string{"node.json", "node.key", "daemon.db", "etc", "machine-id", "halvod.pid", "acme", "update-state.json", "update-index-state.json", "staging", "cache"} {
		want = append(want, filepath.Join(state, name))
	}
	if !slices.Equal(rms, want) {
		t.Fatalf("deleted %q\nwant %q", rms, want)
	}
	if last := sys.calls[len(sys.calls)-1]; last != "rmdir --ignore-fail-on-non-empty -- "+state {
		t.Fatalf("last call %q", last)
	}
	// Only the update directory may be the state root.
	c.ServersDir = state
	if _, err = purgeTargets(c, o.EnvFile, o.TLSDir, o.InstallLog); err == nil || !strings.Contains(err.Error(), "is or contains the state directory") {
		t.Fatalf("a servers directory that is the state root: %v", err)
	}
	// The panel's state root marks a panel even when --state-dir is halvod's.
	if !slices.Contains(panelMarkers, "/var/lib/halvo/panel") {
		t.Fatalf("panel markers %q", panelMarkers)
	}
}

// Review H1: on a host with a panel, --purge refuses before anything and the
// panel's master key under the shared state directory stays.
func TestUninstallPurgeRefusesWithAPanel(t *testing.T) {
	c, _ := purgeHost(t)
	key := filepath.Join(c.StateDir, "panel", "master.key")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("master"), 0o600); err != nil {
		t.Fatal(err)
	}
	sys := &recordSystem{}
	var out bytes.Buffer
	if code := Uninstall(t.Context(), UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: &fakeContainers{}}); code != 1 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	for _, call := range sys.calls {
		if !strings.HasPrefix(call, "dpkg-query") {
			t.Fatalf("a refused purge ran %q", call)
		}
	}
	if !strings.Contains(out.String(), "panel is installed") {
		t.Fatalf("output %s", out.String())
	}
	if data, err := os.ReadFile(key); err != nil || string(data) != "master" { //nolint:gosec // the test's own file
		t.Fatalf("master key %q %v", data, err)
	}
	// Without the package, the binary, the env file or the panel state
	// there is no panel; the package alone is one.
	savedMarkers := panelMarkers
	t.Cleanup(func() { panelMarkers = savedMarkers })
	panelMarkers = []string{filepath.Join(t.TempDir(), "halvo")}
	ok, why := panelInstalled(t.Context(), &recordSystem{fail: map[string]error{}}, t.TempDir())
	if ok {
		t.Fatalf("no panel reported as %s", why)
	}
	pkg := &pkgSystem{}
	if ok, why = panelInstalled(t.Context(), pkg, t.TempDir()); !ok || why != "package halvo" {
		t.Fatalf("panel package: %v %s", ok, why)
	}
}

type pkgSystem struct{}

func (pkgSystem) Run(context.Context, string, ...string) ([]byte, error) { return []byte("ii "), nil }

// Review H2: without Docker, or when a container cannot be removed, --purge
// deletes nothing.
func TestUninstallPurgeNeedsDocker(t *testing.T) {
	c, _ := purgeHost(t)
	for name, o := range map[string]UninstallOptions{
		"unreachable":  {ContainersErr: errors.New("no socket")},
		"list fails":   {Containers: &fakeContainers{listErr: errors.New("boom")}},
		"remove fails": {Containers: &fakeContainers{removeErr: errors.New("busy")}},
	} {
		sys := &recordSystem{}
		var out bytes.Buffer
		o.Config, o.In, o.Out, o.System, o.PanelInstalled, o.CgroupRoot = c, strings.NewReader("purge\n"), &out, sys, noPanel, t.TempDir()
		if code := Uninstall(t.Context(), o); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		for _, call := range sys.calls {
			if strings.HasPrefix(call, "rm ") || strings.HasPrefix(call, "dpkg --purge") {
				t.Fatalf("%s: deleted data: %q", name, sys.calls)
			}
		}
	}
	// The daemon still running aborts too.
	running := &runningSystem{}
	var out bytes.Buffer
	if code := Uninstall(t.Context(), UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: running, Containers: &fakeContainers{}, PanelInstalled: noPanel}); code != 1 {
		t.Fatalf("running daemon: exit %d", code)
	}
}

type runningSystem struct{ recordSystem }

func (r *runningSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "systemctl" && args[0] == "is-active" {
		return nil, nil
	}
	if name == "rm" || name == "dpkg" {
		return nil, errors.New("must not run")
	}
	return r.recordSystem.Run(ctx, name, args...)
}

// Review H2: UninstallHost builds its Docker client through the valid
// policy and hands it to the purge; an unreachable Docker refuses.
func TestUninstallHostUsesDocker(t *testing.T) {
	saved := openUninstallRuntime
	t.Cleanup(func() { openUninstallRuntime = saved })
	c, _ := purgeHost(t)
	opened := false
	openUninstallRuntime = func(context.Context, config.Config) (Containers, func(), error) {
		opened = true
		return nil, nil, errors.New("docker down")
	}
	var out bytes.Buffer
	if code := UninstallHost(t.Context(), c, strings.NewReader("purge\n"), &out); code != 1 || !opened || !strings.Contains(out.String(), "docker down") {
		t.Fatalf("exit %d, opened %v: %s", code, opened, out.String())
	}
	if _, err := doctorPolicy(); err != nil {
		t.Fatalf("policy: %v", err)
	}
}

// SPEC-0012 D32, D45(2): halvod version --json reports the contract and the
// built-in key IDs (slot 1: Jonas's production key CDE318EA2269FB9C, slot 2
// empty, TASK-0334) without a leading v.
// Task: TASK-0334 AC-01
func TestVersionJSON(t *testing.T) {
	var out bytes.Buffer
	if err := PrintVersion(&out, true); err != nil {
		t.Fatal(err)
	}
	var v VersionInfo
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Product != "halvo" || v.Binary != "halvod" || v.ContractVersion != "v1.13" || !slices.Equal(v.ReleaseKeyIDs, []string{"CDE318EA2269FB9C"}) || v.TestKeys || strings.HasPrefix(v.Version, "v") {
		t.Fatalf("version %+v", v)
	}
	if !strings.Contains(out.String(), `"release_key_ids":["CDE318EA2269FB9C"]`) {
		t.Fatalf("json %s", out.String())
	}
	out.Reset()
	if err := PrintVersion(&out, false); err != nil || !strings.HasPrefix(out.String(), "halvod ") {
		t.Fatalf("text %q %v", out.String(), err)
	}
}

// D15: release builds refuse the test-origin override and plain http.
func TestReleaseFetcher(t *testing.T) {
	if _, err := releaseFetcher("http://releases.example"); err == nil {
		t.Fatal("plain http accepted")
	}
	f, err := releaseFetcher("https://releases.example/halvo")
	if err != nil || f.Base != "https://releases.example/halvo" {
		t.Fatalf("fetcher %v %v", f, err)
	}
	t.Setenv(TestOriginsEnv, "http://127.0.0.1:9")
	if _, err = releaseFetcher("https://releases.example"); err == nil {
		t.Fatal("the test-origin override exists in a release build")
	}
	if checkTimeout() != selfupdate.CheckTimeout {
		t.Fatal("check timeout")
	}
}
