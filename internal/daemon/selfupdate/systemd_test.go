//go:build halvo_systemd

package selfupdate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
	"github.com/halvo/halvo/internal/shared/tokens"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The halvo_systemd test (SPEC-0012 AC-05, D47(3)) runs the self-update in
// a privileged systemd container: real systemd-run, dpkg -i and systemctl
// restart, the copied updater of the running halvod (D34), a container that
// keeps running across the swap, a success and a rollback of a broken
// release. It never runs dpkg or systemd-run on the machine running go test.
// Without Docker it fails; it never skips (D47(3)).

const (
	systemdImage = "halvo/selfupdate-systemd:test"
	keepImage    = "ubuntu@sha256:562111b88caa79c71391c0c4d3c2114a7d5c35915c20561fd893cb1e07929e6b"
	e2eDir       = "/var/lib/halvo-e2e"
)

func docker(t *testing.T, ctx context.Context, stdin []byte, args ...string) string {
	t.Helper()
	out, err := dockerErr(ctx, stdin, args...)
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

func dockerErr(ctx context.Context, stdin []byte, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // fixed binary, arguments from this test
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// buildHalvod cross-compiles a halvo_e2e, halvo_testkeys halvod of version
// whose release key slot holds key (a build overlay; nothing is written into
// the source tree, SPEC-0012 D32).
func buildHalvod(t *testing.T, root, arch, version string, key *releasetest.Key, out string) {
	t.Helper()
	tmp := t.TempDir()
	zz := filepath.Join(tmp, "zz_testkeys.go")
	src := "//go:build halvo_testkeys\n\npackage release\n\nfunc init() { useTestBuildKeys(\"" + key.PublicKey().String() + "\") }\n"
	if err := os.WriteFile(zz, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(root, "internal/shared/release/zz_testkeys.go"): zz}})
	overlayPath := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"build", "-trimpath", "-tags", "halvo_e2e,halvo_testkeys", "-overlay", overlayPath,
		"-ldflags", "-X github.com/halvo/halvo/internal/shared/version.Version=" + version, "-o", out, "./cmd/halvod"}
	cmd := exec.CommandContext(t.Context(), "go", args...) //nolint:gosec // fixed binary, arguments from this test
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build halvod %s: %v\n%s", version, err, b)
	}
}

type node struct {
	t    *testing.T
	ctx  context.Context
	name string
}

func (n *node) exec(args ...string) string {
	n.t.Helper()
	return docker(n.t, n.ctx, nil, append([]string{"exec", n.name}, args...)...)
}

func (n *node) write(path string, data []byte, mode string) {
	n.t.Helper()
	docker(n.t, n.ctx, data, "exec", "-i", n.name, "sh", "-c", "umask 077 && cat > \"$1\" && chmod "+mode+" \"$1\"", "sh", path)
}

// submit drops an UpdateDaemon into the node's file link and waits for its
// result.
func (n *node) submit(version string) (*daemonv1.Command, *daemonv1.CommandResult) {
	n.t.Helper()
	c := n.send(version)
	return c, n.wait(c)
}

// send drops an UpdateDaemon into the node's file link.
func (n *node) send(version string) *daemonv1.Command {
	n.t.Helper()
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)),
		Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{RunId: ids.New(ids.UpdateRun), Version: version, Channel: daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE}}}
	data, _ := protojson.Marshal(c)
	n.write(e2eDir+"/inbox/.tmp", data, "0600")
	n.exec("mv", e2eDir+"/inbox/.tmp", e2eDir+"/inbox/"+c.GetCommandId()+".json")
	return c
}

// logged waits until the journal selected by args holds every text: the new
// halvod can report a result before the updater unit writes its last line.
func (n *node) logged(args []string, texts ...string) {
	n.t.Helper()
	n.until(fmt.Sprintf("%q in the journal %v", texts, args), 30*time.Second, func() bool {
		log := n.exec(append([]string{"journalctl", "--no-pager"}, args...)...)
		return !slices.ContainsFunc(texts, func(text string) bool { return !strings.Contains(log, text) })
	})
}

// until polls cond every second for at most limit.
func (n *node) until(what string, limit time.Duration, cond func() bool) {
	n.t.Helper()
	deadline := time.Now().Add(limit)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			n.t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-n.ctx.Done():
			n.t.Fatal(n.ctx.Err())
		case <-ticker.C:
		}
	}
}

// state is the node's update-state.json ("" if unreadable).
func (n *node) state() string {
	out, _ := dockerErr(n.ctx, nil, "exec", n.name, "cat", "/var/lib/halvod/"+StateName)
	return out
}

// running waits until systemd in the node is up.
func (n *node) running() {
	n.t.Helper()
	n.until("systemd", time.Minute, func() bool {
		out, _ := dockerErr(n.ctx, nil, "exec", n.name, "systemctl", "is-system-running", "--wait")
		s := strings.TrimSpace(out)
		return s == "running" || s == "degraded"
	})
}

// wait waits for the result of c.
func (n *node) wait(c *daemonv1.Command) *daemonv1.CommandResult {
	n.t.Helper()
	version := c.GetUpdateDaemon().GetVersion()
	deadline := time.Now().Add(4 * time.Minute)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		out, err := dockerErr(n.ctx, nil, "exec", n.name, "cat", e2eDir+"/outbox/"+c.GetCommandId()+".json")
		if err == nil {
			var r daemonv1.CommandResult
			if err = protojson.Unmarshal([]byte(out), &r); err != nil {
				n.t.Fatal(err, out)
			}
			return &r
		}
		if time.Now().After(deadline) {
			n.t.Fatalf("no result for %s; journal:\n%s", version, n.exec("journalctl", "--no-pager", "-n", "200"))
		}
		select {
		case <-n.ctx.Done():
			n.t.Fatal(n.ctx.Err())
		case <-ticker.C:
		}
	}
}

func (n *node) installed() string {
	n.t.Helper()
	return n.exec("dpkg-query", "-W", "-f=${Version}", "halvod")
}

// AC: SPEC-0012 AC-05
func TestSystemdSelfUpdate(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Minute)
	defer cancel()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal("halvo_systemd needs Docker (D47(3)); the docker CLI is missing")
	}
	arch := docker(t, ctx, nil, "version", "--format", "{{.Server.Arch}}")
	root := moduleRoot(t)
	key := releasetest.NewKey(t)
	bins := t.TempDir()
	for _, v := range []string{"1.0.0", "1.1.0", "1.4.0", "1.5.0", "1.6.0"} {
		buildHalvod(t, root, arch, v, key, filepath.Join(bins, "halvod-"+v))
	}
	buildHalvod(t, root, arch, "1.3.0", key, filepath.Join(bins, "halvod-1.3.0-real"))
	for name, script := range map[string]string{
		// 1.2.0 is a broken release: its halvod cannot even start.
		"halvod-1.2.0": "#!/bin/sh\necho broken release >&2\nexit 1\n",
		// 1.3.0 reconnects and then crashes every 8 s (review M3).
		"halvod-1.3.0": "#!/bin/sh\nif [ \"$1\" = e2e-update-node ]; then shift; exec /opt/halvo-test/halvod-1.3.0-real e2e-update-node --exit-after 8s \"$@\"; fi\nexec /opt/halvo-test/halvod-1.3.0-real \"$@\"\n",
	} {
		if err := os.WriteFile(filepath.Join(bins, name), []byte(script), 0o755); err != nil { //nolint:gosec // a test executable
			t.Fatal(err)
		}
	}
	versions := []string{"1.0.0", "1.1.0", "1.2.0", "1.3.0", "1.4.0", "1.5.0", "1.6.0"}
	docker(t, ctx, nil, "build", "--quiet", "--tag", systemdImage, filepath.Join(root, "internal/daemon/selfupdate/testdata/systemd"))
	suffix := strings.ToLower(ids.New(ids.UpdateRun)[4:16])
	n := &node{t: t, ctx: ctx, name: "halvo-selfupdate-" + suffix}
	docker(t, ctx, nil, "run", "--detach", "--privileged", "--cgroupns=private", "--tmpfs", "/run", "--tmpfs", "/run/lock",
		"--volume", "/var/run/docker.sock:/run/docker.sock", "--label", "halvo.selfupdate-test=1", "--name", n.name, systemdImage)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := dockerErr(context.Background(), nil, "exec", n.name, "journalctl", "--no-pager", "-n", "300")
			t.Log(out)
		}
		_, _ = dockerErr(context.Background(), nil, "rm", "--force", n.name)
	})
	// systemd is up ("degraded" is fine for a container).
	n.running()
	n.exec("mkdir", "-p", "/opt/halvo-test", "/srv/release")
	docker(t, ctx, nil, "cp", filepath.Join(bins, "halvod-1.3.0-real"), n.name+":/opt/halvo-test/halvod-1.3.0-real")
	// A package whose preinst holds the dpkg lock for 25 s (review M4).
	n.exec("install", "-d", "-m", "0755", "/tmp/sleeper", "/tmp/sleeper/DEBIAN")
	n.write("/tmp/sleeper/DEBIAN/control", fmt.Appendf(nil, "Package: halvo-sleeper\nVersion: 1.0\nArchitecture: all\nMaintainer: Halvo test <test@halvo.invalid>\nDescription: holds the dpkg lock\n"), "0644")
	n.write("/tmp/sleeper/DEBIAN/preinst", []byte("#!/bin/sh\ntouch /opt/halvo-test/sleeper-running\nsleep 25\n"), "0755")
	n.exec("dpkg-deb", "--root-owner-group", "--build", "/tmp/sleeper", "/opt/halvo-test/halvo-sleeper.deb")
	for _, v := range versions {
		docker(t, ctx, nil, "cp", filepath.Join(bins, "halvod-"+v), n.name+":/opt/halvo-test/halvod-"+v)
		pkg := "/tmp/pkg-" + v
		n.exec("install", "-d", "-m", "0755", pkg, pkg+"/DEBIAN", pkg+"/usr", pkg+"/usr/bin")
		n.exec("install", "-m", "0755", "/opt/halvo-test/halvod-"+v, pkg+"/usr/bin/halvod")
		n.write(pkg+"/DEBIAN/control", fmt.Appendf(nil, "Package: halvod\nVersion: %s\nArchitecture: %s\nMaintainer: Halvo test <test@halvo.invalid>\nDescription: Halvo daemon (self-update test)\n", v, arch), "0644")
		n.exec("dpkg-deb", "--root-owner-group", "--build", pkg, "/tmp/halvod_"+v+"_"+arch+".deb")
	}
	// The signed release tree (D1, D2) over the packages built in the node.
	tree := t.TempDir()
	manifests := map[string][]byte{}
	for _, v := range versions {
		name := "halvod_" + v + "_" + arch + ".deb"
		local := filepath.Join(tree, name)
		docker(t, ctx, nil, "cp", n.name+":/tmp/"+name, local)
		deb, err := os.ReadFile(local) //nolint:gosec // the test's own file
		if err != nil {
			t.Fatal(err)
		}
		m := releasetest.PackageManifest(release.PackageDaemon, v, release.ChannelStable, deb)
		m.Artifacts[0].Name, m.Artifacts[0].Arch, m.Artifacts[0].URL = name, arch, "v"+v+"/"+name
		data := releasetest.Marshal(m)
		manifests[v] = data
		dir := filepath.Join(tree, "halvo/releases", v)
		for p, b := range map[string][]byte{"manifest.json": data, "manifest.json.sigs": key.Sign(data), "v" + v + "/" + name: deb} {
			if err = os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil { //nolint:gosec // served test tree
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, p), b, 0o644); err != nil { //nolint:gosec // served test tree
				t.Fatal(err)
			}
		}
		if err = os.Remove(local); err != nil {
			t.Fatal(err)
		}
	}
	idx := releasetest.Marshal(releasetest.Index(release.ChannelStable, "1.6.0", time.Now().Add(-time.Hour), 7*24*time.Hour, manifests))
	if err := os.MkdirAll(filepath.Join(tree, "halvo/channels"), 0o755); err != nil { //nolint:gosec // served test tree
		t.Fatal(err)
	}
	for p, b := range map[string][]byte{"stable.json": idx, "stable.json.sigs": key.Sign(idx)} {
		if err := os.WriteFile(filepath.Join(tree, "halvo/channels", p), b, 0o644); err != nil { //nolint:gosec // served test tree
			t.Fatal(err)
		}
	}
	docker(t, ctx, nil, "cp", tree+"/.", n.name+":/srv/release")
	// The node identity doctor --quick checks.
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	signing, _, _ := ed25519.GenerateKey(rand.Reader)
	state, _ := json.Marshal(enroll.State{NodeID: ids.New(ids.Node), Epoch: 1, Panel: "https://panel.test", PanelOrigin: "https://panel.test",
		SigningKeys: tokens.KeySet{"k1": signing}, NodePublicKey: pub})
	n.exec("install", "-d", "-m", "0700", "/var/lib/halvod")
	n.write("/var/lib/halvod/node.json", state, "0600")
	n.write("/var/lib/halvod/node.key", priv, "0600")
	n.write("/etc/systemd/system/halvo-release.service", []byte("[Service]\nExecStart=/opt/halvo-test/halvod-1.0.0 e2e-file-server --dir /srv/release --listen 127.0.0.1:7800\n\n[Install]\nWantedBy=multi-user.target\n"), "0644")
	n.write("/etc/systemd/system/halvod.service", []byte("[Unit]\nStartLimitIntervalSec=0\n\n[Service]\n"+
		"Environment=HALVO_UPDATE_TEST_ORIGINS=http://127.0.0.1:7800\nEnvironment=HALVO_UPDATE_CHECK_TIMEOUT=20s\nRestart=always\nRestartSec=1\n"+
		"ExecStart=/usr/bin/halvod e2e-update-node --state-dir /var/lib/halvod --update-dir /var/lib/halvod --release-url http://127.0.0.1:7800/halvo --e2e-dir "+e2eDir+"\n\n[Install]\nWantedBy=multi-user.target\n"), "0644")
	n.exec("systemctl", "daemon-reload")
	n.exec("dpkg", "-i", "/tmp/halvod_1.0.0_"+arch+".deb")
	n.exec("systemctl", "enable", "--now", "halvo-release.service", "halvod.service")

	// A container on the node's Docker that must keep running.
	// Found by its name: the output of a run that first pulls the image is more
	// than the container ID.
	keep := n.name + "-keep"
	docker(t, ctx, nil, "run", "--detach", "--label", "halvo.selfupdate-test=1", "--name", keep, keepImage, "sleep", "infinity")
	t.Cleanup(func() { _, _ = dockerErr(context.Background(), nil, "rm", "--force", keep) })
	started := docker(t, ctx, nil, "inspect", "--format", "{{.State.StartedAt}} {{.State.Running}}", keep)

	// 1.0.0 → 1.1.0 succeeds.
	c, res := n.submit("1.1.0")
	o := res.GetUpdateDaemon()
	if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || o.GetPhaseReached() != daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED || o.GetToVersion() != "1.1.0" || o.GetFromVersion() != "1.0.0" {
		t.Fatalf("update to 1.1.0: %v", res)
	}
	if v := n.installed(); v != "1.1.0" {
		t.Fatalf("installed %s", v)
	}
	if out := n.exec("/usr/bin/halvod", "version", "--json"); !strings.Contains(out, `"version":"1.1.0"`) || !strings.Contains(out, key.KeyIDString()) || !strings.Contains(out, `"test_keys":true`) {
		t.Fatalf("version --json %s", out)
	}
	if out := n.exec("systemctl", "is-active", "halvod.service"); out != "active" {
		t.Fatalf("halvod %s", out)
	}
	unit := UpdaterUnit + c.GetUpdateDaemon().GetRunId()
	n.logged([]string{"-u", unit + ".service"}, "daemon update succeeded")
	if samples := n.exec("cat", e2eDir+"/samples.jsonl"); !strings.Contains(samples, c.GetUpdateDaemon().GetRunId()) {
		t.Fatalf("no UpdateStatus samples: %s", samples)
	}
	if now := docker(t, ctx, nil, "inspect", "--format", "{{.State.StartedAt}} {{.State.Running}}", keep); now != started {
		t.Fatalf("the container was restarted by the swap: %s → %s", started, now)
	}

	// 1.1.0 → 1.2.0 (broken): the copied 1.1.0 updater rolls back (D34).
	c, res = n.submit("1.2.0")
	o = res.GetUpdateDaemon()
	if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || o.GetPhaseReached() != daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK ||
		o.GetFailedPhase() != daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING || o.GetToVersion() != "1.1.0" || o.GetFromVersion() != "1.1.0" {
		t.Fatalf("broken update: %v", res)
	}
	if v := n.installed(); v != "1.1.0" {
		t.Fatalf("installed after the rollback %s", v)
	}
	if out := n.exec("systemctl", "is-active", "halvod.service"); out != "active" {
		t.Fatalf("halvod after the rollback %s", out)
	}
	n.logged([]string{"-u", UpdaterUnit + c.GetUpdateDaemon().GetRunId() + ".service"}, "daemon update rolled back")
	if now := docker(t, ctx, nil, "inspect", "--format", "{{.State.StartedAt}} {{.State.Running}}", keep); now != started {
		t.Fatalf("the container was restarted by the rollback: %s → %s", started, now)
	}
	rolledBack := func(res *daemonv1.CommandResult, installed, detail string) {
		t.Helper()
		o := res.GetUpdateDaemon()
		if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || o.GetPhaseReached() != daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK ||
			o.GetFailedPhase() != daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING || o.GetToVersion() != installed || !strings.Contains(o.GetDetail(), detail) {
			t.Fatalf("result %v", res)
		}
		if v := n.installed(); v != installed {
			t.Fatalf("installed %s", v)
		}
		n.until("halvod active", time.Minute, func() bool {
			out, _ := dockerErr(ctx, nil, "exec", n.name, "systemctl", "is-active", "halvod.service")
			return strings.TrimSpace(out) == "active"
		})
	}
	succeeded := func(res *daemonv1.CommandResult, version string) {
		t.Helper()
		if o := res.GetUpdateDaemon(); res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || o.GetPhaseReached() != daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED || o.GetToVersion() != version {
			t.Fatalf("result %v", res)
		}
		if v := n.installed(); v != version {
			t.Fatalf("installed %s", v)
		}
	}

	// Review M3: 1.3.0 reconnects, then crash-loops: rolled back.
	_, res = n.submit("1.3.0")
	rolledBack(res, "1.1.0", "after its reconnect")

	// Review M2: the node loses power while 1.4.0 is being judged; the
	// resume unit judges it again after the boot.
	c = n.send("1.4.0")
	run := c.GetUpdateDaemon().GetRunId()
	n.until("the CHECKING phase", 3*time.Minute, func() bool {
		st := n.state()
		return strings.Contains(st, run) && strings.Contains(st, `"phase":"UPDATE_PHASE_CHECKING"`)
	})
	// A power loss: SIGKILL to the node's init, no orderly shutdown (an
	// orderly one would SIGTERM the updater, which then rolls back, M1).
	docker(t, ctx, nil, "kill", "--signal", "KILL", n.name)
	docker(t, ctx, nil, "start", n.name)
	n.running()
	res = n.wait(c)
	succeeded(res, "1.4.0")
	if st := n.state(); !strings.Contains(st, `"resumes":1`) {
		t.Fatalf("state after the reboot %s", st)
	}
	n.logged([]string{"-b", "-u", ResumeUnit}, "daemon update resumed", "daemon update succeeded")
	if out, err := dockerErr(ctx, nil, "exec", n.name, "test", "-e", "/etc/systemd/system/"+ResumeUnit); err == nil {
		t.Fatalf("the resume unit stayed after the result: %s", out)
	}

	// Review M4: another dpkg holds the lock while 1.5.0 is installed; the
	// updater waits and installs.
	docker(t, ctx, nil, "exec", "--detach", n.name, "dpkg", "-i", "/opt/halvo-test/halvo-sleeper.deb")
	n.until("the sleeper holding the dpkg lock", time.Minute, func() bool {
		_, err := dockerErr(ctx, nil, "exec", n.name, "test", "-e", "/opt/halvo-test/sleeper-running")
		return err == nil
	})
	c, res = n.submit("1.5.0")
	succeeded(res, "1.5.0")
	n.logged([]string{"-u", UpdaterUnit + c.GetUpdateDaemon().GetRunId() + ".service"}, "dpkg is locked by another process")

	// Review M1: the updater unit is stopped (SIGTERM) while it judges
	// 1.6.0; the rollback still runs to its end.
	c = n.send("1.6.0")
	run = c.GetUpdateDaemon().GetRunId()
	n.until("the CHECKING phase", 3*time.Minute, func() bool {
		st := n.state()
		return strings.Contains(st, run) && strings.Contains(st, `"phase":"UPDATE_PHASE_CHECKING"`)
	})
	n.exec("systemctl", "stop", UpdaterUnit+run+".service")
	res = n.wait(c)
	rolledBack(res, "1.5.0", "interrupted")
	if now := docker(t, ctx, nil, "inspect", "--format", "{{.State.StartedAt}} {{.State.Running}}", keep); now != started {
		t.Fatalf("the container was restarted: %s → %s", started, now)
	}

	// A downgrade is refused by the node.
	_, res = n.submit("1.0.0")
	if res.GetErrorCode() != "validation_failed" || n.installed() != "1.5.0" {
		t.Fatalf("downgrade: %v", res)
	}

	// Review H1, SPEC-0012 D53: on a host with a panel, uninstall --purge
	// refuses and the panel's master key in its own state root stays. (Only the
	// refusal runs here: a real purge would remove Halvo containers of the
	// shared Docker host.)
	n.exec("install", "-d", "-m", "0700", "/var/lib/halvo/panel")
	n.write("/var/lib/halvo/panel/master.key", []byte("master key"), "0600")
	out, err := dockerErr(ctx, []byte("purge\n"), "exec", "-i", n.name, "/usr/bin/halvod", "uninstall", "--purge")
	if err == nil || !strings.Contains(out, "panel is installed") {
		t.Fatalf("purge with a panel: %v\n%s", err, out)
	}
	if key := n.exec("cat", "/var/lib/halvo/panel/master.key"); key != "master key" || n.installed() != "1.5.0" {
		t.Fatalf("after the refused purge: key %q, installed %s", key, n.installed())
	}
	if out := n.exec("systemctl", "is-active", "halvod.service"); out != "active" {
		t.Fatalf("halvod after the refused purge %s", out)
	}
}
