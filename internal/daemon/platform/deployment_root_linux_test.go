//go:build linux && halvo_root

package platform

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker/dockertest"
	"golang.org/x/sys/unix"
)

const deploymentImage = "halvo/deployment:t0584-test"

// buildDeploymentImage makes an image of nothing but halvod with the switch of
// the Docker image. Docker does not restart from then on until the test is done.
func buildDeploymentImage(t *testing.T) {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "halvod")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "github.com/halvo/halvo/cmd/halvod") //nolint:gosec // test: fixed arguments
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build halvod: %v\n%s", err, out)
	}
	halvod, err := os.ReadFile(binary) //nolint:gosec // test: built above
	if err != nil {
		t.Fatal(err)
	}
	var root bytes.Buffer
	w := tar.NewWriter(&root)
	if err = w.WriteHeader(&tar.Header{Name: "halvod", Mode: 0o755, Size: int64(len(halvod))}); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write(halvod); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	dockertest.KeepRunning(t)
	load := exec.CommandContext(t.Context(), "docker", "import", "-c", "ENV "+config.DeploymentKey+"="+config.DeploymentImage, "-c", `ENTRYPOINT ["/halvod"]`, "-", deploymentImage) //nolint:gosec // test: fixed arguments
	load.Stdin = &root
	if out, err := load.CombinedOutput(); err != nil {
		t.Fatalf("docker import: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "docker", "rmi", "-f", deploymentImage).Run() })
}

// halvod starts in the container of the recipe, where it only misses its state
// directory, and refuses every other kind of container with the option that is
// missing. A comparison with PID 1 would accept "its own PID namespace and
// network".
//
// Task: TASK-0584 AC-01
// AC: SPEC-0017 AC-09 (D14)
func TestRootImageRefusesTheWrongContainer(t *testing.T) {
	buildDeploymentImage(t)
	const socket = "--volume=/var/run/docker.sock:/var/run/docker.sock"
	recipe := []string{"--privileged", "--network=host", "--pid=host", "--cgroupns=host", "--userns=host", socket}
	without := func(options ...string) []string {
		var out []string
		for _, o := range recipe {
			keep := true
			for _, name := range options {
				keep = keep && !strings.HasPrefix(o, name)
			}
			if keep {
				out = append(out, o)
			}
		}
		return out
	}
	const started = "open /var/lib/halvod: no such file or directory" // the step after the check
	for _, tc := range []struct {
		name    string
		options []string
		want    string
	}{
		{"the recipe", recipe, started},
		{"without Docker", without("--volume"), "does not reach Docker on /var/run/docker.sock"},
		{"Docker over TCP", append(without("--volume"), "--env=DOCKER_HOST=tcp://127.0.0.1:2375"), "DOCKER_HOST must be unset"},
		{"its own network", without("--network"), "set network_mode: host"},
		{"no network", append(without("--network"), "--network=none"), "set network_mode: host"},
		{"its own PID namespace", without("--pid"), "set pid: host"},
		{"its own PID namespace and network", without("--pid", "--network"), "set pid: host"},
		{"its own cgroup namespace", append(without("--cgroupns"), "--cgroupns=private"), "set cgroup: host"},
		{"not privileged", without("--privileged"), "set privileged: true"},
		// The bind keeps the tree read-only with userns-remap, too: Docker mounts it
		// writable in every container then.
		{"a read-only cgroup tree", append(without("--privileged"), "--cap-add=ALL", "--security-opt=apparmor=unconfined", "--security-opt=label=disable", "--volume=/sys/fs/cgroup:/sys/fs/cgroup:ro"), "does not have the cgroup tree of its host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"run", "--rm"}, tc.options...)
			args = append(args, deploymentImage, "run", "--dev", "--listen=127.0.0.1:1")
			out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput() //nolint:gosec // test: the options above
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("%v, want %q in\n%s", err, tc.want, out)
			}
			t.Logf("%s", out)
		})
	}
	// The switch of the image. Without a value Docker removes the variable;
	// halvod does not take the container for a host then.
	for _, tc := range []struct{ env, want string }{
		{"--env=" + config.DeploymentKey + "=native", "invalid " + config.DeploymentKey},
		{"--env=" + config.DeploymentKey + "=", "invalid " + config.DeploymentKey},
		{"--env=" + config.DeploymentKey, "halvod runs in a container (/.dockerenv exists), but " + config.DeploymentKey + " is not set"},
		{"--env=" + config.DeploymentKey + "=" + config.DeploymentTestHost, started},
	} {
		cmd := exec.CommandContext(t.Context(), "docker", "run", "--rm", tc.env, deploymentImage, "run", "--dev", "--listen=127.0.0.1:1") //nolint:gosec // test: the options above
		cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, config.DeploymentKey+"=") })
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), tc.want) {
			t.Errorf("%s: %v, want %q in\n%s", tc.env, err, tc.want, out)
		}
	}
}

// In the container uninstall and update apply end before they do anything, also
// with the data of the node and with a confirmed purge.
//
// Task: TASK-0584 AC-01
// AC: SPEC-0017 AC-09 (D14)
func TestAttackImageKeepsItsData(t *testing.T) {
	buildDeploymentImage(t)
	state := t.TempDir()
	for _, dir := range []string{"servers", "backups", "updates"} {
		if err := os.Mkdir(filepath.Join(state, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	key := filepath.Join(state, "node.key")
	if err := os.WriteFile(key, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	recipe := []string{"run", "--rm", "--interactive", "--privileged", "--network=host", "--pid=host", "--cgroupns=host", "--userns=host",
		"--volume=/var/run/docker.sock:/var/run/docker.sock", "--volume=" + state + ":/var/lib/halvod:rslave", deploymentImage}
	for _, command := range [][]string{{"uninstall"}, {"uninstall", "--purge"}, {"update", "apply", "--update-dir", "/var/lib/halvod/updates", "--run-id", "run_1"}} {
		cmd := exec.CommandContext(t.Context(), "docker", append(slices.Clone(recipe), command...)...) //nolint:gosec // test: fixed arguments
		cmd.Stdin = strings.NewReader("purge\n")
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), errImageMode.Error()) {
			t.Errorf("%v: %v\n%s", command, err, out)
		}
		if b, err := os.ReadFile(key); err != nil || string(b) != "key" { //nolint:gosec // test: written above
			t.Fatalf("%v: the key of the node: %q, %v", command, b, err)
		}
	}
	if entries, err := os.ReadDir(state); err != nil || len(entries) != 4 {
		t.Fatalf("%v, %v", entries, err)
	}
}

// noServers is a Docker without containers of servers.
type noServers struct{ runtime.Runtime }

func (noServers) List(context.Context) ([]runtime.Container, error) { return nil, nil }

// The start in the image needs each directory with mounts on a mount of the right
// kind. With mount roots that includes the roots and the staging directory.
//
// Task: TASK-0584 AC-01, AC-03
// SPEC-0017 D14
func TestRootImageDirs(t *testing.T) {
	base := t.TempDir()
	if err := unix.Mount("tmpfs", base, "tmpfs", 0, "mode=0755"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(base, unix.MNT_DETACH) })
	c := config.Config{ImageMode: true, StateDir: filepath.Join(base, "state"), ServersDir: filepath.Join(base, "servers"), BackupsDir: filepath.Join(base, "backups"), MountStagingDir: filepath.Join(base, "staging"), UID: 988, GID: 988}
	root := filepath.Join(base, "root")
	shared := func() {
		t.Helper()
		if err := unix.Mount("", base, "", unix.MS_SHARED, ""); err != nil {
			t.Fatal(err)
		}
	}
	shared()
	for _, dir := range []string{c.ServersDir, c.BackupsDir, c.MountStagingDir} {
		if err := errors.Join(os.Mkdir(dir, 0o755), unix.Mount(dir, dir, "", unix.MS_BIND, "")); err != nil { //nolint:gosec // test directory
			t.Fatal(err)
		}
	}
	// A bind of Halvo's own disk is refused as a mount root, so it has a disk.
	if err := errors.Join(os.Mkdir(root, 0o755), unix.Mount("tmpfs", root, "tmpfs", 0, "mode=0755")); err != nil { //nolint:gosec // test directory
		t.Fatal(err)
	}
	start := func(roots ...string) error {
		c := c
		c.MountRoots = roots
		if err := requireImageDirs(c, os.Getpid()); err != nil {
			return err
		}
		_, err := newMounts(t.Context(), c, os.Getpid(), noServers{}, "/var/lib/docker", idmap.Mapping{}, slog.New(slog.DiscardHandler))
		return err
	}
	if err := errors.Join(start(), start(root)); err != nil {
		t.Fatalf("all shared: %v", err)
	}
	for _, tc := range []struct {
		dir, mode string
		always    bool // needed without mount roots, too
	}{{c.ServersDir, "rshared", true}, {c.BackupsDir, "rslave", true}, {c.MountStagingDir, "rshared", false}, {root, "rslave", false}} {
		if err := unix.Mount("", tc.dir, "", unix.MS_PRIVATE, ""); err != nil {
			t.Fatal(err)
		}
		if err := start(root); err == nil || !strings.Contains(err.Error(), tc.dir+":"+tc.dir+":"+tc.mode) {
			t.Errorf("%s private: %v", tc.dir, err)
		}
		if err := start(); (err != nil) != tc.always {
			t.Errorf("%s private, without mount roots: %v", tc.dir, err)
		}
		if err := unix.Mount("", tc.dir, "", unix.MS_SHARED, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := interfaceHere("lo"); err != nil {
		t.Error(err)
	}
	if err := interfaceHere("halvo-none"); err == nil {
		t.Error("an interface that is not there")
	}
}
