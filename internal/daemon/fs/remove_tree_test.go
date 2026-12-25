//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// treeNames lists the in-root names below dir, sorted.
func treeNames(t testing.TB, dir string) []string {
	t.Helper()
	var out []string
	must(t, filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel, _ := filepath.Rel(dir, p); rel != "." {
			out = append(out, rel)
		}
		return nil
	}))
	slices.Sort(out)
	return out
}

func wantNames(t testing.TB, dir string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := treeNames(t, dir); !slices.Equal(got, want) {
		t.Fatalf("tree = %q, want %q", got, want)
	}
}

func wantCount(t testing.TB, got RemoveCount, deleted, kept int64) {
	t.Helper()
	if got.Deleted != deleted || got.Kept != kept {
		t.Fatalf("count = %+v, want deleted %d, kept %d", got, deleted, kept)
	}
}

// putFiles writes fixture files next to fs, creating their directories.
func putFiles(t testing.TB, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(dir, n)
		must(t, os.MkdirAll(filepath.Dir(p), 0o700))
		must(t, os.WriteFile(p, []byte("x"), 0o600))
	}
}

func denyList(t testing.TB, r *Root, patterns ...string) {
	t.Helper()
	d, err := CompileDenylist(patterns)
	must(t, err)
	setDenylist(r, d)
}

// SPEC-0014 D77: denied descendants stay with their ancestors, everything
// else goes; a denied directory is not entered; ancestors are not counted.
func TestAttackRemoveTreeKeepsDenied(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	keep := RemoveOptions{KeepDenied: true}
	putFiles(t, dir, "w/a.txt", "w/s/secret.yml", "w/s/b.txt", "w/s/t/c.txt", "w/keys/id", "w/keys/open.txt", "w/e/f/g.txt", "secret.yml", "plain/x")
	must(t, os.Symlink("keys", filepath.Join(dir, "w", "link")))
	denyList(t, r, "secret.yml", "keys/")

	// Without the option the first denied entry ends the removal (D15).
	_, err := r.RemoveTree(ctx, "w/keys", RemoveOptions{})
	wantDenied(t, "denied directory", err)

	n, err := r.RemoveTree(ctx, "w", keep)
	wantDenied(t, "tree with denied entries", err)
	// a.txt, s/b.txt, s/t, s/t/c.txt, e, e/f, e/f/g.txt, link
	wantCount(t, n, 8, 2)
	want := []string{"plain", "plain/x", "secret.yml", "w", "w/keys", "w/keys/id", "w/keys/open.txt", "w/s", "w/s/secret.yml"}
	wantNames(t, dir, want...)

	// Again: nothing is left to remove.
	n, err = r.RemoveTree(ctx, "w", keep)
	wantDenied(t, "second removal", err)
	wantCount(t, n, 0, 2)

	// A denied requested path is refused, nothing is removed or counted.
	for _, p := range []string{"secret.yml", "w/keys", "w/keys/open.txt"} {
		n, err = r.RemoveTree(ctx, p, keep)
		wantDenied(t, p, err)
		wantCount(t, n, 0, 0)
	}
	wantNames(t, dir, want...)

	// A tree without denied entries answers as without the option.
	n, err = r.RemoveTree(ctx, "plain", keep)
	must(t, err)
	wantCount(t, n, 2, 0)
	_, err = r.RemoveTree(ctx, "plain", keep)
	wantError(t, err, ErrNotFound)

	// A list that is not loaded yet fails closed.
	r.cfg.Denylist = NewDenylistSource()
	n, err = r.RemoveTree(ctx, "w", keep)
	wantError(t, err, ErrDenylistPending)
	wantCount(t, n, 0, 0)
}

// Kept entries never hide deletable ones behind them, over several pages
// and steps, and no subtree is walked twice.
func TestRemoveTreeKeepsManyDenied(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 128 << 20})
	var want []string
	var names []string
	for i := range 700 {
		names = append(names, fmt.Sprintf("w/%04d.key", i), fmt.Sprintf("w/%04d.txt", i))
		want = append(want, fmt.Sprintf("w/%04d.key", i))
	}
	deep := "w/" + strings.Repeat("d/", 40)
	names = append(names, deep+"x.key", deep+"x.txt")
	putFiles(t, dir, names...)
	denyList(t, r, "*.key")
	n, err := r.RemoveTree(context.Background(), "w", RemoveOptions{KeepDenied: true})
	wantDenied(t, "tree", err)
	wantCount(t, n, 701, 701)
	for p := strings.TrimSuffix(deep, "/"); p != "."; p = filepath.Dir(p) {
		want = append(want, p)
	}
	wantNames(t, dir, append(want, deep+"x.key")...)
}

// The number of kept names is bounded: file_limit_exceeded with both counts.
func TestRemoveTreeKeptBound(t *testing.T) {
	limits := DefaultLimits()
	limits.WalkEntries = 3
	r, dir := fixture(t, Config{Limits: limits})
	putFiles(t, dir, "w/1.key", "w/2.key", "w/3.key", "w/4.key")
	denyList(t, r, "*.key")
	n, err := r.RemoveTree(context.Background(), "w", RemoveOptions{KeepDenied: true})
	wantError(t, err, ErrLimitExceeded)
	wantCount(t, n, 0, 4)
	wantNames(t, dir, "w", "w/1.key", "w/2.key", "w/3.key", "w/4.key")
}

// A list swapped during the walk applies to the next entry.
func TestRemoveTreeLiveDenylist(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 128 << 20})
	var names []string
	for i := range DefaultLimits().RemoveEntries + 50 {
		names = append(names, fmt.Sprintf("w/%05d", i))
	}
	putFiles(t, dir, names...)
	steps := 0
	n, err := r.RemoveTree(context.Background(), "w", RemoveOptions{KeepDenied: true, Step: func() {
		steps++
		denyList(t, r, "/w/*")
	}})
	wantDenied(t, "tree", err)
	wantCount(t, n, int64(DefaultLimits().RemoveEntries), 50)
	if steps != 1 {
		t.Fatal("steps", steps)
	}
	if left := treeNames(t, dir); len(left) != 51 {
		t.Fatal("left", len(left))
	}
}

// The deadline ends the walk; both counts are reported.
func TestRemoveTreeKeepDeadline(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 128 << 20})
	names := []string{"w/a.key"}
	for i := range DefaultLimits().RemoveEntries + 50 {
		names = append(names, fmt.Sprintf("w/z/%05d", i))
	}
	putFiles(t, dir, names...)
	denyList(t, r, "*.key")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, err := r.RemoveTree(ctx, "w", RemoveOptions{KeepDenied: true, Step: cancel})
	wantError(t, err, context.Canceled)
	if n.Deleted < 1 || n.Deleted > int64(DefaultLimits().RemoveEntries) {
		t.Fatalf("count %+v", n)
	}
	if _, err := os.Lstat(filepath.Join(dir, "w", "a.key")); err != nil {
		t.Fatal("denied file removed", err)
	}
}

// Names the path policy rejects are checked under their raw name too.
func TestAttackRemoveTreeUnnamedEntries(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	keep := RemoveOptions{KeepDenied: true}
	putFiles(t, dir, `w/a\b.txt`, `w/a\b.key`, `w/d\1/x.txt`, `w/d\1/y/z.txt`, `w/d\2/x.txt`, `w/d\2/y/z.key`, "w/n.txt")
	denyList(t, r, "*.key")
	n, err := r.RemoveTree(ctx, "w", keep)
	wantDenied(t, "tree", err)
	// a\b.txt, d\1 (counted once) and n.txt go; d\2 is kept whole.
	wantCount(t, n, 3, 2)
	wantNames(t, dir, "w", `w/a\b.key`, `w/d\2`, `w/d\2/x.txt`, `w/d\2/y`, `w/d\2/y/z.key`)
	setDenylist(r, nil)
	_, err = r.RemoveTree(ctx, "w", keep)
	must(t, err)
	wantNames(t, dir)
}

// No link is followed: a link is removed as a link, its target stays; a
// path through a link is refused.
func TestAttackRemoveTreeSymlinks(t *testing.T) {
	for _, keep := range []bool{false, true} {
		r, dir := fixture(t, Config{})
		outside := outsideTree(t)
		before := snapshot(t, outside)
		ctx := context.Background()
		putFiles(t, dir, "w/a.txt")
		must(t, os.Symlink(outside, filepath.Join(dir, "w", "out")))
		must(t, os.Symlink(outside, filepath.Join(dir, "top")))
		_, err := r.RemoveTree(ctx, "top/sub", RemoveOptions{KeepDenied: keep})
		wantError(t, err, ErrSymlinkRefused)
		n, err := r.RemoveTree(ctx, "top", RemoveOptions{KeepDenied: keep})
		must(t, err)
		wantCount(t, n, 1, 0)
		n, err = r.RemoveTree(ctx, "w", RemoveOptions{KeepDenied: keep})
		must(t, err)
		wantCount(t, n, 3, 0)
		assertSnapshot(t, outside, before)
		for _, p := range []string{"", ".", "/", "..", "../x", "a/../../x", "/etc", "a\x00b", "a\\b", "\xff"} {
			if n, err = r.RemoveTree(ctx, p, RemoveOptions{KeepDenied: keep}); err == nil || n != (RemoveCount{}) {
				t.Fatalf("%q: %+v %v", p, n, err)
			}
		}
	}
}

// A directory swapped with a link out of the root during the walk never
// leads outside.
func TestAttackRemoveTreeSwap(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 32 << 20})
	outside := outsideTree(t)
	before := snapshot(t, outside)
	ctx := context.Background()
	putFiles(t, dir, "live/marker")
	stop := swapDirectory(t, r, dir, outside)
	for range 500 {
		_ = r.MkdirAll(ctx, "live/sub/deep", 0o700)
		_ = r.WriteFile(ctx, "live/sub/keep", strings.NewReader("inside"), 6, 0o600)
		_, err := r.RemoveTree(ctx, "live/sub", RemoveOptions{KeepDenied: true})
		if errors.Is(err, ErrDenied) {
			t.Fatal(err)
		}
	}
	stop()
	assertSnapshot(t, outside, before)
}

// The write fence of a restore or transfer refuses the walk.
func TestRemoveTreeFenced(t *testing.T) {
	g := NewRepairGate()
	r, dir := fixture(t, Config{Gate: g})
	putFiles(t, dir, "w/a")
	o, err := g.AcquireFence(context.Background(), "rst-x", r)
	must(t, err)
	defer o.Release()
	n, err := r.RemoveTree(context.Background(), "w", RemoveOptions{KeepDenied: true})
	wantError(t, err, ErrFenced)
	wantCount(t, n, 0, 0)
	wantNames(t, dir, "w", "w/a")
}
