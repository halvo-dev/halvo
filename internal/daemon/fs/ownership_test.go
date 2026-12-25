//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	iofs "io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// foreignOwner differs from the IDs of every file the test process creates,
// so every entry needs a repair. The recorder below stands in for fchown,
// which an unprivileged test cannot perform.
func foreignOwner() Owner {
	o := testOwner()
	return Owner{UID: o.UID + 1, GID: o.GID + 1}
}

// chownRecord replaces the fchown seam and records the identity of every
// pinned inode the walk would change; fail names identities whose change
// fails.
type chownRecord struct {
	mu   sync.Mutex
	seen map[Identity]Owner
	fail map[Identity]bool
}

func recordChown(t *testing.T) *chownRecord {
	t.Helper()
	rec := &chownRecord{seen: map[Identity]Owner{}, fail: map[Identity]bool{}}
	fchown = func(fd int, o Owner) error {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if rec.fail[identityOf(st)] {
			return unix.EPERM
		}
		rec.seen[identityOf(st)] = o
		return nil
	}
	t.Cleanup(func() { fchown = chownFD })
	return rec
}

func (c *chownRecord) changed(id Identity) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.seen[id]
	return ok
}

func (c *chownRecord) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.seen)
}

func lidentity(t testing.TB, name string) Identity {
	t.Helper()
	var st unix.Stat_t
	must(t, unix.Lstat(name, &st))
	return identityOf(st)
}

// outsideIdentities lists every inode of an outside tree, the tree itself
// included.
func outsideIdentities(t testing.TB, dir string) []Identity {
	t.Helper()
	var out []Identity
	must(t, filepath.WalkDir(dir, func(name string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		out = append(out, lidentity(t, name))
		return nil
	}))
	return out
}

func assertOutsideUnchanged(t testing.TB, rec *chownRecord, outside []Identity) {
	t.Helper()
	for _, id := range outside {
		if rec.changed(id) {
			t.Fatalf("an inode outside the root was changed: %s", id)
		}
	}
}

// chownTree hands every entry below dir, dir included, to uid:gid without
// following a link (os.Root refuses a path that leaves dir).
func chownTree(t testing.TB, dir string, uid, gid int) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { must(t, root.Close()) }()
	must(t, iofs.WalkDir(root.FS(), ".", func(name string, _ iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return root.Lchown(name, uid, gid)
	}))
}

func writeTree(t testing.TB, dir string, files ...string) {
	t.Helper()
	for _, name := range files {
		p := filepath.Join(dir, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0750))
		must(t, os.WriteFile(p, []byte(name), 0600))
	}
}

// Task: TASK-0621 AC-01
func TestRepairOwnershipChangesEveryEntry(t *testing.T) {
	r, dir := fixture(t, Config{Options: Options{Owner: foreignOwner()}})
	writeTree(t, dir, "server.jar", "world/level.dat", "world/region/r.0.0.mca", "plugins/a/config.yml")
	must(t, os.Mkdir(filepath.Join(dir, "empty"), 0700))
	rec := recordChown(t)
	report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	must(t, err)
	names := []string{".", "server.jar", "world", "world/level.dat", "world/region", "world/region/r.0.0.mca", "plugins", "plugins/a", "plugins/a/config.yml", "empty"}
	for _, name := range names {
		id := lidentity(t, filepath.Join(dir, name))
		if got, ok := rec.seen[id]; !ok || got != foreignOwner() {
			t.Errorf("%s: owner %v (changed %t), want %v", name, got, ok, foreignOwner())
		}
	}
	if report.Changed != int64(len(names)) || report.Entries != int64(len(names)-1) || report.Untouched() != 0 || rec.count() != len(names) {
		t.Fatalf("report %+v, %d changes", report, rec.count())
	}
}

// Task: TASK-0621 AC-04
func TestRepairOwnershipLeavesCorrectOwners(t *testing.T) {
	r, dir := fixture(t, Config{})
	writeTree(t, dir, "server.jar", "world/level.dat")
	if os.Geteuid() == 0 { // testOwner is not root: hand the tree to it
		chownTree(t, dir, testOwner().UID, testOwner().GID)
	}
	rec := recordChown(t)
	report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	must(t, err)
	if report.Changed != 0 || report.Entries != 3 || report.Untouched() != 0 || rec.count() != 0 {
		t.Fatalf("report %+v, %d changes", report, rec.count())
	}
}

// Task: TASK-0621 AC-02
// TestAttackOwnershipLinks: symlinks to host paths (file, directory and an
// absolute one), a hard link to a file outside the root, in-root hard links
// and a FIFO are never changed and never followed.
func TestAttackOwnershipLinks(t *testing.T) {
	r, dir := fixture(t, Config{Options: Options{Owner: foreignOwner()}})
	outside := outsideTree(t)
	writeTree(t, dir, "inside", "pair-a")
	must(t, os.Symlink(filepath.Join(outside, "marker"), filepath.Join(dir, "file-link")))
	must(t, os.Symlink(filepath.Join(outside, "sub"), filepath.Join(dir, "dir-link")))
	must(t, os.Symlink(outside, filepath.Join(dir, "absolute")))
	must(t, os.Link(filepath.Join(outside, "created"), filepath.Join(dir, "hardlink")))
	must(t, os.Link(filepath.Join(dir, "pair-a"), filepath.Join(dir, "pair-b")))
	must(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0600))
	before := snapshot(t, outside)
	ids := outsideIdentities(t, outside)
	rec := recordChown(t)
	report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	must(t, err)
	assertOutsideUnchanged(t, rec, ids)
	assertSnapshot(t, outside, before)
	for _, name := range []string{"file-link", "dir-link", "absolute", "hardlink", "pair-a", "pair-b", "fifo"} {
		if rec.changed(lidentity(t, filepath.Join(dir, name))) {
			t.Errorf("%s was changed", name)
		}
	}
	if !rec.changed(lidentity(t, filepath.Join(dir, "inside"))) {
		t.Error("the singly linked file was not repaired")
	}
	want := OwnershipReport{Entries: 8, Changed: 2, Symlinks: 3, Hardlinks: 3, Special: 1}
	if report != want {
		t.Fatalf("report %+v, want %+v", report, want)
	}
}

// swapOpen replaces the entry name, after its stat and before its checked
// open, by the result of replace (one shot), then opens as RepairOwnership
// does.
func swapOpen(t *testing.T, target string, replace func(parent *os.File)) {
	t.Helper()
	done := false
	openOwned = func(parent *os.File, name string, st unix.Stat_t) (*os.File, error) {
		if name == target && !done {
			done = true
			replace(parent)
		}
		return openTreeFile(parent, name, st)
	}
	t.Cleanup(func() { openOwned = openTreeFile })
}

// Task: TASK-0621 AC-02
// TestAttackOwnershipSwapBeforeOpen is the deterministic TOCTOU case: an
// entry replaced between its stat and its open by a symlink to the host (a
// file and a directory) or by a hard link to an outside file is skipped as
// raced; nothing outside changes and the replaced directory is not entered.
func TestAttackOwnershipSwapBeforeOpen(t *testing.T) {
	outside := outsideTree(t)
	for _, tc := range []struct {
		name, entry string
		replace     func(t *testing.T, dir string)
	}{
		{"file by symlink", "victim", func(t *testing.T, dir string) {
			must(t, os.Remove(filepath.Join(dir, "victim")))
			must(t, os.Symlink(filepath.Join(outside, "marker"), filepath.Join(dir, "victim")))
		}},
		{"directory by symlink", "world", func(t *testing.T, dir string) {
			must(t, os.Rename(filepath.Join(dir, "world"), filepath.Join(dir, "world-moved")))
			must(t, os.Symlink(filepath.Join(outside, "sub"), filepath.Join(dir, "world")))
		}},
		{"file by outside hard link", "victim", func(t *testing.T, dir string) {
			must(t, os.Remove(filepath.Join(dir, "victim")))
			must(t, os.Link(filepath.Join(outside, "moved"), filepath.Join(dir, "victim")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, dir := fixture(t, Config{Options: Options{Owner: foreignOwner()}})
			writeTree(t, dir, "victim", "world/level.dat")
			ids := outsideIdentities(t, outside)
			rec := recordChown(t)
			swapOpen(t, tc.entry, func(*os.File) { tc.replace(t, dir) })
			report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
			must(t, err)
			assertOutsideUnchanged(t, rec, ids)
			if report.Raced != 1 {
				t.Fatalf("report %+v, want one raced entry", report)
			}
		})
	}
}

// Task: TASK-0621 AC-02
// TestAttackOwnershipRacingSwap: a goroutine keeps exchanging an in-root
// directory and an in-root file with symlinks to the host while passes run;
// no pass ever changes an outside inode.
func TestAttackOwnershipRacingSwap(t *testing.T) {
	r, dir := fixture(t, Config{Options: Options{Owner: foreignOwner()}})
	outside := outsideTree(t)
	writeTree(t, dir, "live/marker", "live/sub/keep", "file")
	must(t, os.Symlink(outside, filepath.Join(dir, "park")))
	must(t, os.Symlink(filepath.Join(outside, "marker"), filepath.Join(dir, "park-file")))
	ids := outsideIdentities(t, outside)
	before := snapshot(t, outside)
	rec := recordChown(t)
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			for _, pair := range [][2]string{{"live", "park"}, {"file", "park-file"}} {
				if err := exchangeEntries(filepath.Join(dir, pair[0]), filepath.Join(dir, pair[1])); err != nil {
					done <- err
					return
				}
			}
		}
	}()
	var total OwnershipReport
	for range 200 {
		report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
		if err != nil {
			close(stop)
			t.Fatal(err, <-done)
		}
		total.Changed += report.Changed
		total.Raced += report.Raced
		total.Symlinks += report.Symlinks
	}
	close(stop)
	must(t, <-done)
	assertOutsideUnchanged(t, rec, ids)
	assertSnapshot(t, outside, before)
	if total.Changed == 0 || total.Symlinks == 0 {
		t.Fatalf("the race never reached the walk: %+v", total)
	}
}

// Task: TASK-0621 AC-02
// The negative case of the task: a root beyond the configured entry bound
// stops with a bounded ErrLimitExceeded, as does an explicit bound; an
// expired or canceled context stops the pass; invalid limits are refused.
func TestRepairOwnershipBounds(t *testing.T) {
	r, dir := fixture(t, Config{Options: Options{Owner: foreignOwner()}, Limits: Limits{WalkEntries: 20}})
	for i := range 50 {
		writeTree(t, dir, "many/"+strconv.Itoa(i))
	}
	rec := recordChown(t)
	ctx := context.Background()
	report, err := r.RepairOwnership(ctx, OwnershipLimits{})
	wantError(t, err, ErrLimitExceeded)
	if report.Entries != 21 || report.Changed > 21 {
		t.Fatalf("configured bound: %+v", report)
	}
	report, err = r.RepairOwnership(ctx, OwnershipLimits{MaxEntries: 5})
	wantError(t, err, ErrLimitExceeded)
	if report.Entries != 6 {
		t.Fatalf("explicit bound: %+v", report)
	}
	r2, dir2 := fixture(t, Config{Options: Options{Owner: foreignOwner()}})
	writeTree(t, dir2, "a/b")
	expired, cancel := context.WithDeadline(ctx, time.Unix(1, 0))
	defer cancel()
	_, err = r2.RepairOwnership(expired, OwnershipLimits{})
	wantError(t, err, context.DeadlineExceeded)
	canceled, cancel2 := context.WithCancel(ctx)
	cancel2()
	_, err = r2.RepairOwnership(canceled, OwnershipLimits{})
	wantError(t, err, context.Canceled)
	for _, lim := range []OwnershipLimits{{MaxEntries: -1}, {MaxDuration: -1}} {
		_, err = r2.RepairOwnership(ctx, lim)
		wantError(t, err, ErrInvalidArgument)
	}
	if rec.changed(lidentity(t, filepath.Join(dir2, "a"))) {
		t.Fatal("a stopped pass changed an entry")
	}
}

// Task: TASK-0621
// Review finding: a pass canceled between an entry's checked open and its
// change returns context.Canceled and changes nothing more, that entry
// included: the context is checked again right before every fchown. Both
// kinds of changed entry, a regular file and a directory.
func TestReviewOwnershipCancelBeforeMutation(t *testing.T) {
	for _, target := range []string{"victim", "world"} {
		t.Run(target, func(t *testing.T) {
			r, dir := fixture(t, Config{Options: Options{Owner: foreignOwner()}})
			writeTree(t, dir, "victim", "world/level.dat")
			rec := recordChown(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			before := -1
			openOwned = func(parent *os.File, name string, st unix.Stat_t) (*os.File, error) {
				if name == target && before < 0 {
					before = rec.count()
					cancel()
				}
				return openTreeFile(parent, name, st)
			}
			t.Cleanup(func() { openOwned = openTreeFile })
			report, err := r.RepairOwnership(ctx, OwnershipLimits{})
			wantError(t, err, context.Canceled)
			if before < 0 {
				t.Fatalf("the pass never opened %s", target)
			}
			if rec.changed(lidentity(t, filepath.Join(dir, target))) {
				t.Fatalf("%s was changed after the cancellation", target)
			}
			if rec.count() != before || report.Changed != int64(before) {
				t.Fatalf("report %+v, %d changes, %d before the cancellation", report, rec.count(), before)
			}
		})
	}
}

// A failed chown of one entry is counted and the pass continues; the depth
// bound repairs a directory at the bound but does not enter it.
func TestRepairOwnershipFailuresAndDepth(t *testing.T) {
	r, dir := fixture(t, Config{Options: Options{Owner: foreignOwner()}, Limits: Limits{Depth: 3}})
	writeTree(t, dir, "a/b/c/d/file", "stuck", "z")
	rec := recordChown(t)
	rec.fail[lidentity(t, filepath.Join(dir, "stuck"))] = true
	report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	must(t, err)
	for _, name := range []string{".", "a", "a/b", "a/b/c", "z"} {
		if !rec.changed(lidentity(t, filepath.Join(dir, name))) {
			t.Errorf("%s not repaired", name)
		}
	}
	for _, name := range []string{"stuck", "a/b/c/d", "a/b/c/d/file"} {
		if rec.changed(lidentity(t, filepath.Join(dir, name))) {
			t.Errorf("%s changed", name)
		}
	}
	if report.Failed != 1 || report.Deep != 1 || report.Changed != 5 {
		t.Fatalf("report %+v", report)
	}
}

// A filesystem at its free reserve refuses the pass before any change, as
// it refuses Chmod (S-06).
func TestRepairOwnershipFreeReserve(t *testing.T) {
	r, dir := fixture(t, Config{Options: Options{Owner: foreignOwner(), MinFreeBytes: math.MaxInt64}})
	writeTree(t, dir, "file")
	rec := recordChown(t)
	report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	wantError(t, err, ErrNoSpace)
	if rec.count() != 0 || report != (OwnershipReport{}) {
		t.Fatalf("a refused pass changed entries: %+v", report)
	}
}

// A restore fence refuses the pass before any change; so does a closed root.
func TestRepairOwnershipFencedAndClosed(t *testing.T) {
	g := NewRepairGate()
	r, dir := fixture(t, Config{Gate: g, Options: Options{Owner: foreignOwner()}})
	writeTree(t, dir, "file")
	rec := recordChown(t)
	o, err := g.AcquireFence(context.Background(), "chown-fence", r)
	must(t, err)
	_, err = r.RepairOwnership(context.Background(), OwnershipLimits{})
	wantError(t, err, ErrFenced)
	o.Release()
	other, err := New(context.Background(), dir, Config{QuotaBytes: 8 << 20, Gate: g, Options: Options{Owner: foreignOwner(), MinFreeBytes: 1}})
	must(t, err)
	must(t, other.Close(context.Background()))
	_, err = other.RepairOwnership(context.Background(), OwnershipLimits{})
	wantError(t, err, ErrClosed)
	if rec.count() != 0 {
		t.Fatal("a refused pass changed an entry")
	}
	var fe *Error
	if !errors.As(err, &fe) || fe.Op != "chown" || fe.Path != "." {
		t.Fatalf("unsanitized error %v", err)
	}
}
