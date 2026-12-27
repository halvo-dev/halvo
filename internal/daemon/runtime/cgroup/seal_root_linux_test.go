//go:build linux && halvo_root

package cgroup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/testfs"
)

// newContainer is a cgroup named like the one of a container, with the given
// cgroups below it, and a process in the last of them.
func newContainer(t *testing.T, below ...string) (path string, cmd *exec.Cmd) {
	t.Helper()
	path = filepath.Join(testfs.Cgroup(t), testID)
	dir := path
	for _, name := range append([]string{"."}, below...) {
		dir = filepath.Join(path, name)
		if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // a cgroup
			t.Fatal(err)
		}
	}
	return path, processIn(t, dir)
}

// processIn starts a process in a cgroup.
func processIn(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	f, err := os.Open(dir) //nolint:gosec // a cgroup
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	cmd := exec.CommandContext(t.Context(), "sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(f.Fd())}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// processes checks that exactly the given processes are in a cgroup.
func processes(t *testing.T, dir string, want ...string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.procs")) //nolint:gosec // a cgroup
	got := strings.Fields(string(b))
	slices.Sort(got)
	slices.Sort(want)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("processes %v, %v, want %v", got, err, want)
	}
}

func pidOf(cmd *exec.Cmd) string { return strconv.Itoa(cmd.Process.Pid) }

// opened is the cgroup of the container that pid belongs to, with a limit of
// names to read ahead.
func opened(t *testing.T, pid, names int) *container {
	t.Helper()
	c, err := open(pid, testID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	if c.names != maxNames {
		t.Errorf("names %d", c.names)
	}
	c.names = names
	return c
}

func countBelow(t *testing.T, path string) int {
	t.Helper()
	n := -1 // path itself
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if d.IsDir() {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func isSealed(t *testing.T, pid int, want bool) {
	t.Helper()
	if got, err := Sealed(t.Context(), pid, testID); err != nil || got != want {
		t.Errorf("Sealed = %v, %v, want %v", got, err, want)
	}
}

// Sealed asks for all of it: no cgroups below and a limit of 0 for them, no
// controller handed on, and root as the owner of every file.
// Task: TASK-0649 AC-01
func TestRootSealed(t *testing.T) {
	path, cmd := newContainer(t)
	pid := cmd.Process.Pid
	isSealed(t, pid, false) // no limit yet
	child := filepath.Join(path, "child")
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	do(os.Mkdir(child, 0o755)) //nolint:gosec // a cgroup
	limit := filepath.Join(path, "cgroup.max.descendants")
	do(os.WriteFile(limit, []byte("0"), 0))
	isSealed(t, pid, false)
	do(syscall.Rmdir(child))
	isSealed(t, pid, true)
	for _, owner := range [][2]int{{1000, 0}, {0, 1000}} {
		for _, name := range []string{".", "cgroup.procs", "cgroup.max.depth"} {
			do(os.Chown(filepath.Join(path, name), owner[0], owner[1]))
			isSealed(t, pid, false)
			do(Seal(t.Context(), pid, testID))
			isSealed(t, pid, true)
		}
	}
	for _, name := range []string{"../..", "..", "."} {
		do(os.WriteFile(filepath.Join(path, name, "cgroup.subtree_control"), []byte("+pids"), 0))
	}
	isSealed(t, pid, false)
	do(Own(t.Context(), pid, testID))
	isSealed(t, pid, true)
	if err := errors.Join(cmd.Process.Kill(), ignoreExit(cmd.Wait())); err != nil {
		t.Fatal(err)
	}
	isSealed(t, pid, true)
	if err := Seal(t.Context(), pid, testID); err != nil {
		t.Errorf("a container that has ended: %v", err)
	}
}

// Own sets the owner and the limit. The cgroups below stay with their
// processes, and it says that they are there.
// Task: TASK-0649 AC-03
func TestRootOwn(t *testing.T) {
	path, cmd := newContainer(t, "a", "a/b")
	pid := cmd.Process.Pid
	for _, name := range []string{".", "cgroup.procs", "a"} {
		if err := os.Chown(filepath.Join(path, name), 1000, 1000); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := Own(t.Context(), pid, testID); !errors.Is(err, ErrOccupied) {
			t.Fatalf("Own = %v", err)
		}
	}
	c := opened(t, pid, maxNames)
	if foreign, children, err := list(t.Context(), c.dir); err != nil || len(foreign) != 0 || !children {
		t.Errorf("foreign %v, children %v, %v", foreign, children, err)
	}
	if err := os.Mkdir(filepath.Join(path, "a/c"), 0o755); !errors.Is(err, syscall.EAGAIN) { //nolint:gosec // a cgroup
		t.Errorf("mkdir after Own: %v", err)
	}
	processes(t, filepath.Join(path, "a/b"), pidOf(cmd))
}

// Own ends with its context: it does not go through a long directory then, but
// the limit and the owner of the core files are set, and it says that there is
// something left.
// Task: TASK-0649 AC-03
func TestRootOwnEndsWithItsContext(t *testing.T) {
	path, cmd := newContainer(t)
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	// The files are spread over the batches.
	for i := range 3 * listBatch {
		if err := os.Mkdir(filepath.Join(path, "s"+strconv.Itoa(i)), 0o755); err != nil { //nolint:gosec // a cgroup
			t.Fatal(err)
		}
	}
	for _, e := range entries {
		if err := os.Chown(filepath.Join(path, e.Name()), 1000, 1000); err != nil {
			t.Fatal(err)
		}
	}
	c := opened(t, cmd.Process.Pid, maxNames)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if foreign, children, err := list(ended, c.dir); err != nil || !children || len(foreign) >= len(entries) {
		t.Errorf("%d of %d files, children %v, %v", len(foreign), len(entries), children, err)
	}
	if foreign, children, err := list(t.Context(), c.dir); err != nil || !children || len(foreign) != len(entries) {
		t.Errorf("with time: %d of %d files, children %v, %v", len(foreign), len(entries), children, err)
	}
	if err := Own(ended, cmd.Process.Pid, testID); !errors.Is(err, ErrOccupied) {
		t.Errorf("Own = %v", err)
	}
	if limit, err := read(c.dir, "cgroup.max.descendants"); err != nil || limit != "0" {
		t.Errorf("cgroup.max.descendants %q, %v", limit, err)
	}
	for _, name := range controls {
		var st syscall.Stat_t
		if err := syscall.Stat(filepath.Join(path, name), &st); err != nil || st.Uid != 0 || st.Gid != 0 {
			t.Errorf("%s belongs to %d:%d, %v", name, st.Uid, st.Gid, err)
		}
	}
	if err := Own(t.Context(), cmd.Process.Pid, testID); !errors.Is(err, ErrOccupied) {
		t.Errorf("Own with time = %v", err)
	}
	if foreign, _, err := list(t.Context(), c.dir); err != nil || len(foreign) != 0 {
		t.Errorf("not root's: %v, %v", foreign, err)
	}
}

// Without cgroups below, a directory is read to the end whatever the context
// says: it is short, and no answer would look like a good one.
// Task: TASK-0649 AC-03
func TestRootListIsCompleteWithoutCgroups(t *testing.T) {
	dir := t.TempDir()
	for i := range 3 * listBatch {
		name := filepath.Join(dir, strconv.Itoa(i))
		if err := errors.Join(os.WriteFile(name, nil, 0o600), os.Chown(name, 1000, 1000)); err != nil {
			t.Fatal(err)
		}
	}
	fd, err := unix.Open(dir, dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if foreign, children, err := list(ended, fd); err != nil || children || len(foreign) != 3*listBatch {
		t.Errorf("%d files, children %v, %v", len(foreign), children, err)
	}
}

func ignoreExit(err error) error {
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return nil
	}
	return err
}

// A round gets to every cgroup, side by side or nested, also if it reads only a
// few names ahead. The second one is for the cgroup that the first one has made
// itself, where the container's hands controllers on.
// Task: TASK-0649 AC-02
func TestRootSealRounds(t *testing.T) {
	var flat, nested []string
	for i := range 6 {
		name := "s" + strconv.Itoa(i)
		flat = append(flat, name, name+"/x")
		nested = append(nested, name, name+"/x", name+"/y")
	}
	nested = append(nested, "n", "n/n", "n/n/n", "n/n/n/n", "n/n/n/n/n", "n/n/n/n/n/n")
	for name, tc := range map[string]struct {
		below, controllers []string
		names, rounds      int
	}{
		"flat":          {flat, nil, 4, 1},
		"flat, one":     {flat, nil, 1, 1},
		"nested, plain": {nested, nil, 1, 1},
		// The two above the container's have to hand the controller down first.
		"nested":      {nested, []string{"../..", "..", ".", "s0", "n", "n/n", "n/n/n"}, 4, 2},
		"nested, one": {nested, []string{"../..", "..", ".", "s0", "n", "n/n", "n/n/n"}, 1, 2},
	} {
		t.Run(name, func(t *testing.T) { sealRounds(t, tc.below, tc.controllers, tc.names, tc.rounds) })
	}
}

func sealRounds(t *testing.T, below, controllers []string, names, want int) {
	path, cmd := newContainer(t, below...)
	pid := cmd.Process.Pid
	for _, name := range controllers {
		if err := os.WriteFile(filepath.Join(path, name, "cgroup.subtree_control"), []byte("+pids"), 0); err != nil {
			t.Fatal(err)
		}
	}
	c := opened(t, pid, names)
	if n := countBelow(t, path); n != len(below) {
		t.Fatalf("%d cgroups, want %d", n, len(below))
	}
	left, rounds := work(t, path), 0
	for ; left > 0; rounds++ {
		if err := c.clear(t.Context()); err != nil {
			t.Fatal(err)
		}
		if limit, err := read(c.dir, "cgroup.max.descendants"); len(controllers) > 0 && (err != nil || limit != "0") {
			t.Errorf("cgroup.max.descendants %q, %v", limit, err)
		}
		now := work(t, path)
		if now >= left {
			t.Fatalf("round %d: %d left, before %d", rounds, now, left)
		}
		left = now
	}
	if rounds != want {
		t.Errorf("%d rounds, want %d", rounds, want)
	}
	processes(t, path, pidOf(cmd))
	if err := Seal(t.Context(), pid, testID); err != nil {
		t.Fatal(err)
	}
	isSealed(t, pid, true)
}

// A cgroup that stays does not hold up the ones beside it, also if a round
// reads one name ahead. A process stays here because its cgroup is not the one
// that the round is told to work on.
// Task: TASK-0649 AC-02
func TestRootSealGoesOnAfterACgroupThatStays(t *testing.T) {
	path, cmd := newContainer(t)
	pids := []string{pidOf(cmd)}
	for i := range 8 {
		dir := filepath.Join(path, "s"+strconv.Itoa(i))
		if err := errors.Join(os.Mkdir(dir, 0o755), os.Mkdir(filepath.Join(dir, "x"), 0o755)); err != nil { //nolint:gosec // cgroups
			t.Fatal(err)
		}
		if i%2 == 0 {
			pids = append(pids, pidOf(processIn(t, dir)))
		}
	}
	c := opened(t, cmd.Process.Pid, 1)
	r := round{c: c}
	if err := r.enter(t.Context(), c.dir, ""); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.target.Close() }()
	if name, err := r.next(t.Context(), c.dir); err != nil || name == "" || r.names != 1 {
		t.Fatalf("%q, %d names read, %v", name, r.names, err)
	}
	c.path = filepath.Join(filepath.Dir(path), "other", testID)
	if err := c.clear(t.Context()); err != nil {
		t.Fatal(err)
	}
	processes(t, path, pids[0])
	for i, pid := range pids[1:] {
		processes(t, filepath.Join(path, "s"+strconv.Itoa(2*i)), pid)
	}
	if n := countBelow(t, path); n != 4 {
		t.Errorf("%d cgroups, want the 4 with a process", n)
	}
	c.path = path
	if err := c.clear(t.Context()); err != nil {
		t.Fatal(err)
	}
	processes(t, path, pids...)
	if n := countBelow(t, path); n != 0 {
		t.Errorf("%d cgroups left", n)
	}
}

// The kernel can give the number of a process that has ended to another one
// between the look at the list and the move. Only a process that is in the
// cgroup of the container moves.
// Task: TASK-0649 AC-02
func TestRootMoveChecksTheProcess(t *testing.T) {
	path, cmd := newContainer(t, "a")
	// One with the same ID at another place, and one of no container.
	twin, inTwin := newContainer(t, "a")
	outside := filepath.Dir(twin)
	inOutside := processIn(t, outside)
	c := opened(t, cmd.Process.Pid, maxNames)
	target, err := openFile(c.dir, "cgroup.procs", unix.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = target.Close() }()
	// The list of the kernel as it was before the numbers changed hands.
	dir := t.TempDir()
	list := strings.Join([]string{pidOf(inTwin), "0", pidOf(inOutside), pidOf(cmd), ""}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(list), 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(dir, dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	if _, err := c.move(t.Context(), fd, "cgroup.procs", target); err != nil {
		t.Fatal(err)
	}
	processes(t, path, pidOf(cmd))
	processes(t, filepath.Join(twin, "a"), pidOf(inTwin))
	processes(t, outside, pidOf(inOutside))
}
