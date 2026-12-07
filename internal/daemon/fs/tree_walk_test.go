//go:build linux || darwin

package fs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type walked struct {
	TreeEntry
	content string
}

func walkAll(t testing.TB, r *Root, lim RestoreLimits) ([]walked, WalkStats) {
	t.Helper()
	var out []walked
	stats, err := r.WalkTree(context.Background(), lim, func(e TreeEntry, content io.Reader) error {
		w := walked{TreeEntry: e}
		if e.Kind == TreeFile {
			b, err := io.ReadAll(content)
			if err != nil {
				return err
			}
			w.content = string(b)
		} else if content != nil {
			t.Errorf("%s: content for kind %d", e.Name, e.Kind)
		}
		out = append(out, w)
		return nil
	})
	must(t, err)
	return out, stats
}

// treeFixture builds a tree with every entry type below dir.
func treeFixture(t testing.TB, dir string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Join(dir, "a/b"), 0750))
	must(t, os.WriteFile(filepath.Join(dir, "a/b/file"), []byte("content"), 0640)) //nolint:gosec // fixture mode
	must(t, os.WriteFile(filepath.Join(dir, "empty"), nil, 0600))
	must(t, os.Link(filepath.Join(dir, "a/b/file"), filepath.Join(dir, "hard")))
	must(t, os.Symlink("b/file", filepath.Join(dir, "a/rel")))
	must(t, os.Symlink("a", filepath.Join(dir, "dirlink")))
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "abs")))
	must(t, os.Symlink("../../outside", filepath.Join(dir, "a/escape")))
	must(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0600))
	must(t, os.WriteFile(filepath.Join(dir, "back\\slash"), []byte("x"), 0600))
}

func TestAttackWalkTreeEmitsEveryTypeWithoutFollowing(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	treeFixture(t, dir)
	got, stats := walkAll(t, r, RestoreLimits{})
	byName := map[string]walked{}
	for _, w := range got {
		if _, dup := byName[w.Name]; dup {
			t.Fatalf("%s emitted twice", w.Name)
		}
		byName[w.Name] = w
	}
	// Pre-order: a directory precedes its children.
	seen := map[string]bool{}
	for _, w := range got {
		if p := filepath.Dir(w.Name); p != "." && !seen[p] {
			t.Fatalf("%s before its parent", w.Name)
		}
		seen[w.Name] = true
	}
	if byName["a"].Kind != TreeDir || byName["a/b"].Kind != TreeDir || byName["a/b"].Perm != 0750 {
		t.Fatal(byName["a"], byName["a/b"])
	}
	// One of the two hardlink names carries the content, the other refers to it.
	file, hard := byName["a/b/file"], byName["hard"]
	if file.Kind == TreeHardlink {
		file, hard = hard, file
	}
	if file.Kind != TreeFile || file.content != "content" || file.Size != 7 || file.Perm != 0640 || hard.Kind != TreeHardlink || hard.Target != file.Name || hard.Size != 0 {
		t.Fatalf("%+v %+v", file, hard)
	}
	if e := byName["empty"]; e.Kind != TreeFile || e.Size != 0 || e.content != "" {
		t.Fatal(e)
	}
	if byName["a/rel"].Kind != TreeSymlink || byName["a/rel"].Target != "b/file" || byName["dirlink"].Kind != TreeSymlink || byName["dirlink"].Target != "a" {
		t.Fatal(byName["a/rel"], byName["dirlink"])
	}
	for _, name := range []string{"abs", "a/escape", "fifo", "back\\slash", "dirlink/rel", "dirlink/b"} {
		if _, ok := byName[name]; ok {
			t.Fatalf("%s emitted", name)
		}
	}
	if stats.Entries != int64(len(got)) || stats.Dirs != 2 || stats.Files != 2 || stats.Hardlinks != 1 || stats.Symlinks != 2 ||
		stats.Bytes != 7 || stats.Skipped != 1 || stats.SkippedSymlinks != 2 || stats.Unrepresentable != 1 {
		t.Fatalf("%+v", stats)
	}
	sort.Strings(stats.SkippedNames)
	if strings.Join(stats.SkippedNames, ",") != "a/escape,abs,back\\slash" {
		t.Fatal(stats.SkippedNames)
	}
	measured, err := r.MeasureTree(context.Background(), RestoreLimits{})
	must(t, err)
	sort.Strings(measured.SkippedNames)
	if measured.Entries != stats.Entries || measured.Bytes != stats.Bytes || measured.Usage != stats.Usage || measured.Hardlinks != 1 || measured.Skipped != 1 {
		t.Fatalf("measure %+v walk %+v", measured, stats)
	}
}

func TestMeasureTreeUsageMatchesAccountingCharge(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	treeFixture(t, dir)
	sparse, err := os.Create(filepath.Join(dir, "sparse")) //nolint:gosec // test temp dir
	must(t, err)
	must(t, sparse.Truncate(4<<20))
	_, err = sparse.WriteAt([]byte("tail"), 4<<20-4)
	must(t, err)
	must(t, sparse.Close())
	measured, err := r.MeasureTree(context.Background(), RestoreLimits{})
	must(t, err)
	// Usage charges every emitted name as accounting does, so it equals the
	// accounting of the same names (the skipped ones removed first).
	for _, name := range []string{"abs", "a/escape", "fifo", "back\\slash"} {
		must(t, os.Remove(filepath.Join(dir, name)))
	}
	usage, err := r.DiskUsage(context.Background())
	must(t, err)
	if measured.Usage != usage || measured.Bytes != 7+4<<20 {
		t.Fatalf("measured %+v, accounting %d", measured, usage)
	}
}

func TestWalkTreeBoundsAndRepresentability(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	treeFixture(t, dir)
	ctx := context.Background()
	_, err := r.MeasureTree(ctx, RestoreLimits{MaxEntries: 5})
	wantError(t, err, ErrLimitExceeded)
	_, err = r.MeasureTree(ctx, RestoreLimits{MaxTotalBytes: 6})
	wantError(t, err, ErrLimitExceeded)
	_, err = r.MeasureTree(ctx, RestoreLimits{MaxTotalBytes: 7})
	must(t, err)
	_, err = r.MeasureTree(ctx, RestoreLimits{MaxMemoryBytes: 1})
	wantError(t, err, ErrLimitExceeded)
	_, err = r.MeasureTree(ctx, RestoreLimits{MaxDepth: 300})
	wantError(t, err, ErrInvalidArgument)
	_, err = r.WalkTree(ctx, RestoreLimits{}, nil)
	wantError(t, err, ErrInvalidArgument)
	// Deeper than the tenant path policy (64) but within the restore bound
	// (256) is walked; beyond the restore bound the directory is not entered.
	deep := filepath.Join(dir, strings.Repeat("d/", 99)+"d")
	must(t, os.MkdirAll(deep, 0700))
	must(t, os.WriteFile(filepath.Join(deep, "leaf"), []byte("leaf"), 0600))
	stats, err := r.MeasureTree(ctx, RestoreLimits{})
	must(t, err)
	if stats.Dirs != 102 || stats.Files != 3 || stats.Unrepresentable != 1 {
		t.Fatalf("%+v", stats)
	}
	stats, err = r.MeasureTree(ctx, RestoreLimits{MaxDepth: 50})
	must(t, err)
	if stats.Dirs != 2+50 || stats.Unrepresentable != 2 {
		t.Fatalf("%+v", stats)
	}
	long := strings.Repeat("n", 200)
	must(t, os.MkdirAll(filepath.Join(dir, long, long), 0700))
	stats, err = r.MeasureTree(ctx, RestoreLimits{MaxPathBytes: 300})
	must(t, err)
	if stats.Unrepresentable != 2 || !strings.Contains(strings.Join(stats.SkippedNames, ","), long+"/n") {
		t.Fatalf("%+v", stats)
	}
	if runtime.GOOS == "linux" { // APFS refuses names that are not UTF-8
		must(t, os.WriteFile(filepath.Join(dir, "bad\xff"), nil, 0600))
		got, err := r.MeasureTree(ctx, RestoreLimits{})
		must(t, err)
		if got.Unrepresentable != 2 || got.Files != 3 {
			t.Fatalf("%+v", got)
		}
	}
}

func TestWalkTreeFileChangedDuringVisit(t *testing.T) {
	for _, change := range []struct {
		name string
		data string
	}{{"grew", "content+more"}, {"shrank", "con"}, {"same-size", "CONTENT"}} {
		t.Run(change.name, func(t *testing.T) {
			r, dir := fixture(t, Config{})
			must(t, os.WriteFile(filepath.Join(dir, "file"), []byte("content"), 0600))
			// An old mtime: the rewrite below changes it even on a coarse
			// filesystem clock.
			old := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
			must(t, os.Chtimes(filepath.Join(dir, "file"), old, old))
			_, err := r.WalkTree(context.Background(), RestoreLimits{}, func(e TreeEntry, content io.Reader) error {
				// The checked descriptor stays on the same inode.
				f, err := os.OpenFile(filepath.Join(dir, "file"), os.O_WRONLY|os.O_TRUNC, 0) //nolint:gosec // test temp dir
				must(t, err)
				_, err = f.WriteString(change.data)
				must(t, err)
				must(t, f.Close())
				_, err = io.Copy(io.Discard, content)
				return err
			})
			wantError(t, err, ErrBusy)
		})
	}
}

func TestWalkTreeVisitErrorFenceAndClose(t *testing.T) {
	dir := t.TempDir()
	g := NewRepairGate()
	r, _ := recoveryFixture(t, dir, newManifest(), Config{Gate: g})
	treeFixture(t, dir)
	ctx := context.Background()
	stop := errors.New("visitor stop")
	_, err := r.WalkTree(ctx, RestoreLimits{}, func(TreeEntry, io.Reader) error { return stop })
	if err != stop { //nolint:errorlint // the visitor's error is returned unchanged
		t.Fatal(err)
	}
	// The source streams under the write fence (SPEC-0011 D4): the walk
	// does not enter the RepairGate.
	o, err := g.AcquireFence(ctx, "trf-test", r)
	must(t, err)
	err = r.WriteFile(ctx, "new", bytes.NewReader([]byte("x")), 1, 0)
	wantError(t, err, ErrFenced)
	_, stats := walkAll(t, r, RestoreLimits{})
	if stats.Files != 2 {
		t.Fatalf("%+v", stats)
	}
	o.Release()
	// A root closed during the walk ends it at the next step.
	n := 0
	_, err = r.WalkTree(ctx, RestoreLimits{}, func(TreeEntry, io.Reader) error {
		n++
		if n == 1 {
			must(t, r.Close(ctx))
		}
		return nil
	})
	wantError(t, err, ErrClosed)
}

// TestAttackWalkTreeSkipsLinksFailingVerification: SPEC-0011 D44. Links that
// are lexically inside but resolve outside through another link would fail
// the receiver's VerifyTree; the sender skips and reports them.
func TestAttackWalkTreeSkipsLinksFailingVerification(t *testing.T) {
	r, dir := fixture(t, Config{})
	must(t, os.Mkdir(filepath.Join(dir, "a"), 0700))
	must(t, os.Symlink("..", filepath.Join(dir, "a/up")))
	must(t, os.Symlink("a/up/..", filepath.Join(dir, "out")))
	must(t, os.Symlink("/etc", filepath.Join(dir, "abs")))
	must(t, os.Symlink("abs/..", filepath.Join(dir, "via-skipped")))
	must(t, os.Symlink("a/up", filepath.Join(dir, "fine")))
	got, stats := walkAll(t, r, RestoreLimits{})
	emitted := map[string]bool{}
	for _, w := range got {
		emitted[w.Name] = true
	}
	if !emitted["a/up"] || !emitted["fine"] || emitted["out"] || emitted["via-skipped"] || emitted["abs"] {
		t.Fatal(emitted)
	}
	sort.Strings(stats.SkippedNames)
	if stats.SkippedSymlinks != 3 || strings.Join(stats.SkippedNames, ",") != "abs,out,via-skipped" || stats.Symlinks != 2 {
		t.Fatalf("%+v", stats)
	}
	measured, err := r.MeasureTree(context.Background(), RestoreLimits{})
	must(t, err)
	if measured.SkippedSymlinks != 3 || measured.Entries != stats.Entries {
		t.Fatalf("%+v", measured)
	}
}
