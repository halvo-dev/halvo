//go:build linux && halvo_root

package mounts

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

// containerEnv is the step of TestInAContainer.
const containerEnv = "HALVO_TEST_CONTAINER_STEP"

// sharedHost is the part of a host that a container of halvod's image binds, on
// a shared mount as below systemd.
type sharedHost struct {
	dir     string
	root    string // a --mount-root
	staging string
	state   string // a directory of Halvo on the disk of root
	secret  string // a refused directory with a file system of its own
}

func hostAt(dir string) sharedHost {
	return sharedHost{dir: dir, root: filepath.Join(dir, "root"), staging: filepath.Join(dir, "run", "mounts"), state: filepath.Join(dir, "state"), secret: filepath.Join(dir, "secret")}
}

func (h sharedHost) config(dockerPID int) Config {
	return Config{Roots: []string{h.root}, StagingDir: h.staging, Forbidden: []string{h.state, h.secret}, SharedFS: []string{h.state}, Container: ContainerIdentity(testContainer, idmap.Mapping{}), DockerPID: dockerPID, Logger: defaultLogger()}
}

// tmpfsAt mounts a file system of its own, shared like its parent.
func tmpfsAt(t *testing.T, dir string) {
	t.Helper()
	if err := unix.Mount("tmpfs", dir, "tmpfs", 0, "mode=0755"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(dir, unix.MNT_DETACH) })
}

func newSharedHost(t *testing.T) sharedHost {
	t.Helper()
	h := hostAt(t.TempDir())
	tmpfsAt(t, h.dir)
	if err := unix.Mount("", h.dir, "", unix.MS_SHARED, ""); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(h.root, "maps"), filepath.Join(h.root, "later"), filepath.Join(h.root, "hidden"), h.staging, filepath.Join(h.dir, "run", "other"), filepath.Join(h.state, "sub"), h.secret} {
		mkdir(t, path, 0o755, 0, 0)
	}
	if err := os.WriteFile(filepath.Join(h.root, "maps", "world.txt"), []byte("map"), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// mountsBelow lists the mounts of the host at and below dir. The rest of the
// host is not compared: the tests of other packages mount disks at the same
// time.
func mountsBelow(t *testing.T, dir string) string {
	t.Helper()
	all, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	var below strings.Builder
	for line := range strings.Lines(string(all)) {
		if point := strings.Fields(line)[4]; point == dir || strings.HasPrefix(point, dir+"/") {
			below.WriteString(line)
		}
	}
	if below.Len() == 0 {
		t.Fatalf("no mount at %s", dir)
	}
	return below.String()
}

// inContainer runs a step of TestInAContainer in a mount namespace of its own,
// as halvod in its Docker image. A step that says it is ready waits until onHost
// has returned.
func inContainer(t *testing.T, h sharedHost, step string, onHost func()) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/proc/self/exe", "-test.run=^TestInAContainer$", "-test.v")
	cmd.Dir, cmd.Env = h.dir, append(os.Environ(), containerEnv+"="+step)
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for lines := bufio.NewScanner(out); lines.Scan(); {
		log.WriteString(lines.Text() + "\n")
		if strings.Contains(lines.Text(), "ready") && onHost != nil {
			onHost()
			_ = in.Close()
		}
	}
	if err = cmd.Wait(); err != nil {
		t.Fatalf("%s: %v\n%s", step, err, log.String())
	}
}

// bind is a bind of a container: docker run -v source:target:propagation.
type bind struct {
	source, target string
	propagation    uint64 // unix.MS_SHARED is rshared
}

// container makes the mount namespace of this process the one of a container: it
// has directories of its own at the paths of the host, and nothing but the binds
// is connected to the host.
func (h sharedHost) container(binds ...bind) error {
	trees := make([]int, len(binds))
	for i, b := range binds {
		tree, err := unix.OpenTree(unix.AT_FDCWD, b.source, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_RECURSIVE)
		if err != nil {
			return err
		}
		defer func() { _ = unix.Close(tree) }()
		if err = unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH|unix.AT_RECURSIVE, &unix.MountAttr{Propagation: b.propagation}); err != nil {
			return err
		}
		trees[i] = tree
	}
	if err := errors.Join(unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""), unix.Unmount(h.dir, unix.MNT_DETACH), unix.Mount("tmpfs", h.dir, "tmpfs", 0, "mode=0755")); err != nil {
		return err
	}
	for _, dir := range []string{h.root, h.staging, h.state, h.secret} {
		if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // test directory
			return err
		}
	}
	for i, b := range binds {
		if err := unix.MoveMount(trees[i], "", unix.AT_FDCWD, b.target, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
			return err
		}
	}
	return nil
}

// TestInAContainer is the process of inContainer, not a test of its own.
func TestInAContainer(t *testing.T) {
	step := os.Getenv(containerEnv)
	if step == "" {
		return
	}
	if same, err := SameMountNamespace(); err != nil || same {
		t.Fatalf("not in a mount namespace of its own: %v, %v", same, err)
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	h := hostAt(dir)
	root, staging := bind{h.root, h.root, unix.MS_SLAVE}, bind{h.staging, h.staging, unix.MS_SHARED}
	other := filepath.Join(dir, "run", "other")
	var want error
	switch step {
	case "staging-private":
		staging.propagation, want = unix.MS_PRIVATE, ErrNotShared
	case "staging-rslave":
		staging.propagation, want = unix.MS_SLAVE, ErrNotShared
	case "staging-of-another-directory": // docker run -v /run/other:/run/mounts:rshared
		staging.source, want = other, ErrNotShared
	case "root-private":
		root.propagation, want = unix.MS_PRIVATE, ErrNotReceived
	case "root-of-another-directory":
		root.source, want = other, ErrNotReceived
	case "root-rshared":
		root.propagation = unix.MS_SHARED
	}
	if step == "nothing-bound" {
		err, want = h.container(), ErrNotReceived
	} else {
		err = h.container(root, staging)
	}
	if err != nil {
		t.Fatal(err)
	}
	if step == "staging-shared-with-itself" {
		want = ErrNotShared
		if err = errors.Join(unix.Mount("", h.staging, "", unix.MS_PRIVATE, ""), unix.Mount("", h.staging, "", unix.MS_SHARED, "")); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(h.config(os.Getppid()))
	if want != nil {
		if !errors.Is(err, want) {
			t.Fatalf("%v, want %v", err, want)
		}
		return
	}
	if step == "root-of-the-state-disk" {
		if err == nil || !strings.Contains(err.Error(), "refused filesystem") {
			t.Fatal(err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(name string, readOnly bool) ([]string, []*daemonv1.SkippedMount) {
		m := mount(filepath.Join(h.root, name), "/mnt/x", readOnly)
		binds, skipped := s.Prepare(ids.New(ids.Server), []*daemonv1.Mount{m}, unmoved(m), nil)
		var points []string
		for _, b := range binds {
			points = append(points, b.Source)
		}
		return points, skipped
	}
	switch step {
	case "release":
		if err = s.Reconcile(func(string) bool { return false }); err != nil {
			t.Fatal(err)
		}
	case "refused-on-the-host":
		for _, name := range []string{"hidden", "hidden/sub"} {
			if points, skipped := prepare(name, true); len(points) != 0 || len(skipped) != 1 || skipped[0].GetReason() != ReasonInvalid {
				t.Errorf("%s: staged %v, skipped %v", name, points, skipped)
			}
		}
		// The disk of the state directory takes no writable mount (D34).
		if points, skipped := prepare("maps", false); len(points) != 0 || len(skipped) != 1 || skipped[0].GetReason() != ReasonSharesFS {
			t.Errorf("writable: staged %v, skipped %v", points, skipped)
		}
	case "later-disk":
		_, _ = os.Stdout.WriteString("ready\n")
		if _, err = io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		points, skipped := prepare("later", true)
		if len(points) != 1 {
			t.Fatalf("skipped %v", skipped)
		}
		if b, err := os.ReadFile(filepath.Join(points[0], "disk.txt")); err != nil || string(b) != "disk" {
			t.Fatalf("the server would see %q, %v", b, err)
		}
	default:
		if points, skipped := prepare("maps", true); len(points) != 1 || len(skipped) != 0 {
			t.Fatalf("staged %v, skipped %v", points, skipped)
		}
	}
}

// stagedOnHost returns the only staging point the host has.
func stagedOnHost(t *testing.T, h sharedHost) string {
	t.Helper()
	points, err := filepath.Glob(filepath.Join(h.staging, "*", "*"))
	if err != nil || len(points) != 1 {
		t.Fatalf("staging points %v, %v", points, err)
	}
	return points[0]
}

// halvod in its image and dockerd have different mount namespaces. A staging
// point made in the image is in the host's namespace, too, survives the
// container, and the next one removes it from both. The mount root is on the disk
// of the state directory, where it is a mount point only for the container.
//
// Task: TASK-0584 AC-03
// SPEC-0017 D14
func TestRootSharedStaging(t *testing.T) {
	h := newSharedHost(t)
	for _, step := range []string{"stage", "root-rshared"} {
		inContainer(t, h, step, nil)
		point := stagedOnHost(t, h)
		onHost := mountInfo(t, "/proc/self/mountinfo", point)
		if len(onHost) != 1 {
			t.Fatalf("%s: mounts on the host: %v", step, onHost)
		}
		for _, option := range []string{"ro", "nosuid", "nodev"} {
			if !slices.Contains(onHost[0].options, option) {
				t.Errorf("%s: options %v lack %s", step, onHost[0].options, option)
			}
		}
		if b, err := fs.ReadFile(os.DirFS(point), "world.txt"); err != nil || string(b) != "map" {
			t.Fatalf("%s: the host sees %q, %v", step, b, err)
		}
		inContainer(t, h, "release", nil)
		if left := mountInfo(t, "/proc/self/mountinfo", point); len(left) != 0 {
			t.Fatalf("%s: still mounted on the host: %v", step, left)
		}
		if _, err := os.Lstat(filepath.Dir(point)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: staging directory of the server: %v", step, err)
		}
	}
}

// A container that does not share the directories with the host is refused, and
// that changes nothing on the host. So is a mount root that is a mount of a
// refused file system also on the host.
//
// Task: TASK-0584 AC-01, AC-03
// SPEC-0017 D14
func TestRootSharedStagingRefused(t *testing.T) {
	h := newSharedHost(t)
	before := mountsBelow(t, h.dir)
	for _, step := range []string{"nothing-bound", "staging-private", "staging-rslave", "staging-of-another-directory", "staging-shared-with-itself", "root-private", "root-of-another-directory"} {
		t.Run(step, func(t *testing.T) { inContainer(t, h, step, nil) })
	}
	if after := mountsBelow(t, h.dir); after != before {
		t.Fatalf("mounts of the host changed:\n%s\nbefore:\n%s", after, before)
	}
	if err := unix.Mount(filepath.Join(h.state, "sub"), h.root, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	inContainer(t, h, "root-of-the-state-disk", nil)
	if err := unix.Unmount(h.root, unix.MNT_DETACH); err != nil {
		t.Fatal(err)
	}

	// The checks themselves, with a process of the same mount namespace.
	none := filepath.Join(h.dir, "none")
	err := errors.Join(Shared(h.root, os.Getpid()), Receives(h.root, os.Getpid()))
	if err != nil {
		t.Fatalf("a shared directory: %v", err)
	}
	if err = Shared(none, os.Getpid()); !errors.Is(err, ErrNotShared) {
		t.Errorf("no directory: %v", err)
	}
	if err = Receives(none, os.Getpid()); !errors.Is(err, ErrNotReceived) {
		t.Errorf("no directory: %v", err)
	}
	if err = unix.Mount("", h.dir, "", unix.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	if err = Shared(h.root, os.Getpid()); !errors.Is(err, ErrNotShared) {
		t.Errorf("a private directory: %v", err)
	}
	if err = Receives(h.root, os.Getpid()); !errors.Is(err, ErrNotReceived) {
		t.Errorf("a private directory: %v", err)
	}
}

// A disk that is mounted on the host while the container runs is the one the
// server gets, not the directory below it.
//
// Task: TASK-0584 AC-03
// SPEC-0017 D14
func TestRootHostMountsArrive(t *testing.T) {
	h := newSharedHost(t)
	mounted := false
	inContainer(t, h, "later-disk", func() {
		mounted = true
		later := filepath.Join(h.root, "later")
		tmpfsAt(t, later)
		if err := os.WriteFile(filepath.Join(later, "disk.txt"), []byte("disk"), 0o600); err != nil {
			t.Error(err)
		}
	})
	if !mounted {
		t.Fatal("the container was never ready")
	}
}

// The refused directories are those of the host. The container has its own
// directory at the same path, and only the host's says what a bind mount below a
// root really is.
//
// Task: TASK-0584 AC-03
// SPEC-0017 D14
func TestAttackRefusedDirectoriesOfTheHost(t *testing.T) {
	h := newSharedHost(t)
	tmpfsAt(t, h.secret)
	mkdir(t, filepath.Join(h.secret, "sub"), 0o755, 0, 0)
	hidden := filepath.Join(h.root, "hidden")
	if err := unix.Mount(h.secret, hidden, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(hidden, unix.MNT_DETACH) })
	inContainer(t, h, "refused-on-the-host", nil)
}

// Back from the container to the service of the host: its staging directory is
// private again, and what the container left does not block a server.
//
// Task: TASK-0584 AC-03
// SPEC-0017 D14
func TestRootFromTheContainerToTheService(t *testing.T) {
	h := newSharedHost(t)
	inContainer(t, h, "stage", nil)
	point := stagedOnHost(t, h)
	left, server := filepath.Dir(point), filepath.Base(filepath.Dir(point))

	s, err := New(h.config(0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(h.staging, unix.MNT_DETACH) })
	if on := mountInfo(t, "/proc/self/mountinfo", point); len(on) != 0 {
		t.Fatalf("the mount of the container is still there: %v", on)
	}
	if _, err = os.Lstat(left); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: %v", left, err)
	}
	if err = s.Reconcile(func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	m := mount(filepath.Join(h.root, "maps"), "/mnt/x", true)
	binds, skipped := s.Prepare(server, []*daemonv1.Mount{m}, unmoved(m), nil)
	if len(binds) != 1 || len(skipped) != 0 {
		t.Fatalf("staged %v, skipped %v", binds, skipped)
	}
	hasOptions(t, "/proc/self/mountinfo", binds[0].Source, []string{"ro", "nosuid", "nodev"}, nil)

	// A restart of the service keeps the staging points of running servers.
	if s, err = New(h.config(0)); err != nil {
		t.Fatal(err)
	}
	if on := mountInfo(t, "/proc/self/mountinfo", binds[0].Source); len(on) != 1 {
		t.Fatalf("after a restart: %v", on)
	}
	if err = s.Release(server); err != nil {
		t.Fatal(err)
	}
}
