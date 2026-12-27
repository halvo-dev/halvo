//go:build linux && halvo_root

package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// shellImage is a busybox image whose entrypoint evaluates STARTUP, as the
// images of the egg repositories do, with shellprobe in it.
const shellImage = "halvo/test-shell:task-0555"

const shellDockerfile = `FROM halvo/test-installer:m2
COPY shellprobe /usr/local/bin/shellprobe
ENTRYPOINT ["/bin/ash", "-c", "exec /bin/ash -c \"$STARTUP\""]
`

// allow makes images the trusted set of the node, next to the test images.
func (n *eggNode) allow(images ...string) {
	n.t.Helper()
	policy, err := runtime.NewPolicy(append([]string{"halvo/test-server:m1", "halvo/test-installer:m2"}, images...), nil)
	if err != nil {
		n.t.Fatal(err)
	}
	n.r.config.Policy, n.o.Policy = policy, policy
	gapRestartManager(n.t, n)
}

// buildShellImage builds shellImage, allows it and returns the path of
// shellprobe on the host.
func (n *eggNode) buildShellImage(more ...string) string {
	n.t.Helper()
	dir := n.t.TempDir()
	probe := filepath.Join(dir, "shellprobe")
	build := exec.CommandContext(n.t.Context(), "go", "build", "-o", probe, "./testdata/shellprobe") //nolint:gosec // test: the package's own probe
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		n.t.Fatalf("probe build: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(shellDockerfile), 0o600); err != nil {
		n.t.Fatal(err)
	}
	if err := buildTagged(n.t.Context(), n.r.client, dir, shellImage, []string{"Dockerfile", "shellprobe"}); err != nil {
		n.t.Fatal(err)
	}
	n.allow(append(more, shellImage)...)
	return probe
}

// pull fetches public images by their digests, at the same time.
func (n *eggNode) pull(images ...string) {
	n.t.Helper()
	ctx, cancel := context.WithTimeout(n.t.Context(), 8*time.Minute)
	defer cancel()
	errs := make([]error, len(images))
	var wg sync.WaitGroup
	for i, image := range images {
		wg.Go(func() {
			if _, err := n.r.client.ImageInspect(ctx, image); err == nil {
				return
			}
			res, err := n.r.client.ImagePull(ctx, image, client.ImagePullOptions{})
			if err == nil {
				_, err = io.Copy(io.Discard, res)
				_ = res.Close()
			}
			if err == nil {
				_, err = n.r.client.ImageInspect(ctx, image)
			}
			if err != nil {
				errs[i] = fmt.Errorf("pull %s: %w", image, err)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		n.t.Fatal(err)
	}
}

// collect sends a line and returns every output line after it until one starts
// with end.
func (n *eggNode) collect(id, line, end string, timeout time.Duration) []string {
	n.t.Helper()
	p, ok := n.m.Pipeline(id)
	if !ok {
		n.t.Fatal("no pipeline")
	}
	_, _, queue, unsubscribe := p.Subscribe()
	defer unsubscribe()
	if err := n.m.Input(n.t.Context(), id, line); err != nil {
		n.t.Fatal(err)
	}
	deadline := time.After(timeout)
	var got []string
	for {
		select {
		case msg := <-queue:
			out, ok := msg.(ws.ServerOutput)
			if !ok {
				continue
			}
			for _, l := range out.Lines {
				if strings.HasPrefix(l, end) {
					return append(got, l)
				}
				got = append(got, l)
			}
		case <-deadline:
			n.t.Fatalf("no %q after %q in %v:\n%s", end, line, timeout, strings.Join(got, "\n"))
		}
	}
}

func (n *eggNode) inspect(id string) container.InspectResponse {
	n.t.Helper()
	insp, err := n.r.client.ContainerInspect(n.t.Context(), "halvo-"+id, client.ContainerInspectOptions{})
	if err != nil {
		n.t.Fatal(err)
	}
	return insp.Container
}

func shellSpec(image, line string, memoryMiB uint64) *daemonv1.ServerSpec {
	s := plainSpec(memoryMiB)
	s.Image, s.StartupMode, s.StartupArgv = image, daemonv1.StartupMode_STARTUP_MODE_SHELL, []string{line}
	s.CrashPolicy = &daemonv1.CrashPolicy{}
	return s
}

// hostile is a variable value that does something wherever a shell reads it
// as text, and that no template engine may resolve either.
const hostile = "$(touch /home/container/pwned) `touch /home/container/pwned` ;touch /home/container/pwned; sleep 98765 & | > /home/container/pwned {{server.id}} {{TOKEN}} ${TOKEN} ' \""

// AC-57: images that games really run on start in shell mode with a line that
// needs a shell. The game is a small program under the game's name; the
// entrypoint, its shell and its tools are the image's own. A hostile value of
// a variable reaches the program as it is and runs nowhere.
//
// CI runs this with and without userns-remap.
//
// Task: TASK-0555 AC-01 AC-02
// AC: SPEC-0002 AC-57
func TestRootShellModeGameImages(t *testing.T) {
	n := newEggNode(t)
	games := []struct {
		name, image, program, source, line string
		env                                map[string]string
		stop                               *daemonv1.StopMethod
		want                               []string
		files                              []string
	}{{
		// The entrypoint evaluates the line once and hands the result to a
		// wrapper, which starts it with sh -c and talks to the game over RCON.
		name: "rust", image: "ghcr.io/pelican-eggs/games@sha256:85becb00ae251e740d35879d78076a27a57b46ba271c53497da8a54f2c949319",
		program: "RustDedicated",
		source: `#!/usr/bin/env node
const ws = require("/wrapper/node_modules/ws");
new (ws.WebSocketServer || ws.Server)({ host: process.env.RCON_IP, port: +process.env.RCON_PORT }).on("connection", (c) => {
  const say = (text) => c.send(JSON.stringify({ Message: text }));
  say("Halvo test server ready");
  c.on("message", (data) => {
    const command = JSON.parse(data).Message.trim();
    if (command === "args") say("args: " + JSON.stringify(process.argv.slice(2)));
    if (command === "quit") process.exit(0);
  });
});
`,
		line: `./RustDedicated +server.port {{server.container_port}} +server.level \"$( [ -n "${LEVEL}" ] && printf %s "${LEVEL}" )\" +server.hostname \"{{var.SERVER_NAME}}\"`,
		env:  map[string]string{"AUTO_UPDATE": "0", "RCON_IP": "127.0.0.1", "RCON_PORT": "28016", "RCON_PASS": "rcon", "LEVEL": "Procedural Map"},
		stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "quit"}},
		want: []string{"+server.port", "25565", "+server.level", "Procedural Map", "+server.hostname", hostile}, files: []string{"RustDedicated", "latest.log"},
	}, {
		// The entrypoint evaluates the line once, in its own shell under tini.
		name: "valheim", image: "ghcr.io/pelican-eggs/games@sha256:1a77ba506ecc0f02b2c352cd5e6ccb470d2299f5d45353304792e32ace59040a",
		program: "valheim_server.x86_64",
		source: `#!/usr/bin/env python3
import json, sys
print("Halvo test server ready", flush=True)
for line in sys.stdin:
    if line.strip() == "args":
        print("args: " + json.dumps(sys.argv[1:]), flush=True)
`,
		line: `export LD_LIBRARY_PATH=./linux64:$LD_LIBRARY_PATH && ./valheim_server.x86_64 -port {{server.container_port}} -world "$(printf %s "${LEVEL}")" -name "{{var.SERVER_NAME}}"`,
		env:  map[string]string{"AUTO_UPDATE": "0", "LEVEL": "Dedicated World"},
		stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: daemonv1.StopSignal_STOP_SIGNAL_SIGINT}},
		want: []string{"-port", "25565", "-world", "Dedicated World", "-name", hostile}, files: []string{"valheim_server.x86_64"},
	}, {
		// The entrypoint lets a shell print the line and runs the words of the
		// result: a value with blanks arrives as several arguments.
		name: "forge", image: "ghcr.io/pterodactyl/yolks@sha256:6672a2161bb976328ab4073a7aa848dc89ac0c2dd125c5e1e17c493f8a63a75f",
		program: "Game.java",
		source: `import java.util.*;
class Game {
    public static void main(String[] args) {
        System.out.println("Halvo test server ready");
        Scanner in = new Scanner(System.in);
        while (in.hasNextLine()) {
            String command = in.nextLine().trim();
            if (command.equals("stop")) return;
            if (!command.equals("args")) continue;
            StringBuilder out = new StringBuilder("args: [\"" + System.getProperty("level") + "\"");
            for (String a : args) out.append(",\"").append(a.replace("\\", "\\\\").replace("\"", "\\\"")).append("\"");
            System.out.println(out.append("]"));
        }
    }
}
`,
		line: `java -Xmx128M $( [ -f Game.java ] && printf %s "-Dlevel=${LEVEL}" || printf %s "-version" ) Game.java --port {{server.container_port}} --name "{{var.SERVER_NAME}}"`,
		env:  map[string]string{"LEVEL": "world"},
		stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}},
		want: append([]string{"world", "--port", "25565", "--name"}, strings.Fields(hostile)...), files: []string{"Game.java"},
	}}
	images := make([]string, 0, len(games))
	for _, g := range games {
		images = append(images, g.image)
	}
	n.allow(images...)
	n.pull(images...)
	for _, g := range games {
		t.Run(g.name, func(t *testing.T) {
			s := shellSpec(g.image, g.line, 1024)
			s.Environment, s.RedactedVariables, s.Stop = g.env, []string{"TOKEN"}, g.stop
			s.Environment["SERVER_NAME"], s.Environment["TOKEN"] = hostile, "hunter2-secret"
			s.StartupTimeoutSeconds, s.StopTimeoutSeconds = 300, 30
			id := s.GetServerId()
			if got := n.wait(n.submit(s, cmd("create", id, 1, false)), time.Minute); got.ErrorCode != "" {
				t.Fatalf("create: %+v", got)
			}
			volume := n.volumes.Mountpoint(id)
			program := filepath.Join(volume, g.program)
			if err := os.WriteFile(program, []byte(g.source), 0o700); err != nil { //nolint:gosec // a program on purpose
				t.Fatal(err)
			}
			if err := os.Chown(program, n.host.UID, n.host.GID); err != nil {
				t.Fatal(err)
			}
			if got := n.wait(n.submit(s, cmd("start", id, 1, false)), 6*time.Minute); got.ErrorCode != "" {
				t.Fatalf("start: %+v", got)
			}
			line := n.consoleWait(id, "args", "args: ", time.Minute)
			var args []string
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "args: ")), &args); err != nil || !slices.Equal(args, g.want) {
				t.Errorf("the program got %v %q, want %q", err, args, g.want)
			}
			top, err := n.r.client.ContainerTop(t.Context(), "halvo-"+id, client.ContainerTopOptions{Arguments: []string{"-eo", "pid,comm"}})
			if err != nil {
				t.Fatal(err)
			}
			for _, process := range top.Processes {
				if slices.Contains(process, "sleep") || slices.Contains(process, "touch") {
					t.Errorf("a value started a process: %q", top.Processes)
				}
			}
			entries, err := os.ReadDir(volume)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if !slices.Contains(g.files, e.Name()) {
					t.Errorf("unexpected file %q", e.Name())
				}
			}
			c := n.inspect(id)
			if c.Config.User != "988:988" || !c.HostConfig.ReadonlyRootfs || !slices.Equal(c.HostConfig.CapDrop, []string{"ALL"}) || len(c.HostConfig.CapAdd) != 0 {
				t.Errorf("the image runs with other privileges: user %q, %+v", c.Config.User, c.HostConfig)
			}
			if got := n.wait(n.submit(s, cmd("stop", id, 1, false)), time.Minute); got.ErrorCode != "" {
				t.Errorf("stop: %+v", got)
			}
			gapOffline(t, n, id, daemonv1.ExitReason_EXIT_REASON_STOPPED)
		})
	}
}

// denied are the probes that must fail; every other line of the probe only has
// to be the same in both modes.
var denied = []string{"mount", "remount", "unmount", "unshare user", "unshare mount", "clone user", "setns", "chroot", "pivot_root", "mknod", "keyctl", "add_key", "bpf",
	"perf_event_open", "init_module", "kexec_load", "open_by_handle_at", "reboot", "syslog", "ptrace", "settimeofday", "exec from /tmp",
	"write /proc/sys/kernel/core_pattern", "write /proc/sys/kernel/hostname", "write /proc/sys/vm/overcommit_memory", "write /proc/sysrq-trigger", "write /proc/irq/default_smp_affinity",
	"write /sys/kernel/mm/transparent_hugepage/enabled", "write /sys/fs/cgroup/cgroup.procs", "write /sys/fs/cgroup/pids.max", "write /dev/mem", "write /dev/kmsg", "write /dev/sda",
	"read /var/run/docker.sock", "create /probe", "create /usr/bin/probe", "create /etc/probe", "create /run/probe", "create /var/tmp/probe", "create /home/probe"}

// AC-59: what a tenant tries from inside gives the same answers in shell mode
// and in argv mode, and all of them are refusals. The two containers have the
// same host configuration.
//
// Task: TASK-0555 AC-03
// AC: SPEC-0002 AC-59
func TestRootShellModeEscapeProbes(t *testing.T) {
	n := newEggNode(t)
	probe, err := os.ReadFile(n.buildShellImage())
	if err != nil {
		t.Fatal(err)
	}
	port, closeListener := hostListener(t)
	defer closeListener()
	m, err := idmap.Detect(t.Context(), n.r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	containerRoot, err := m.HostIDs(idmap.IDs{})
	if err != nil {
		t.Fatal(err)
	}
	dials := []string{"172.29.0.1:" + port, "169.254.169.254:80", "[fd00:ec2::254]:80"}
	// The shell's own tools fail like the probe's system calls.
	const tools = `for c in "mount -t tmpfs x /home/container" "unshare -r true" "nsenter -t 1 -m true" "chroot /tmp /bin/true" "mknod /tmp/disk b 8 0"; do ` +
		`command -v "${c%% *}" >/dev/null || echo "tool missing: $c"; if $c 2>/dev/null; then echo "tool worked: $c"; else echo "tool refused: $c"; fi; done; `
	specs := map[string]*daemonv1.ServerSpec{"argv": plainSpec(256), "shell": shellSpec(shellImage, tools+"exec /usr/local/bin/shellprobe", 256)}
	specs["argv"].Image, specs["argv"].StartupArgv = shellImage, []string{"/usr/local/bin/shellprobe"}
	specs["argv"].CrashPolicy = &daemonv1.CrashPolicy{}
	results, hosts := map[string][]string{}, map[string]*container.HostConfig{}
	for mode, s := range specs {
		s.Environment["PROBE_DIAL"] = strings.Join(dials, " ")
		id := s.GetServerId()
		if got := n.wait(n.submit(s, cmd("create", id, 1, false)), time.Minute); got.ErrorCode != "" {
			t.Fatalf("%s: create %+v", mode, got)
		}
		// A set-ID program of the container's root, which no tenant can make.
		setid := filepath.Join(n.volumes.Mountpoint(id), "setid")
		if err := os.WriteFile(setid, probe, 0o600); err != nil { //nolint:gosec // test file
			t.Fatal(err)
		}
		if err := os.Chown(setid, containerRoot.UID, containerRoot.GID); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(setid, 0o755|os.ModeSetuid|os.ModeSetgid); err != nil {
			t.Fatal(err)
		}
		if got := n.wait(n.submit(s, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
			t.Fatalf("%s: start %+v", mode, got)
		}
		for _, l := range n.collect(id, "probe", "probe done", time.Minute) {
			if strings.HasPrefix(l, "probe ") {
				results[mode] = append(results[mode], l)
			}
		}
		h := n.inspect(id).HostConfig
		for i := range h.Mounts {
			h.Mounts[i].Source = strings.ReplaceAll(h.Mounts[i].Source, id, "")
		}
		for i := range h.Binds {
			h.Binds[i] = strings.ReplaceAll(h.Binds[i], id, "")
		}
		hosts[mode] = h
		if mode == "shell" {
			p, _ := n.m.Pipeline(id)
			log := strings.Join(p.Tail(1000), "\n")
			if strings.Count(log, "tool refused: ") != 5 || strings.Contains(log, "tool worked: ") || strings.Contains(log, "tool missing: ") {
				t.Errorf("tools of the shell:\n%s", log)
			}
		}
	}
	if !slices.Equal(results["argv"], results["shell"]) {
		t.Errorf("the modes differ:\nargv\n%s\nshell\n%s", strings.Join(results["argv"], "\n"), strings.Join(results["shell"], "\n"))
	}
	if !reflect.DeepEqual(hosts["argv"], hosts["shell"]) {
		t.Errorf("host configs differ:\nargv  %+v\nshell %+v", hosts["argv"], hosts["shell"])
	}
	got := map[string]string{}
	for _, l := range results["shell"] {
		name, result, _ := strings.Cut(strings.TrimPrefix(l, "probe "), ": ")
		got[name] = result
	}
	for _, name := range denied {
		if !slices.Contains([]string{"EPERM", "EACCES", "EROFS", "ENOENT", "ENXIO"}, got[name]) {
			t.Errorf("%s: %q", name, got[name])
		}
	}
	want := map[string]string{"create /home/container/probe": "allowed", "create /tmp/probe": "allowed", "set-ID program": "euid 988 egid 988", "Uid": "988 988 988 988", "Gid": "988 988 988 988",
		"NoNewPrivs": "1", "Seccomp": "2", "pids.max": "512", "memory.max": strconv.Itoa(256 << 20), "memory.swap.max": "0"}
	for _, set := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		want[set] = "0000000000000000"
	}
	for _, d := range dials {
		want["dial "+d] = "blocked"
	}
	info, err := n.r.client.Info(t.Context(), client.InfoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(info.Info.SecurityOptions, "name=apparmor") {
		want["label"] = "docker-default (enforce)"
	}
	for name, result := range want {
		if got[name] != result {
			t.Errorf("%s: %q, want %q", name, got[name], result)
		}
	}
}

// AC-59: a shell makes exhausting the node easy to write, not possible: the
// disk quota, /tmp, the memory limit and the PID limit hold, and a server next
// to it keeps running.
//
// Task: TASK-0555 AC-03
// AC: SPEC-0002 AC-59
func TestRootShellModeExhaustion(t *testing.T) {
	n := newEggNode(t)
	n.buildShellImage()
	tenant := plainSpec(256)
	gapStart(t, n, tenant, true)
	// The first process only uses builtins, so it survives its children.
	s := shellSpec(shellImage, `b() { b | b & }; echo "Halvo test server ready"; while read -r c; do case "$c" in `+
		`fill) halvo-fill /home/container/big 300; halvo-fill /tmp/big 300; rm -f /tmp/big; echo filled;; `+
		`memory) (x=xxxxxxxx; while :; do x=$x$x; done); echo "memory: $?";; `+
		`bomb) b; echo started;; esac; done`, 1024)
	s.StopTimeoutSeconds = 5
	id := s.GetServerId()
	gapStart(t, n, s, true)
	cgroup := n.cgroup(id)
	if got := n.collect(id, "fill", "filled", 3*time.Minute); strings.Count(strings.Join(got, "\n"), "fill failed: No space left on device") != 2 {
		t.Errorf("fill: %q", got)
	}
	if st, err := os.Stat(filepath.Join(n.volumes.Mountpoint(id), "big")); err != nil || st.Size() > 256<<20 {
		t.Errorf("the volume took more than its quota: %v, %v", st, err)
	}
	if got := n.consoleWait(id, "memory", "memory: ", 3*time.Minute); got != "memory: 137" {
		t.Errorf("memory bomb: %s", got)
	}
	if events := readCgroup(t, cgroup, "memory.events"); strings.Contains(events, "oom_kill 0") {
		t.Errorf("memory.events %q", events)
	}
	n.consoleWait(id, "bomb", "started", time.Minute)
	deadline := time.Now().Add(time.Minute)
	for strings.HasPrefix(readCgroup(t, cgroup, "pids.events"), "max 0") {
		if time.Now().After(deadline) {
			t.Fatalf("the fork bomb never reached the limit: %s processes", readCgroup(t, cgroup, "pids.current"))
		}
		time.Sleep(50 * time.Millisecond) //nolint:forbidigo // waits on the real kernel (halvo_root VM test)
	}
	for range 20 {
		if now, err := strconv.Atoi(readCgroup(t, cgroup, "pids.current")); err != nil || now > 512 {
			t.Errorf("%d processes, %v", now, err)
		}
	}
	if got := n.console(tenant.GetServerId(), "argv", "argv: "); got != `argv: ["/halvo-test-server"]` {
		t.Errorf("the tenant answers %q", got)
	}
	if got := n.wait(n.submit(s, cmd("stop", id, 1, false)), time.Minute); got.ErrorCode != "" {
		t.Errorf("stop: %+v", got)
	}
	if _, err := os.Stat(cgroup); !os.IsNotExist(err) {
		t.Errorf("processes of the bomb are left: %v", err)
	}
}
