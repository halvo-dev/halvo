//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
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
// AC: SPEC-0014 AC-13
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
// AC: SPEC-0014 AC-13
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
// AC: SPEC-0014 AC-13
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
// AC: SPEC-0014 AC-13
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

// The container moves a denied entry into the tree after the tree was checked
// and before it is removed: the entry stays, whichever call removes the tree.
//
// Task: TASK-0578 AC-01
func TestAttackRemoveDeniedAfterTheCheck(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		swap   func(dir string) error
		remove func(r *Root) error
		denied string
	}{
		"a file moved into a directory": {
			swap:   func(dir string) error { return os.Rename(dir+"/secret.yml", dir+"/w/d/e/secret.yml") },
			remove: func(r *Root) error { return r.RemoveAll(ctx, "w/d") },
			denied: "w/d/e/secret.yml",
		},
		"a file moved into a directory without a valid name": {
			swap: func(dir string) error { return os.Rename(dir+"/secret.yml", dir+`/v/u\1/secret.yml`) },
			remove: func(r *Root) error {
				_, err := r.RemoveTree(ctx, "v", RemoveOptions{KeepDenied: true})
				return err
			},
			denied: `v/u\1/secret.yml`,
		},
		"a file replaced by a directory that is denied": {
			swap: func(dir string) error {
				return errors.Join(os.Remove(dir+"/w/d/keys"), os.Mkdir(dir+"/w/d/keys", 0o700))
			},
			remove: func(r *Root) error { return r.Remove(ctx, "w/d/keys") },
			denied: "w/d/keys",
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, dir := fixture(t, Config{})
			putFiles(t, dir, "secret.yml", "w/d/e/x.txt", "w/d/keys", `v/u\1/x.txt`)
			denyList(t, r, "secret.yml", "keys/")
			swapped := false
			r.onRemove = func() {
				if !swapped {
					must(t, tt.swap(dir))
				}
				swapped = true
			}
			wantDenied(t, name, tt.remove(r))
			if !swapped {
				t.Fatal("nothing was swapped")
			}
			if _, err := os.Lstat(filepath.Join(dir, tt.denied)); err != nil {
				t.Fatal("the denied entry is gone:", err)
			}
		})
	}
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

// randomTree writes a tree at dir/top and a file next to it. The same rnd
// gives the same tree. unnamed adds names the path policy rejects.
func randomTree(t testing.TB, rnd *rand.Rand, dir, outside string, unnamed bool) {
	t.Helper()
	names := []string{"a", "b", "secret.yml", "SECRET.yml", "keys", "plugins", "config", "token.txt", "logs", "x y", ".hidden", "ü", "u\u0308", "-rf", "*"}
	if unnamed {
		names = append(names, "bad\nname", "worse\x01", `back\slash`)
	}
	var files []string
	var fill func(parent string, depth int)
	fill = func(parent string, depth int) {
		for range rnd.IntN(6) {
			full := filepath.Join(parent, names[rnd.IntN(len(names))])
			if _, err := os.Lstat(full); err == nil {
				continue
			}
			switch k := rnd.IntN(10); {
			case k < 4 && depth < 5:
				must(t, os.Mkdir(full, 0o700))
				fill(full, depth+1)
			case k < 5:
				must(t, os.Symlink(outside, full))
			case k < 6 && len(files) > 0:
				must(t, os.Link(files[rnd.IntN(len(files))], full))
			default:
				must(t, os.WriteFile(full, make([]byte, rnd.IntN(9000)), 0o600))
				files = append(files, full)
			}
		}
	}
	top := filepath.Join(dir, "top")
	must(t, os.Mkdir(top, 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "sibling"), []byte("s"), 0o600))
	fill(top, 0)
}

// deniedDepth is the number of leading segments of the shortest denied prefix
// of name, 0 if neither name nor an ancestor is denied. It asks the list about
// every prefix on its own instead of walking a cursor like RemoveTree.
func deniedDepth(t testing.TB, d *Denylist, dir, name string) int {
	t.Helper()
	info, err := os.Lstat(filepath.Join(dir, name))
	must(t, err)
	parts := strings.Split(name, "/")
	for i := range parts {
		if d.Match(strings.Join(parts[:i+1], "/"), i < len(parts)-1 || info.IsDir()) {
			return i + 1
		}
	}
	return 0
}

// randomRemovals runs check on seeds random trees, one subtest per seed: the
// subtest's name is the seed that reproduces it.
func randomRemovals(t *testing.T, seeds int, unnamed bool, check func(t *testing.T, r *Root, dir string, d *Denylist)) {
	outside := outsideTree(t)
	before := snapshot(t, outside)
	denied := [][]string{
		nil,
		{"secret.yml"},
		{"/top/a/"},
		{"top/*/secret.yml", "token.txt"},
		{"keys/", "!keys/a"},
		{"*.yml", "!SECRET.yml"},
		{"top/**/config"},
		{"**/plugins/**/a"},
		{"*", "!top", "!a", "!b", "!logs"},
		{"ü"},
		{`\*`},
		{"back*", "bad*"},
	}
	for seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			patterns := denied[seed%len(denied)]
			d, err := CompileDenylist(patterns)
			must(t, err)
			r, dir := fixture(t, Config{QuotaBytes: 1 << 30})
			setDenylist(r, d)
			randomTree(t, rand.New(rand.NewPCG(uint64(seed), 622)), dir, outside, unnamed) //nolint:gosec // reproducible test data
			t.Logf("patterns %q, tree %q", patterns, treeNames(t, dir))
			check(t, r, dir, d)
		})
	}
	assertSnapshot(t, outside, before)
}

// Random trees against a reference: exactly the denied entries and their
// ancestors stay, both counts are right and the accounted usage equals a fresh
// scan.
func TestAttackRemoveTreeRandom(t *testing.T) {
	randomRemovals(t, 240, false, func(t *testing.T, r *Root, dir string, d *Denylist) {
		_, err := r.DiskUsage(t.Context())
		must(t, err)
		all := treeNames(t, dir)
		stay := map[string]bool{"sibling": true}
		var kept int64
		for _, name := range all {
			depth := deniedDepth(t, d, dir, name)
			if depth == 0 || name == "sibling" {
				continue
			}
			for p := name; p != "."; p = filepath.Dir(p) {
				stay[p] = true
			}
			// A denied directory counts once, a denied request not at all.
			if depth == strings.Count(name, "/")+1 && depth > 1 {
				kept++
			}
		}
		n, err := r.RemoveTree(t.Context(), "top", RemoveOptions{KeepDenied: true})
		if stay["top"] {
			wantDenied(t, "tree with denied entries", err)
		} else {
			must(t, err)
		}
		var want []string
		for _, name := range all {
			if stay[name] {
				want = append(want, name)
			}
		}
		wantNames(t, dir, want...)
		wantCount(t, n, int64(len(all)-len(want)), kept)
		_, used, _ := r.UsageState()
		fresh, err := r.DiskUsage(t.Context())
		must(t, err)
		if used != fresh {
			t.Fatalf("accounted usage %d, fresh scan %d", used, fresh)
		}
	})
}

// The same with names that no request can address: nothing denied goes, and
// without a denied entry everything goes.
func TestAttackRemoveTreeRandomUnnamed(t *testing.T) {
	randomRemovals(t, 180, true, func(t *testing.T, r *Root, dir string, d *Denylist) {
		var denied []string
		for _, name := range treeNames(t, dir) {
			if deniedDepth(t, d, dir, name) > 0 {
				denied = append(denied, name)
			}
		}
		_, err := r.RemoveTree(t.Context(), "top", RemoveOptions{KeepDenied: true})
		left := treeNames(t, dir)
		for _, name := range denied {
			if !slices.Contains(left, name) {
				t.Fatalf("denied %q removed (%v)", name, err)
			}
		}
		if len(denied) == 0 && !slices.Equal(left, []string{"sibling"}) {
			t.Fatalf("left %q (%v)", left, err)
		}
	})
}
