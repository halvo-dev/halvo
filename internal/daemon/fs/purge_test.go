//go:build linux || darwin

package fs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// purgeEnv is a trusted parent directory holding the purge root "srv" and a
// sibling "outside" whose content must survive every purge.
type purgeEnv struct {
	dir     string // parent path
	parent  *os.File
	root    string // parent/srv
	outside string // parent/outside
	snap    string // snapshot of outside
}

const purgeRootName = "srv"

func newPurgeEnv(t testing.TB) *purgeEnv {
	t.Helper()
	dir := t.TempDir()
	e := &purgeEnv{dir: dir, root: filepath.Join(dir, purgeRootName), outside: filepath.Join(dir, "outside")}
	must(t, os.Mkdir(e.root, 0o750))
	must(t, os.MkdirAll(filepath.Join(e.outside, "dir"), 0o750))
	must(t, os.WriteFile(filepath.Join(e.outside, "target"), []byte("outside"), 0o600))
	must(t, os.WriteFile(filepath.Join(e.outside, "dir", "keep"), []byte("keep"), 0o600))
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	must(t, err)
	p := os.NewFile(uintptr(fd), dir)
	t.Cleanup(func() { _ = p.Close() })
	e.parent = p
	e.snap = snapshotTree(t, e.outside)
	return e
}

// snapshotTree lists a tree without following links (name, type, size,
// inode, link count, content of regular files).
func snapshotTree(t testing.TB, dir string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st unix.Stat_t
		if err = unix.Lstat(p, &st); err != nil {
			return err
		}
		line := fmt.Sprint(p, " ", st.Mode, " ", st.Size, " ", st.Ino, " ", st.Nlink)
		if d.Type().IsRegular() {
			b, rerr := readFixtureFile(p)
			if rerr != nil {
				return rerr
			}
			line += " " + string(b)
		}
		lines = append(lines, line)
		return nil
	})
	must(t, err)
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func (e *purgeEnv) checkOutside(t testing.TB) {
	t.Helper()
	if got := snapshotTree(t, e.outside); got != e.snap {
		t.Fatalf("outside changed:\n%s\nwant:\n%s", got, e.snap)
	}
	entries, err := os.ReadDir(e.dir)
	must(t, err)
	for _, entry := range entries {
		if entry.Name() != purgeRootName && entry.Name() != "outside" {
			t.Fatal("purge created an entry in the parent:", entry.Name())
		}
	}
}

func (e *purgeEnv) checkPurged(t testing.TB, keepRoot bool) {
	t.Helper()
	e.checkOutside(t)
	if !keepRoot {
		if _, err := os.Lstat(e.root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("root still present:", err)
		}
		return
	}
	entries, err := os.ReadDir(e.root)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("root not empty:", entries)
	}
}

// persist simulates the caller's durable store between steps.
func persist(t testing.TB, c PurgeCursor) PurgeCursor {
	t.Helper()
	b, err := c.MarshalBinary()
	must(t, err)
	if len(b) > PurgeCursorMaxBytes {
		t.Fatal("cursor too large", len(b))
	}
	var out PurgeCursor
	must(t, out.UnmarshalBinary(b))
	if out != c {
		t.Fatalf("cursor round trip %+v != %+v", out, c)
	}
	return out
}

// purgeSteps runs steps until done, persisting the cursor after each step.
func purgeSteps(t testing.TB, e *purgeEnv, c PurgeCursor, budget PurgeBudget, opts PurgeOptions) (PurgeCursor, int) {
	t.Helper()
	for steps := 1; steps < 1_000_000; steps++ {
		next, done, err := Purge(context.Background(), e.parent, purgeRootName, c, budget, opts)
		must(t, err)
		c = persist(t, next)
		if done {
			return c, steps
		}
	}
	t.Fatal("purge did not finish")
	return c, 0
}

func mkTree(t testing.TB, base string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(base, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o750))
		must(t, os.WriteFile(p, []byte(content), 0o600))
	}
}

// hostileTree builds the AC-54 entries that a non-root test can create.
func hostileTree(t testing.TB, e *purgeEnv) {
	t.Helper()
	r := e.root
	mkTree(t, r, map[string]string{
		".halvo-tmp/x":                        "tmp",
		"recovery/.halvo-write-0123abcd":      "temp record",
		"recovery/staging-01/world/level.dat": "staging",
		".halvo-purge-0/tenant":               "squatted flat name",
		"world/region/r.0.0.mca":              "region",
		"plugins/bad\\name":                   "invalid tenant path",
	})
	target := filepath.Join(e.outside, "target")
	must(t, os.Symlink("../../outside/target", filepath.Join(r, "world", "rel")))
	must(t, os.Symlink(target, filepath.Join(r, "abs")))
	must(t, os.Symlink(filepath.Join(e.outside, "dir"), filepath.Join(r, "dirlink")))
	must(t, os.Symlink("/etc/shadow", filepath.Join(r, "shadow")))
	must(t, os.Symlink("loop-b", filepath.Join(r, "loop-a")))
	must(t, os.Symlink("loop-a", filepath.Join(r, "loop-b")))
	must(t, os.Symlink("missing", filepath.Join(r, "dangling")))
	must(t, os.Symlink(".", filepath.Join(r, "world", "self")))
	must(t, os.Symlink("/", filepath.Join(r, "slash")))
	must(t, os.Link(target, filepath.Join(r, "hardlink")))
	must(t, unix.Mkfifo(filepath.Join(r, "fifo"), 0o600))
	must(t, unix.Mkfifo(filepath.Join(r, "world", "fifo"), 0o600))
	makeSocket(t, filepath.Join(r, "world", "sock"))
	// Mode-000 directories, nested, with content.
	locked := filepath.Join(r, "locked", "inner")
	mkTree(t, locked, map[string]string{"file": "x", "sub/file": "y"})
	must(t, os.Chmod(filepath.Join(locked, "sub"), 0))
	must(t, os.Chmod(locked, 0))
	must(t, os.Chmod(filepath.Join(r, "locked"), 0o200))
	// Depth 200 (beyond the tenant limit of 64 and the descriptor bound).
	deep := r
	for i := range 200 {
		deep = filepath.Join(deep, "d"+strconv.Itoa(i%10))
	}
	mkTree(t, deep, map[string]string{"bottom": "deep"})
	must(t, os.Symlink(target, filepath.Join(deep, "link")))
	must(t, unix.Mkfifo(filepath.Join(deep, "fifo"), 0o600))
}

// makeSocket creates a Unix socket at dest. sun_path is short (104 bytes on
// macOS), so Linux binds through the procfs link of the destination's
// directory descriptor and macOS binds below /tmp and renames (same volume).
func makeSocket(t testing.TB, dest string) {
	t.Helper()
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	must(t, err)
	defer func() { _ = unix.Close(fd) }()
	if runtime.GOOS == "linux" {
		dir, err := unix.Open(filepath.Dir(dest), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		must(t, err)
		defer func() { _ = unix.Close(dir) }()
		must(t, unix.Bind(fd, &unix.SockaddrUnix{Name: fmt.Sprintf("/proc/self/fd/%d/%s", dir, filepath.Base(dest))}))
		return
	}
	short, err := os.MkdirTemp("/tmp", "hp")
	must(t, err)
	defer func() { _ = os.Remove(short) }()
	sock := filepath.Join(short, "s")
	must(t, unix.Bind(fd, &unix.SockaddrUnix{Name: sock}))
	must(t, os.Rename(sock, dest))
}

func TestAttackPurgeHostileTree(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run("KeepRoot="+strconv.FormatBool(keep), func(t *testing.T) {
			e := newPurgeEnv(t)
			hostileTree(t, e)
			var shadow unix.Stat_t
			shadowErr := unix.Stat("/etc/shadow", &shadow)
			c, steps := purgeSteps(t, e, PurgeCursor{}, PurgeBudget{Entries: 50}, PurgeOptions{KeepRoot: keep})
			if steps < 2 {
				t.Fatal("budget of 50 entries not split into steps", steps)
			}
			e.checkPurged(t, keep)
			var again unix.Stat_t
			if againErr := unix.Stat("/etc/shadow", &again); (shadowErr == nil) != (againErr == nil) || again.Ino != shadow.Ino || again.Size != shadow.Size || again.Mtim != shadow.Mtim {
				t.Fatal("/etc/shadow changed")
			}
			// Idempotent after done (D64): the same cursor is done again.
			next, done, err := Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{}, PurgeOptions{KeepRoot: keep})
			must(t, err)
			if !done || next.rootRemoved != !keep {
				t.Fatal("second purge not done", next)
			}
			e.checkPurged(t, keep)
		})
	}
}

// TestPurgeKeepRootThenDeprovision models the D69 cut: KeepRoot leaves the
// empty root for quota.Deprovision; its final rmdir and a resumed purge
// with the contents-done cursor are both idempotent.
func TestPurgeKeepRootThenDeprovision(t *testing.T) {
	e := newPurgeEnv(t)
	mkTree(t, e.root, map[string]string{"a/b": "x"})
	var before unix.Stat_t
	must(t, unix.Lstat(e.root, &before))
	c, _ := purgeSteps(t, e, PurgeCursor{}, PurgeBudget{}, PurgeOptions{KeepRoot: true})
	var after unix.Stat_t
	must(t, unix.Lstat(e.root, &after))
	if before.Ino != after.Ino || before.Mode != after.Mode || !c.contentsDone || c.rootRemoved {
		t.Fatal("KeepRoot changed or removed the root", before, after, c)
	}
	must(t, unix.Rmdir(e.root)) // quota.Deprovision's final rmdir
	_, done, err := Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{}, PurgeOptions{KeepRoot: true})
	must(t, err)
	if !done {
		t.Fatal("contents-done cursor not done after Deprovision")
	}
	// A server ID that never had a directory is done untouched (D47).
	_, done, err = Purge(context.Background(), e.parent, "srv_unknown", PurgeCursor{}, PurgeBudget{}, PurgeOptions{})
	must(t, err)
	if !done {
		t.Fatal("missing root not done")
	}
	e.checkOutside(t)
}

func countFDs(t testing.TB) int {
	t.Helper()
	dir := "/dev/fd"
	if _, err := os.Stat("/proc/self/fd"); err == nil {
		dir = "/proc/self/fd"
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	return len(entries)
}

func TestPurgeDepth200BoundedDescriptors(t *testing.T) {
	e := newPurgeEnv(t)
	deep := e.root
	for range 200 {
		deep = filepath.Join(deep, "d")
	}
	mkTree(t, deep, map[string]string{"bottom": "x"})
	base := countFDs(t)
	peak, renames := 0, 0
	opts := PurgeOptions{hook: func(step string) error {
		peak = max(peak, countFDs(t))
		if step == "rename" {
			renames++
		}
		return nil
	}}
	purgeSteps(t, e, PurgeCursor{}, PurgeBudget{}, opts)
	e.checkPurged(t, false)
	// The root, at most purgeMaxDepth directories and the listing itself.
	if peak-base > fdsPerDirectory*(purgeMaxDepth+1)+2 {
		t.Fatal("descriptors not bounded:", base, peak)
	}
	if renames < 3 {
		t.Fatal("deep subtrees not flattened:", renames)
	}
}

func TestPurge100000Entries(t *testing.T) {
	e := newPurgeEnv(t)
	for d := range 100 {
		dir := filepath.Join(e.root, "d"+strconv.Itoa(d))
		must(t, os.Mkdir(dir, 0o750))
		for f := range 1000 {
			fd, err := unix.Open(filepath.Join(dir, strconv.Itoa(f)), unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
			must(t, err)
			must(t, unix.Close(fd))
		}
	}
	base := countFDs(t)
	peak := 0
	opts := PurgeOptions{hook: func(step string) error {
		if step == "rmdir" {
			peak = max(peak, countFDs(t))
		}
		return nil
	}}
	c, steps := purgeSteps(t, e, PurgeCursor{}, PurgeBudget{}, opts)
	e.checkPurged(t, false)
	if c.Visited() < 100100 || steps < 10 {
		t.Fatal("entry budget not applied", c.Visited(), steps)
	}
	if peak-base > 4 {
		t.Fatal("descriptors grew with entries:", base, peak)
	}
}

var errCrash = errors.New("injected crash")

// TestPurgeCrashAtEveryMutation crashes after the k-th mutation for every
// k, discards that step's cursor (it was never persisted) and resumes from
// the last persisted cursor to the same end state.
func TestPurgeCrashAtEveryMutation(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run("KeepRoot="+strconv.FormatBool(keep), func(t *testing.T) {
			for k := 1; ; k++ {
				e := newPurgeEnv(t)
				mkTree(t, e.root, map[string]string{".halvo-tmp/x": "t", "a/b/c": "c", "a/d": "d"})
				deep := filepath.Join(e.root, "deep")
				for range purgeMaxDepth + 4 {
					deep = filepath.Join(deep, "d")
				}
				mkTree(t, deep, map[string]string{"f": "f"})
				must(t, os.Symlink(filepath.Join(e.outside, "target"), filepath.Join(e.root, "a", "abs")))
				must(t, os.Chmod(filepath.Join(e.root, "a", "b"), 0))
				mutations, crashed := 0, false
				opts := PurgeOptions{KeepRoot: keep, hook: func(string) error {
					mutations++
					if mutations == k {
						crashed = true
						return errCrash
					}
					return nil
				}}
				persisted := PurgeCursor{}
				for !crashed {
					next, done, err := Purge(context.Background(), e.parent, purgeRootName, persisted, PurgeBudget{Entries: 5}, opts)
					if crashed {
						if !errors.Is(err, ErrIO) {
							t.Fatal("crash not reported", err)
						}
						break
					}
					must(t, err)
					persisted = persist(t, next)
					if done {
						break
					}
				}
				if !crashed {
					e.checkPurged(t, keep)
					if k < 10 {
						t.Fatal("too few mutations", k)
					}
					return
				}
				purgeSteps(t, e, persisted, PurgeBudget{Entries: 5}, PurgeOptions{KeepRoot: keep})
				e.checkPurged(t, keep)
			}
		})
	}
}

// TestPurgeCrashAfterFlatRename crashes right after the rename of a deep
// subtree and before its cursor (flatNext) is persisted: the flat name is
// found again below the root and the next name skips the taken one.
func TestPurgeCrashAfterFlatRename(t *testing.T) {
	e := newPurgeEnv(t)
	deep := e.root
	for range 2*purgeMaxDepth + 5 {
		deep = filepath.Join(deep, "d")
	}
	mkTree(t, deep, map[string]string{"f": "f"})
	crashes := 0
	opts := PurgeOptions{hook: func(step string) error {
		if step == "rename" && crashes < 2 {
			crashes++
			return errCrash
		}
		return nil
	}}
	persisted := PurgeCursor{}
	for range 2 {
		_, _, err := Purge(context.Background(), e.parent, purgeRootName, persisted, PurgeBudget{}, opts)
		wantError(t, err, ErrIO)
	}
	// Both renames happened (the second skipped the taken flat name).
	for _, n := range []string{"0", "1"} {
		if _, err := os.Lstat(filepath.Join(e.root, purgeFlatPrefix+n)); err != nil {
			t.Fatal("flat subtree missing after crash:", err)
		}
	}
	purgeSteps(t, e, persisted, PurgeBudget{}, opts)
	e.checkPurged(t, false)
}

func TestPurgeBudgets(t *testing.T) {
	e := newPurgeEnv(t)
	files := map[string]string{}
	for i := range 100 {
		files["f"+strconv.Itoa(i)] = "x"
	}
	mkTree(t, e.root, files)
	// Entry budget.
	c, done, err := Purge(context.Background(), e.parent, purgeRootName, PurgeCursor{}, PurgeBudget{Entries: 10}, PurgeOptions{})
	must(t, err)
	if done || c.Visited() != 10 {
		t.Fatal("entry budget", c.Visited(), done)
	}
	// Time budget with a virtual clock: each reading advances one second.
	now := time.Unix(0, 0)
	clock := func() time.Time { now = now.Add(time.Second); return now }
	before := c.Visited()
	c, done, err = Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{Duration: 3 * time.Second}, PurgeOptions{now: clock})
	must(t, err)
	if done || c.Visited()-before > 3 || c.Visited() == before {
		t.Fatal("time budget", c.Visited()-before)
	}
	// An already exhausted budget still makes progress.
	before = c.Visited()
	stuck := func() time.Time { now = now.Add(time.Hour); return now }
	c, _, err = Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{Duration: time.Nanosecond}, PurgeOptions{now: stuck})
	must(t, err)
	if c.Visited() != before+1 {
		t.Fatal("no progress under an exhausted budget", c.Visited()-before)
	}
	// A canceled context ends the step with the context error, no visit.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = Purge(ctx, e.parent, purgeRootName, c, PurgeBudget{}, PurgeOptions{})
	wantError(t, err, context.Canceled)
	for _, b := range []PurgeBudget{{Entries: -1}, {Duration: -1}, {Entries: purgeMaxEntries + 1}, {Duration: purgeMaxDuration + 1}} {
		_, _, err = Purge(context.Background(), e.parent, purgeRootName, c, b, PurgeOptions{})
		wantError(t, err, ErrInvalidArgument)
	}
	purgeSteps(t, e, c, PurgeBudget{}, PurgeOptions{})
	e.checkPurged(t, false)
}

func TestAttackPurgeForeignOrCorruptCursor(t *testing.T) {
	e := newPurgeEnv(t)
	mkTree(t, e.root, map[string]string{"a": "x", "b": "y", "c": "z"})
	c, _, err := Purge(context.Background(), e.parent, purgeRootName, PurgeCursor{}, PurgeBudget{Entries: 1}, PurgeOptions{})
	must(t, err)
	c = persist(t, c)
	unchanged := func() string { return snapshotTree(t, e.root) }
	snap := unchanged()

	// Another parent with the same root name.
	other := newPurgeEnv(t)
	mkTree(t, other.root, map[string]string{"keep": "keep"})
	otherSnap := snapshotTree(t, other.root)
	got, done, err := Purge(context.Background(), other.parent, purgeRootName, c, PurgeBudget{}, PurgeOptions{})
	wantError(t, err, ErrPurgeCursor)
	if done || got != c || snapshotTree(t, other.root) != otherSnap {
		t.Fatal("foreign parent cursor had an effect")
	}
	// Another name, another KeepRoot.
	must(t, os.Mkdir(filepath.Join(e.dir, "srv2"), 0o750))
	_, _, err = Purge(context.Background(), e.parent, "srv2", c, PurgeBudget{}, PurgeOptions{})
	wantError(t, err, ErrPurgeCursor)
	must(t, os.Remove(filepath.Join(e.dir, "srv2")))
	_, _, err = Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{}, PurgeOptions{KeepRoot: true})
	wantError(t, err, ErrPurgeCursor)
	if unchanged() != snap {
		t.Fatal("refused cursor had an effect")
	}
	// A replaced root (same name, other inode) is refused untouched.
	must(t, os.Rename(e.root, filepath.Join(e.outside, "moved")))
	must(t, os.Mkdir(e.root, 0o750))
	mkTree(t, e.root, map[string]string{"new": "new"})
	_, _, err = Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{}, PurgeOptions{})
	wantError(t, err, ErrPurgeCursor)
	if _, err = os.Stat(filepath.Join(e.root, "new")); err != nil {
		t.Fatal("replaced root touched", err)
	}

	// Corrupted encodings: every single-bit flip, truncations, extensions.
	b, err := c.MarshalBinary()
	must(t, err)
	for i := range b {
		for bit := range 8 {
			bad := bytes.Clone(b)
			bad[i] ^= 1 << bit
			var d PurgeCursor
			if d.UnmarshalBinary(bad) == nil {
				t.Fatal("bit flip accepted at", i, bit)
			}
		}
	}
	for n := 1; n < len(b); n++ {
		var d PurgeCursor
		wantError(t, d.UnmarshalBinary(b[:n]), ErrPurgeCursor)
	}
	var d PurgeCursor
	wantError(t, d.UnmarshalBinary(append(bytes.Clone(b), 0)), ErrPurgeCursor)
	wantError(t, d.UnmarshalBinary(make([]byte, PurgeCursorMaxBytes+1)), ErrPurgeCursor)
	must(t, d.UnmarshalBinary(nil))
	if !d.IsZero() {
		t.Fatal("empty encoding is not the zero cursor")
	}
}

func TestAttackPurgeNeverLeavesParent(t *testing.T) {
	e := newPurgeEnv(t)
	for _, name := range []string{"", ".", "..", "a/b", "../outside", "/etc", "x\x00", "x\\y", strings.Repeat("n", 256), "\xff"} {
		_, _, err := Purge(context.Background(), e.parent, name, PurgeCursor{}, PurgeBudget{}, PurgeOptions{})
		wantError(t, err, ErrInvalidArgument)
	}
	_, _, err := Purge(context.Background(), nil, purgeRootName, PurgeCursor{}, PurgeBudget{}, PurgeOptions{})
	wantError(t, err, ErrInvalidArgument)
	// The root as a symlink to a directory outside: refused, never followed.
	must(t, os.Remove(e.root))
	must(t, os.Symlink(filepath.Join(e.outside, "dir"), e.root))
	for _, keep := range []bool{false, true} {
		_, _, err = Purge(context.Background(), e.parent, purgeRootName, PurgeCursor{}, PurgeBudget{}, PurgeOptions{KeepRoot: keep})
		wantError(t, err, ErrSymlinkRefused)
	}
	must(t, os.Remove(e.root))
	// The root as a FIFO: refused without opening it.
	must(t, unix.Mkfifo(e.root, 0o600))
	_, _, err = Purge(context.Background(), e.parent, purgeRootName, PurgeCursor{}, PurgeBudget{}, PurgeOptions{})
	wantError(t, err, ErrNotRegular)
	must(t, os.Remove(e.root))
	// A parent that is not a directory.
	f, err := os.Open(filepath.Join(e.outside, "target"))
	must(t, err)
	defer func() { _ = f.Close() }()
	_, _, err = Purge(context.Background(), f, purgeRootName, PurgeCursor{}, PurgeBudget{}, PurgeOptions{})
	wantError(t, err, ErrInvalidArgument)
	e.checkOutside(t)
}

// TestAttackPurgeSwappedDirectory swaps a directory that the purge has entered
// (or is about to enter) for another one: the fd chain detects the swap and
// the purge refuses without touching the swapped-in directory.
func TestAttackPurgeSwappedDirectory(t *testing.T) {
	t.Run("before rmdir", func(t *testing.T) {
		e := newPurgeEnv(t)
		mkTree(t, e.root, map[string]string{"a/f1": "1", "a/f2": "2"})
		swapped := false
		opts := PurgeOptions{hook: func(step string) error {
			if step == "unlink" && !swapped {
				swapped = true
				must(t, os.Rename(filepath.Join(e.root, "a"), filepath.Join(e.root, "a-moved")))
				mkTree(t, e.root, map[string]string{"a/victim": "victim"})
			}
			return nil
		}}
		_, _, err := purgeUntilError(e, opts)
		wantError(t, err, ErrIdentityUnproven)
		if b, err := readFixtureFile(filepath.Join(e.root, "a", "victim")); err != nil || string(b) != "victim" {
			t.Fatal("swapped-in directory touched", err)
		}
	})
	t.Run("between stat and open", func(t *testing.T) {
		e := newPurgeEnv(t)
		mkTree(t, e.root, map[string]string{"b/f": "1"})
		must(t, os.Chmod(filepath.Join(e.root, "b"), 0o400))
		opts := PurgeOptions{hook: func(step string) error {
			if step == "chmod" {
				must(t, os.Rename(filepath.Join(e.root, "b"), filepath.Join(e.root, "b-moved")))
				mkTree(t, e.root, map[string]string{"b/victim": "victim"})
			}
			return nil
		}}
		_, _, err := purgeUntilError(e, opts)
		wantError(t, err, ErrIdentityUnproven)
		if b, err := readFixtureFile(filepath.Join(e.root, "b", "victim")); err != nil || string(b) != "victim" {
			t.Fatal("swapped-in directory touched", err)
		}
	})
}

func purgeUntilError(e *purgeEnv, opts PurgeOptions) (PurgeCursor, bool, error) {
	c := PurgeCursor{}
	for {
		next, done, err := Purge(context.Background(), e.parent, purgeRootName, c, PurgeBudget{}, opts)
		if err != nil || done {
			return next, done, err
		}
		c = next
	}
}

// fdsPerDirectory is the descriptors one open directory stream holds: the
// Go runtime on macOS lists through fdopendir on a duplicate.
var fdsPerDirectory = map[bool]int{true: 2, false: 1}[runtime.GOOS == "darwin"]
