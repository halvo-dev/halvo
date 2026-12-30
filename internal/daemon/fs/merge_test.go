//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// mergeEnv is a root with a recovery area, a denylist source and one staging
// directory.
type mergeEnv struct {
	r   *Root
	dir string
	m   *memManifest
	rec TempRecord
}

func newMergeEnv(t testing.TB) *mergeEnv {
	t.Helper()
	dir, m := t.TempDir(), newManifest()
	src := NewDenylistSource()
	src.Set(nil)
	r, _ := recoveryFixture(t, dir, m, Config{QuotaBytes: 64 << 20, Denylist: src})
	e := &mergeEnv{r: r, dir: dir, m: m}
	e.staging(t)
	return e
}

func (e *mergeEnv) staging(t testing.TB) {
	t.Helper()
	rec, err := e.r.CreateStaging(context.Background(), "extract-merge")
	must(t, err)
	e.rec = rec
}

// stage writes the staged entries: "dir/" or "file=content".
func (e *mergeEnv) stage(t testing.TB, entries ...string) {
	t.Helper()
	ctx := context.Background()
	for _, s := range entries {
		if d, ok := strings.CutSuffix(s, "/"); ok {
			must(t, e.r.StagingMkdirAll(ctx, e.rec, d, 0))
			continue
		}
		name, content, _ := strings.Cut(s, "=")
		if p := path.Dir(name); p != "." {
			must(t, e.r.StagingMkdirAll(ctx, e.rec, p, 0))
		}
		must(t, e.r.StagingCreate(ctx, e.rec, name, strings.NewReader(content), int64(len(content)), 0))
	}
}

// live writes the same notation below the root.
func (e *mergeEnv) live(t testing.TB, entries ...string) {
	t.Helper()
	ctx := context.Background()
	for _, s := range entries {
		if d, ok := strings.CutSuffix(s, "/"); ok {
			must(t, e.r.MkdirAll(ctx, d, 0))
			continue
		}
		name, content, _ := strings.Cut(s, "=")
		if p := path.Dir(name); p != "." {
			must(t, e.r.MkdirAll(ctx, p, 0))
		}
		must(t, e.r.WriteFile(ctx, name, strings.NewReader(content), int64(len(content)), 0))
	}
}

func (e *mergeEnv) merge(dest string) (MergeResult, error) {
	return e.r.MergeStaging(context.Background(), e.rec, dest, nil, nil)
}

// finish removes what the merge left in staging and checks that the
// incremental accounting equals a new scan of the whole tree.
func (e *mergeEnv) finish(t testing.TB) {
	t.Helper()
	for range 100 {
		done, err := e.r.RemoveRecovery(context.Background(), e.rec)
		must(t, err)
		if done {
			if left := names(t, recoveryPath(e.dir)); len(left) != 0 || e.m.count() != 0 {
				t.Fatalf("recovery area not empty: %v, %d records", left, e.m.count())
			}
			_, counted, _ := e.r.UsageState()
			scanned, err := e.r.DiskUsage(context.Background())
			must(t, err)
			if counted != scanned {
				t.Fatalf("usage counted %d, scanned %d", counted, scanned)
			}
			return
		}
	}
	t.Fatal("cleanup does not finish")
}

// reconcile counts what a test changed behind the root's back, as the daemon
// does for a container's writes.
func (e *mergeEnv) reconcile(t testing.TB) {
	t.Helper()
	_, err := e.r.DiskUsage(context.Background())
	must(t, err)
}

func (e *mergeEnv) content(t testing.TB, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.dir, name)) //nolint:gosec // a fixture path
	must(t, err)
	return string(b)
}

func wantMerge(t testing.TB, got MergeResult, published, conflicts, denied int64) {
	t.Helper()
	if want := (MergeResult{Published: published, Conflicts: conflicts, Denied: denied}); got != want {
		t.Fatalf("merge = %+v, want %+v", got, want)
	}
}

// Missing entries are created, a missing directory arrives with its whole
// subtree by one rename, an existing directory is entered, and an existing
// file is replaced.
//
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestMergeStaging(t *testing.T) {
	for _, dest := range []string{".", "srv", "srv/deep"} {
		t.Run(dest, func(t *testing.T) {
			e := newMergeEnv(t)
			at := func(name string) string { return path.Join(dest, name) }
			e.live(t, at("plugins/config.yml")+"=old and longer than the new one", at("plugins/keep.yml")+"=keep", at("world/level.dat")+"=level", at("top.txt")+"=old")
			e.stage(t, "plugins/config.yml=new", "plugins/new.yml=n", "plugins/empty/", "lib/a/b.jar=jar", "lib/c.jar=c", "top.txt=new", "world/")
			lib := statIdentity(t, recoveryPath(e.dir, e.rec.Name, "lib"))
			var reports []MergeProgress
			got, err := e.r.MergeStaging(context.Background(), e.rec, dest, nil, func(p MergeProgress) { reports = append(reports, p) })
			must(t, err)
			// lib with its subtree is one publication, world exists already.
			wantMerge(t, got, 5, 0, 0)
			if len(reports) == 0 || reports[len(reports)-1] != got {
				t.Fatalf("reports %+v, result %+v", reports, got)
			}
			for name, want := range map[string]string{"plugins/config.yml": "new", "plugins/new.yml": "n", "plugins/keep.yml": "keep", "lib/a/b.jar": "jar", "lib/c.jar": "c", "top.txt": "new", "world/level.dat": "level"} {
				if c := e.content(t, at(name)); c != want {
					t.Errorf("%s = %q, want %q", name, c, want)
				}
			}
			if statIdentity(t, filepath.Join(e.dir, at("lib"))) != lib {
				t.Error("a missing directory was not moved as a whole")
			}
			if info, err := e.r.Stat(context.Background(), at("plugins/empty")); err != nil || !info.IsDir() {
				t.Error("empty directory", err)
			}
			e.finish(t)
		})
	}
}

// The staging tree is walked depth first in byte order, whatever order the
// filesystem lists it in.
//
// AC: SPEC-0003 AC-53
func TestMergeOrder(t *testing.T) {
	e := newMergeEnv(t)
	e.live(t, "b/", "a.d/", "a/")
	e.stage(t, "b/2=x", "b/10=x", "a.d/x=x", "a/z=x", "Z=x", "a-=x", "é=x")
	var order []string
	_, err := e.r.MergeStaging(context.Background(), e.rec, ".", func(rel string) bool { order = append(order, rel); return false }, nil)
	must(t, err)
	if want := []string{"Z", "a/z", "a-", "a.d/x", "b/10", "b/2", "é"}; !slices.Equal(order, want) {
		t.Fatalf("order %q, want %q", order, want)
	}
	e.finish(t)
}

// Whatever is neither a directory for a directory nor a plain file for a
// file is a conflict: it stays as it was, and the staged entry is counted
// with everything below it. Nothing is written through a link.
//
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestAttackMergeConflicts(t *testing.T) {
	e := newMergeEnv(t)
	outside := outsideTree(t)
	before := snapshot(t, outside)
	e.live(t, "srv/", "srv/file-for-dir=file", "srv/dir-for-file/keep=keep", "srv/linked=linked", "srv/archive.zip=archive", "srv/ok=old")
	at := func(name string) string { return filepath.Join(e.dir, "srv", name) }
	must(t, os.Symlink(outside, at("link-dir")))
	must(t, os.Symlink(filepath.Join(outside, "marker"), at("link-file")))
	must(t, os.Symlink("ok", at("link-inside")))
	must(t, os.Symlink("nowhere", at("link-dangling")))
	must(t, os.Link(at("linked"), at("linked-alias")))
	must(t, unix.Mkfifo(at("fifo"), 0o600))
	must(t, unix.Mkfifo(at("fifo-dir"), 0o600))
	e.stage(t,
		"file-for-dir/a=x", "file-for-dir/b/c=x", // 4 staged entries
		"dir-for-file=x",
		"link-dir/marker=x", "link-dir/sub/keep=x", // 4
		"link-file=x", "link-inside=x", "link-dangling=x", "linked=x", "fifo=x",
		"fifo-dir/", "archive.zip=x", "ok=new")
	e.reconcile(t)
	got, err := e.r.MergeStaging(context.Background(), e.rec, "srv", func(rel string) bool { return rel == "archive.zip" }, nil)
	must(t, err)
	wantMerge(t, got, 1, 4+1+4+5+1+1, 0)
	assertSnapshot(t, outside, before)
	for name, want := range map[string]string{"file-for-dir": "file", "dir-for-file/keep": "keep", "linked": "linked", "linked-alias": "linked", "archive.zip": "archive", "ok": "new"} {
		if c := e.content(t, "srv/"+name); c != want {
			t.Errorf("%s = %q, want %q", name, c, want)
		}
	}
	for name, want := range map[string]string{"link-dir": outside, "link-file": filepath.Join(outside, "marker"), "link-inside": "ok", "link-dangling": "nowhere"} {
		if target, err := os.Readlink(at(name)); err != nil || target != want {
			t.Errorf("%s → %q, %v", name, target, err)
		}
	}
	for _, name := range []string{"fifo", "fifo-dir"} {
		if info, err := os.Lstat(at(name)); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Errorf("%s was replaced: %v", name, err)
		}
	}
	e.finish(t)
}

// The destination must be an existing directory reached without a link, and
// the record must prove the staging directory; otherwise nothing changes.
//
// AC: SPEC-0003 AC-53
func TestAttackMergeDestination(t *testing.T) {
	e := newMergeEnv(t)
	outside := outsideTree(t)
	before := snapshot(t, outside)
	e.live(t, "file=x", "locked/", "real/sub/")
	must(t, os.Symlink(outside, filepath.Join(e.dir, "link")))
	must(t, os.Symlink("real", filepath.Join(e.dir, "alias")))
	d, err := CompileDenylist([]string{"/locked/"})
	must(t, err)
	setDenylist(e.r, d)
	e.stage(t, "a=x")
	e.reconcile(t)
	for dest, want := range map[string]error{
		"missing": ErrNotFound, "file": ErrNotRegular, "link": ErrSymlinkRefused, "link/sub": ErrSymlinkRefused, "alias/sub": ErrSymlinkRefused,
		"locked": ErrDenied, "": ErrInvalidPath, "../x": ErrOutsideRoot, "/etc": ErrOutsideRoot, ".halvo-tmp": ErrInvalidPath,
	} {
		got, err := e.merge(dest)
		if !errors.Is(err, want) || got != (MergeResult{}) {
			t.Errorf("%q: %+v, %v, want %v", dest, got, err, want)
		}
	}
	foreign := e.rec
	foreign.ID = "1:1"
	if got, err := e.r.MergeStaging(context.Background(), foreign, "real", nil, nil); !errors.Is(err, ErrIdentityUnproven) || got != (MergeResult{}) {
		t.Errorf("foreign record: %+v, %v", got, err)
	}
	assertSnapshot(t, outside, before)
	if left := names(t, filepath.Join(e.dir, "real")); !slices.Equal(left, []string{"sub"}) {
		t.Error("a refused merge wrote", left)
	}
	e.finish(t)
}

// A denied target is left out and counted, also inside a directory that does
// not exist yet: its allowed neighbors arrive. A list that is not loaded
// refuses the merge.
//
// AC: SPEC-0003 AC-53
// AC: SPEC-0014 AC-03
func TestAttackMergeDenied(t *testing.T) {
	compile := func(patterns ...string) *Denylist {
		d, err := CompileDenylist(patterns)
		must(t, err)
		return d
	}
	staged := []string{"new/a/secret.yml=x", "new/a/ok.yml=ok", "new/b/ok.yml=ok", "keys/id=x", "keys/sub/id=x", "server.properties=new", "ok=ok"}
	list := compile("secret.yml", "/srv/keys/", "/srv/server.properties")

	e := newMergeEnv(t)
	e.live(t, "srv/server.properties=old")
	setDenylist(e.r, list)
	e.stage(t, staged...)
	modeOf := func(p string) os.FileMode {
		info, err := os.Lstat(p)
		must(t, err)
		return info.Mode()
	}
	wantMode := modeOf(recoveryPath(e.dir, e.rec.Name, "new"))
	got, err := e.merge("srv")
	must(t, err)
	// ok, new, new/a, new/a/ok.yml and new/b as a whole.
	wantMerge(t, got, 5, 0, 1+4+1)
	for name, want := range map[string]string{"new/a/ok.yml": "ok", "new/b/ok.yml": "ok", "ok": "ok", "server.properties": "old"} {
		if c := e.content(t, "srv/"+name); c != want {
			t.Errorf("%s = %q, want %q", name, c, want)
		}
	}
	for _, name := range []string{"new/a/secret.yml", "keys"} {
		if _, err := os.Lstat(filepath.Join(e.dir, "srv", name)); !os.IsNotExist(err) {
			t.Errorf("denied %s was published: %v", name, err)
		}
	}
	if mode := modeOf(filepath.Join(e.dir, "srv/new")); mode != wantMode {
		t.Errorf("mode of the created directory %v, want %v", mode, wantMode)
	}
	e.finish(t)

	bypassed := newMergeEnv(t)
	bypassed.live(t, "srv/")
	setDenylist(bypassed.r, list)
	bypassed.stage(t, staged...)
	got, err = bypassed.r.MergeStaging(BypassDenylist(context.Background()), bypassed.rec, "srv", nil, nil)
	must(t, err)
	wantMerge(t, got, 4, 0, 0)

	pending := newMergeEnv(t)
	pending.live(t, "srv/")
	pending.stage(t, staged...)
	pending.r.cfg.Denylist = NewDenylistSource()
	if got, err = pending.merge("srv"); !errors.Is(err, ErrDenylistPending) || got != (MergeResult{}) {
		t.Fatalf("pending list: %+v, %v", got, err)
	}
}

// Every entry reads the current denylist (SPEC-0014 D16).
//
// AC: SPEC-0003 AC-53
// AC: SPEC-0014 AC-03
func TestMergeDenylistLiveSwap(t *testing.T) {
	e := newMergeEnv(t)
	e.stage(t, "a=x", "b=x", "c=x")
	d, err := CompileDenylist([]string{"c"})
	must(t, err)
	got, err := e.r.MergeStaging(context.Background(), e.rec, ".", nil, func(MergeProgress) { setDenylist(e.r, d) })
	must(t, err)
	wantMerge(t, got, 2, 0, 1)
	e.finish(t)
}

// TestAttackMergeTargetRenamedBetweenEntries: no lock is held between two
// entries, so the target folder can get another name there. The next entry is
// then not published under a name the denylist never saw.
// Task: TASK-0576, TASK-0694 (T-R02)
func TestAttackMergeTargetRenamedBetweenEntries(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		list  []string
		step  func(*Root) error
		where string // the second file; "" = not published
	}{
		"to a denied name": {[]string{"/cfg/sub/b"}, func(r *Root) error { return r.Rename(ctx, "x", "cfg") }, ""},
		"another folder at the path": {[]string{"/cfg/sub/b"}, func(r *Root) error {
			return errors.Join(r.Rename(ctx, "x", "cfg"), r.MkdirAll(ctx, "x/sub", 0o755))
		}, ""},
		"moved and back": {[]string{"/cfg/sub/b"}, func(r *Root) error {
			return errors.Join(r.Rename(ctx, "x", "cfg"), r.Rename(ctx, "cfg", "x"))
		}, "x/sub/b"},
		"no list": {nil, func(r *Root) error { return r.Rename(ctx, "x", "cfg") }, "cfg/sub/b"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			e.live(t, "x/sub/")
			e.stage(t, "sub/a=1", "sub/b=2")
			if tt.list != nil {
				d, err := CompileDenylist(tt.list)
				must(t, err)
				setDenylist(e.r, d)
			}
			moved := false
			got, err := e.r.MergeStaging(ctx, e.rec, "x", nil, func(MergeProgress) {
				if !moved {
					moved = true
					must(t, tt.step(e.r))
				}
			})
			want := int64(2)
			if tt.where == "" {
				want = 1
			}
			if tt.where == "" && !errors.Is(err, ErrNotFound) || tt.where != "" && err != nil {
				t.Errorf("merge: %v", err)
			}
			wantMerge(t, got, want, 0, 0)
			for _, p := range []string{"x/sub/b", "cfg/sub/b"} {
				if _, err := os.Lstat(filepath.Join(e.dir, p)); (err == nil) != (p == tt.where) {
					t.Errorf("%s: %v", p, err)
				}
			}
			e.finish(t)
		})
	}
}

// A canceled merge stops before the next entry: what is published stays, the
// rest stays in staging and goes with it.
//
// AC: SPEC-0003 AC-53
func TestMergeStopsAtEntryBoundary(t *testing.T) {
	e := newMergeEnv(t)
	e.live(t, "d/")
	e.stage(t, "a=x", "d/1=x", "d/2=x", "z=x")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got, err := e.r.MergeStaging(ctx, e.rec, ".", nil, func(p MergeProgress) {
		if p.Published == 2 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	wantMerge(t, got, 2, 0, 0)
	if live := names(t, e.dir); !slices.Equal(live, []string{"a", "d"}) {
		t.Fatal(live)
	}
	if in := names(t, filepath.Join(e.dir, "d")); !slices.Equal(in, []string{"1"}) {
		t.Fatal(in)
	}
	e.finish(t)
}

// changeTargets runs change right after the merge looked at a target.
func changeTargets(t *testing.T, change func(name string)) {
	t.Helper()
	look := mergeTarget
	mergeTarget = func(dir int, name string, st *unix.Stat_t) error {
		err := look(dir, name, st)
		change(name)
		return err
	}
	t.Cleanup(func() { mergeTarget = look })
}

// An existing file is replaced by one rename: its path has the old content until
// then, and a reader that has it open gets the old content to its end.
//
// AC: SPEC-0003 AC-53
// Task: TASK-0755 AC-01
func TestMergeReplacesAtomically(t *testing.T) {
	const old = "the old content"
	e := newMergeEnv(t)
	e.live(t, "file="+old)
	e.stage(t, "file=new")
	staged := statIdentity(t, recoveryPath(e.dir, e.rec.Name, "file"))
	reader, err := os.Open(filepath.Join(e.dir, "file"))
	must(t, err)
	defer func() { _ = reader.Close() }()
	looks := 0
	changeTargets(t, func(string) {
		looks++
		if c := e.content(t, "file"); c != old {
			t.Errorf("before the rename the file has %q", c)
		}
	})
	got, err := e.merge(".")
	must(t, err)
	wantMerge(t, got, 1, 0, 0)
	if looks != 1 || e.content(t, "file") != "new" || statIdentity(t, filepath.Join(e.dir, "file")) != staged {
		t.Errorf("%d looks, then %q; want the staged file itself", looks, e.content(t, "file"))
	}
	if b, err := io.ReadAll(reader); err != nil || string(b) != old {
		t.Errorf("the open file has %q, %v", b, err)
	}
	e.finish(t)
}

// The container changes the target between the look and the rename. No
// directory, link or file it put there is lost, and nothing leaves the root.
//
// AC: SPEC-0003 AC-53
func TestAttackMergeTargetChangesAfterTheLook(t *testing.T) {
	e := newMergeEnv(t)
	outside := outsideTree(t)
	before := snapshot(t, outside)
	e.live(t, "swap-dir/old=old", "file=old", "gone-dir/old=old")
	e.stage(t, "swap-dir/marker=x", "file=x", "appears-file=x", "appears-dir/marker=x", "appears-link=x", "gone-dir/new=new", "last=x")
	at := func(name string) string { return filepath.Join(e.dir, name) }
	seen := map[string]bool{}
	changeTargets(t, func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		switch name {
		case "swap-dir":
			must(t, os.Rename(at(name), at("parked")))
			must(t, os.Symlink(outside, at(name)))
		case "file":
			must(t, os.Remove(at(name)))
			must(t, os.Mkdir(at(name), 0o700))
		case "appears-file":
			must(t, os.WriteFile(at(name), []byte("theirs"), 0o600))
		case "appears-dir", "appears-link":
			must(t, os.Symlink(outside, at(name)))
		case "gone-dir":
			must(t, os.RemoveAll(at(name)))
		}
	})
	got, err := e.merge(".")
	must(t, err)
	// Published: appears-file (now a plain file to replace), gone-dir as a
	// whole, last. Left out: swap-dir and appears-dir with one file each,
	// appears-link, file.
	wantMerge(t, got, 3, 6, 0)
	assertSnapshot(t, outside, before)
	for _, name := range []string{"swap-dir", "appears-dir", "appears-link"} {
		if target, err := os.Readlink(at(name)); err != nil || target != outside {
			t.Errorf("%s → %q, %v", name, target, err)
		}
	}
	if in := names(t, at("parked")); !slices.Equal(in, []string{"old"}) {
		t.Error("the parked directory changed", in)
	}
	if info, err := os.Lstat(at("file")); err != nil || !info.IsDir() {
		t.Error("a directory was replaced", err)
	}
	if e.content(t, "gone-dir/new") != "new" || e.content(t, "appears-file") != "x" {
		t.Error("entries missing")
	}
}

// A directory that is renamed while the merge is inside it receives the rest
// of its entries under its new name; the link in its place is not followed.
//
// AC: SPEC-0003 AC-53
func TestAttackMergeDirectorySwappedDuringTheWalk(t *testing.T) {
	e := newMergeEnv(t)
	outside := outsideTree(t)
	before := snapshot(t, outside)
	e.live(t, "live/")
	e.stage(t, "live/created=x", "live/marker=x", "live/moved=x")
	swapped := false
	got, err := e.r.MergeStaging(context.Background(), e.rec, ".", nil, func(MergeProgress) {
		if !swapped {
			swapped = true
			must(t, os.Rename(filepath.Join(e.dir, "live"), filepath.Join(e.dir, "parked")))
			must(t, os.Symlink(outside, filepath.Join(e.dir, "live")))
			e.reconcile(t)
		}
	})
	must(t, err)
	wantMerge(t, got, 3, 0, 0)
	assertSnapshot(t, outside, before)
	if in := names(t, filepath.Join(e.dir, "parked")); !slices.Equal(in, []string{"created", "marker", "moved"}) {
		t.Fatal(in)
	}
	e.finish(t)
}

// The same swap as a free race: merge after merge into a tree whose
// directory alternates with a link to the outside.
//
// AC: SPEC-0003 AC-53
func TestAttackMergeDirectorySwapRace(t *testing.T) {
	e := newMergeEnv(t)
	outside := outsideTree(t)
	before := snapshot(t, outside)
	e.live(t, "live/marker=inside")
	stop := swapDirectory(t, e.r, e.dir, outside)
	conflicts := int64(0)
	for i := range 40 {
		e.stage(t, "live/marker=x", "live/created=x", "live/sub/keep=x", fmt.Sprintf("live/new-%d/keep=x", i), "live/moved=x")
		got, err := e.merge(".")
		must(t, err)
		conflicts += got.Conflicts
		for done := false; !done; {
			done, err = e.r.RemoveRecovery(context.Background(), e.rec)
			must(t, err)
		}
		e.staging(t)
	}
	stop()
	t.Logf("%d entries met the link", conflicts)
	assertSnapshot(t, outside, before)
}

// S-06: staged bytes are charged before they are published, and a replaced
// file gives its own back. A root fenced for a restore refuses the merge.
//
// AC: SPEC-0003 AC-53
func TestMergeAccountingAndFence(t *testing.T) {
	e := newMergeEnv(t)
	big := strings.Repeat("b", 1<<20)
	e.live(t, "big="+big)
	usage := func() int64 { _, n, _ := e.r.UsageState(); return n }
	start := usage()
	e.stage(t, "big="+big)
	if grown := usage() - start; grown < 1<<20 {
		t.Fatalf("staging is not charged: %d", grown)
	}
	got, err := e.merge(".")
	must(t, err)
	wantMerge(t, got, 1, 0, 0)
	e.finish(t)
	e.staging(t) // start counted the staging directory
	if after := usage(); after != start {
		t.Fatalf("usage %d after replacing a file by one of the same size, was %d", after, start)
	}

	fenced := newMergeEnv(t)
	fenced.stage(t, "a=x")
	owner, err := fenced.r.usageState.repair.AcquireFence(context.Background(), "restore-1", fenced.r)
	must(t, err)
	if got, err = fenced.merge("."); !errors.Is(err, ErrFenced) || got != (MergeResult{}) {
		t.Fatalf("fenced root: %+v, %v", got, err)
	}
	owner.Release()
}
