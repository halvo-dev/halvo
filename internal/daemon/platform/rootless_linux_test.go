//go:build linux

package platform

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Task: TASK-0585 AC-02
func TestRootlessDefaultGateway(t *testing.T) {
	const head = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	for name, tc := range map[string]struct {
		routes string
		want   netip.Addr
	}{
		"slirp4netns":        {head + "tap0\t0000000A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\ntap0\t00000000\t0202000A\t0003\t0\t0\t0\t00000000\t0\t0\t0\n", netip.MustParseAddr("10.0.2.2")},
		"no default route":   {head + "tap0\t0000000A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n", netip.Addr{}},
		"without a gateway":  {head + "tap0\t00000000\t00000000\t0001\t0\t0\t0\t00000000\t0\t0\t0\n", netip.Addr{}},
		"half of all routes": {head + "tap0\t00000000\t0202000A\t0003\t0\t0\t0\t00000080\t0\t0\t0\n", netip.Addr{}},
		"empty":              {"", netip.Addr{}},
	} {
		if got, err := defaultGateway(tc.routes); got != tc.want || (err == nil) != tc.want.IsValid() {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

// Task: TASK-0585 AC-02
func TestRootlessDaemonJSON(t *testing.T) {
	for environ, want := range map[string]string{
		"PATH=/bin\x00HOME=/home/games\x00":               "/home/games/.config/docker/daemon.json",
		"XDG_CONFIG_HOME=/etc/x\x00HOME=/home/games":      "/etc/x/docker/daemon.json",
		"XDG_CONFIG_HOME=\x00HOME=/home/games\x00A=b\x00": "/home/games/.config/docker/daemon.json",
	} {
		if got := rootlessDaemonJSON(environ); got != want {
			t.Errorf("%q: %s", environ, got)
		}
	}
}

// Only a clean path below the directories for containers gets one below the
// directory of the mounts, and only such a path is mounted again.
//
// Task: TASK-0585 AC-01
func TestAttackRootlessBindPaths(t *testing.T) {
	b := &rootlessBinds{dir: "/var/lib/halvod-rootless", roots: []string{"/srv", "/etc/x", "/var/lib"}, held: map[string]int{}}
	if got, err := b.path("/srv/halvo/servers/a"); err != nil || got != "/var/lib/halvod-rootless/srv/halvo/servers/a/@" {
		t.Errorf("%s, %v", got, err)
	}
	if got, err := b.Source("/var/lib/halvod-rootless/srv/halvo/servers/a/@"); err != nil || got != "/srv/halvo/servers/a" {
		t.Errorf("%s, %v", got, err)
	}
	for _, source := range []string{"", "/", "srv", "/srv/../etc", "/srv/", "/srv/@/x", "/srv/@", "/var/lib/halvod-rootless", "/var/lib/halvod-rootless/srv/@", "/srv", "/srvx", "/srvx/a", "/etc", "/etc/shadow", "/root/.ssh"} {
		if got, err := b.path(source); err == nil {
			t.Errorf("%q became %q", source, got)
		}
	}
	for _, path := range []string{"/srv/halvo/servers/a", "/etc/@", "/var/lib/halvod-rootless/@", "/var/lib/halvod-rootless/srv/a", "/var/lib/halvod-rootless/srv/../../../../etc/@", "/var/lib/halvod-rootlessX/srv/@"} {
		if _, err := b.Restore([]string{path}); err == nil {
			t.Errorf("%q was mounted again", path)
		}
		if got, err := b.Source(path); err == nil || got != "" {
			t.Errorf("%q is said to be %q", path, got)
		}
	}
	if len(b.held) != 0 {
		t.Errorf("held: %v", b.held)
	}
}

// The user of Docker names paths that halvod never gave to a container, or that
// lead elsewhere: none of them is mounted, also not one below its directories.
// TestAttackRealRootlessForeignBinds does it with the real Docker.
//
// Task: TASK-0585 AC-01
func TestAttackRootlessRestoreOnlyPrepared(t *testing.T) {
	dir, servers := t.TempDir(), t.TempDir()
	asked := errors.New("Docker was looked for")
	b := &rootlessBinds{dir: dir, roots: []string{servers}, held: map[string]int{}, process: func(context.Context) (*rootlessProcess, error) { return nil, asked }}
	for _, name := range []string{"a", "b", "c"} {
		if err := os.Mkdir(filepath.Join(servers, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path := func(name string) string { return dir + servers + "/" + name + "/" + bindName }
	if err := os.MkdirAll(path("a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(path("a")), filepath.Dir(path("b"))); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Restore([]string{path("a")}); !errors.Is(err, asked) {
		t.Errorf("a prepared path is refused: %v", err)
	}
	for _, name := range []string{"b", "c"} {
		if _, err := b.Restore([]string{path("a"), path(name)}); err == nil || errors.Is(err, asked) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if points, err := b.points(); err != nil || !slices.Equal(points, []string{path("a")}) {
		t.Errorf("%v, %v", points, err)
	}
}

// The settings of Docker and the files of its processes belong to its user: a
// pipe, a link, a device or an endless file must neither hold halvod up nor
// lead it elsewhere.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessForeignFiles(t *testing.T) {
	dir := t.TempDir()
	file := func(name string) string { return filepath.Join(dir, name) }
	if err := errors.Join(os.WriteFile(file("daemon.json"), []byte("{}"), 0o600), os.WriteFile(file("large"), make([]byte, 11), 0o600),
		os.Symlink(file("daemon.json"), file("link")), unix.Mkfifo(file("pipe"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if b, err := readForeign(file("daemon.json"), 10); err != nil || string(b) != "{}" {
		t.Errorf("%q, %v", b, err)
	}
	if _, err := readForeign(file("missing"), 10); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	for _, path := range []string{file("pipe"), file("link"), file("large"), dir, "/dev/zero", "/dev/null"} {
		done := make(chan error, 1)
		go func() { _, err := readForeign(path, 10); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s was read", path)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s holds halvod up", path)
		}
	}
}

// A process with endless output ends at the limit, and nothing beyond it is
// kept.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessBoundedOutput(t *testing.T) {
	const limit = 1 << 20
	for name, cmd := range map[string]*exec.Cmd{
		"output":                       exec.CommandContext(t.Context(), "yes"),
		"errors":                       exec.CommandContext(t.Context(), "sh", "-c", "exec yes >&2"),
		"output of a child that stays": exec.CommandContext(t.Context(), "sh", "-c", "yes; true"),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		out, err := runBounded(cmd, limit)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, errOutput) || out != nil {
			t.Errorf("%s: %d bytes, %v", name, len(out), err)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 8*limit {
			t.Errorf("%s: %d bytes allocated for a limit of %d", name, used, limit)
		}
	}
	if out, err := runBounded(exec.CommandContext(t.Context(), "printf", "1234"), 4); err != nil || string(out) != "1234" {
		t.Errorf("%q, %v", out, err)
	}
	if _, err := runBounded(exec.CommandContext(t.Context(), "sh", "-c", "echo why >&2; exit 3"), 4); err == nil || !strings.Contains(err.Error(), "why") {
		t.Errorf("%v", err)
	}
}
