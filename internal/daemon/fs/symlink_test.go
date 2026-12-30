//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"math"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// linkFixture is a root with a/b, world/level.dat, f.txt and entries no link
// may name: a link to a file and one to a directory, a FIFO and a file with
// a second name.
func linkFixture(t testing.TB, cfg Config) (*Root, string) {
	t.Helper()
	r, dir := fixture(t, cfg)
	ctx := context.Background()
	must(t, r.MkdirAll(ctx, "a/b", 0o700))
	must(t, r.Mkdir(ctx, "world", 0o700))
	must(t, r.Create(ctx, "world/level.dat", strings.NewReader("level"), 5, 0o600))
	must(t, r.Create(ctx, "f.txt", strings.NewReader("file"), 4, 0o600))
	must(t, r.Create(ctx, "hard", strings.NewReader("hard"), 4, 0o600))
	must(t, os.Link(filepath.Join(dir, "hard"), filepath.Join(dir, "hard2")))
	must(t, os.Symlink("f.txt", filepath.Join(dir, "filelink")))
	must(t, os.Symlink("world", filepath.Join(dir, "dirlink")))
	must(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0o600))
	_, err := r.DiskUsage(ctx) // the entries made behind the root's back
	must(t, err)
	return r, dir
}

func denylist(t testing.TB, patterns ...string) *Denylist {
	t.Helper()
	d, err := CompileDenylist(patterns)
	must(t, err)
	return d
}

func wantAbsent(t testing.TB, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists: %v", name, err)
		}
	}
}

// TestSymlink: the link stores the shortest relative path to the target,
// reaches it, and is charged and listed as a link.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-01
func TestSymlink(t *testing.T) {
	r, dir := linkFixture(t, Config{})
	ctx := context.Background()
	for _, tc := range []struct{ name, target, text, reaches string }{
		{"same", "f.txt", "f.txt", "f.txt"},
		{"a/up", "../f.txt", "../f.txt", "f.txt"},
		{"a/b/abs", "/world/level.dat", "../../world/level.dat", "world/level.dat"},
		{"a/abs", "/a/b", "b", "a/b"},
		{"a/around", "b/../../world", "../world", "world"},
		{"messy", ".//world/./level.dat", "world/level.dat", "world/level.dat"},
		{"slash", "world/", "world", "world"},
		{"a/self", ".", ".", "a"},
		{"a/root", "/", "..", "."},
		{"a/b/top", "../..", "../..", "."},
	} {
		must(t, r.Symlink(ctx, tc.target, tc.name))
		p := filepath.Join(dir, tc.name)
		if text, err := os.Readlink(p); err != nil || text != tc.text {
			t.Fatalf("%s -> %s stores %q, %v; want %q", tc.name, tc.target, text, err, tc.text)
		}
		if text, err := r.Readlink(ctx, tc.name); err != nil || text != tc.text {
			t.Fatalf("Readlink(%s) = %q, %v", tc.name, text, err)
		}
		got, err := os.Stat(p) // follows, as the server's process does
		must(t, err)
		want, err := os.Stat(filepath.Join(dir, tc.reaches))
		must(t, err)
		if !os.SameFile(got, want) {
			t.Fatalf("%s does not reach %s", tc.name, tc.reaches)
		}
		e, err := r.Lstat(ctx, tc.name)
		must(t, err)
		if !e.IsSymlink() {
			t.Fatalf("%s: mode %o", tc.name, e.Mode)
		}
	}
	_, used, _ := r.UsageState()
	scanned, err := r.DiskUsage(ctx)
	must(t, err)
	if used != scanned {
		t.Fatalf("accounted %d bytes, the scan finds %d", used, scanned)
	}
	// The text passes the rules of the transfer stream and the restore.
	stats, err := r.MeasureTree(ctx, RestoreLimits{MaxTotalBytes: 1 << 20})
	must(t, err)
	if stats.Symlinks != 12 || stats.SkippedSymlinks != 0 || stats.Unrepresentable != 0 {
		t.Fatalf("%+v", stats)
	}
}

// TestAttackSymlinkTargets: no target outside the root, missing, reached
// through a link, of another type or malformed makes a link.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-01, negative case 1
func TestAttackSymlinkTargets(t *testing.T) {
	r, dir := linkFixture(t, Config{})
	ctx := context.Background()
	host := filepath.Base(dir)
	// Existing entries that no path of this package may name.
	must(t, os.Mkdir(filepath.Join(dir, recoveryDir), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, recoveryDir, "x"), nil, 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "back\\slash"), nil, 0o600))
	_, err := r.DiskUsage(ctx)
	must(t, err)
	before := snapshot(t, dir)
	_, used, _ := r.UsageState()
	for what, target := range map[string]string{
		"above the root":                 "../..",
		"outside through dot-dot":        "../../../../../../etc/passwd",
		"absolute, out and back":         "/../f.txt",
		"out and back by the host name":  "../../" + host + "/f.txt",
		"out after an inside step":       "../world/../../f.txt",
		"a host file":                    "/etc/passwd",
		"procfs":                         "/proc/self/root",
		"a host path of the root itself": filepath.Join(dir, "f.txt"),
		"missing":                        "missing",
		"below a file":                   "../f.txt/x",
		"a link to a file":               "../filelink",
		"a link to a directory":          "../dirlink",
		"through a link":                 "../dirlink/level.dat",
		"absolute through a link":        "/dirlink/level.dat",
		"a FIFO":                         "../fifo",
		"a file with two names":          "../hard",
		"the link itself":                "new",
		"empty":                          "",
		"NUL":                            "../f.txt\x00",
		"NUL alone":                      "\x00",
		"not UTF-8":                      "../\xff",
		"backslash":                      "../back\\slash",
		"4097 bytes":                     "../f.txt" + strings.Repeat("/", 4089),
		"65 components":                  strings.Repeat("b/../", 32) + "b",
		"a component of 256 bytes":       "../" + strings.Repeat("x", 256),
		"256 bytes, left again":          strings.Repeat("x", 256) + "/../../f.txt",
		"NUL, left again":                "x\x00/../../f.txt",
		"not UTF-8, left again":          "\xff/../../f.txt",
		"the recovery area":              "/" + recoveryDir,
		"inside the recovery area":       "../" + recoveryDir + "/x",
	} {
		if err := r.Symlink(ctx, target, "a/new"); !errors.Is(err, ErrLinkTarget) {
			t.Errorf("%s: %v", what, err)
		}
	}
	assertSnapshot(t, dir, before)
	if _, now, _ := r.UsageState(); now != used {
		t.Fatalf("usage %d, was %d", now, used)
	}
	// The bounds themselves are allowed.
	must(t, r.Symlink(ctx, "../f.txt"[:3]+strings.Repeat("/", 4088)+"f.txt", "a/long"))
	must(t, r.Symlink(ctx, strings.Repeat("b/../", 31)+"b", "a/deep"))
}

// TestAttackSymlinkPath: a link never replaces an entry and is never made
// through a link or in the recovery area.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-01, negative case 1
func TestAttackSymlinkPath(t *testing.T) {
	r, dir := linkFixture(t, Config{})
	ctx := context.Background()
	outside := outsideTree(t)
	outsideBefore := snapshot(t, outside)
	must(t, os.Symlink(outside, filepath.Join(dir, "out")))
	before := snapshot(t, dir)
	for _, name := range []string{"f.txt", "a", "filelink", "dirlink", "fifo", "hard"} {
		wantError(t, r.Symlink(ctx, "world", name), ErrExists)
	}
	for _, name := range []string{"dirlink/new", "out/new", "out/sub/new"} {
		wantError(t, r.Symlink(ctx, "/f.txt", name), ErrSymlinkRefused)
	}
	wantError(t, r.Symlink(ctx, "/f.txt", "missing/new"), ErrNotFound)
	wantError(t, r.Symlink(ctx, "/f.txt", "f.txt/new"), ErrNotRegular)
	wantError(t, r.Symlink(ctx, "/f.txt", recoveryDir+"/new"), ErrInvalidPath)
	wantError(t, r.Symlink(ctx, "/f.txt", "."), ErrInvalidPath)
	assertSnapshot(t, dir, before)
	assertSnapshot(t, outside, outsideBefore)
}

// TestSymlinkReserves: a link is admitted like a directory: by the quota, by
// the free reserve of the file system and by the state of the root.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-01
func TestSymlinkReserves(t *testing.T) {
	ctx := context.Background()
	t.Run("quota", func(t *testing.T) {
		r, _ := fixture(t, Config{QuotaBytes: 64 << 10})
		must(t, r.Mkdir(ctx, "d", 0o700))
		for i := 0; ; i++ {
			err := r.Symlink(ctx, "/d", strings.Repeat("l", i+1))
			if errors.Is(err, ErrQuotaExceeded) {
				break
			}
			must(t, err)
			if i == 100 {
				t.Fatal("links bypass the quota")
			}
		}
		used, err := r.DiskUsage(ctx)
		must(t, err)
		if used > 64<<10 {
			t.Fatal(used)
		}
	})
	t.Run("reserve", func(t *testing.T) {
		r, dir := fixture(t, Config{Options: Options{MinFreeBytes: math.MaxInt64 / 2}})
		must(t, os.Mkdir(filepath.Join(dir, "d"), 0o700))
		wantError(t, r.Symlink(ctx, "d", "l"), ErrNoSpace)
		wantAbsent(t, dir, "l")
	})
	t.Run("usage unknown", func(t *testing.T) {
		r, dir := fixture(t, Config{})
		must(t, r.Mkdir(ctx, "d", 0o700))
		r.invalidate(ErrIO)
		wantError(t, r.Symlink(ctx, "d", "l"), ErrUsageUnknown)
		wantAbsent(t, dir, "l")
	})
	t.Run("cancelled", func(t *testing.T) {
		r, dir := fixture(t, Config{})
		must(t, r.Mkdir(ctx, "d", 0o700))
		ended, cancel := context.WithCancel(ctx)
		cancel()
		wantError(t, r.Symlink(ended, "d", "l"), context.Canceled)
		wantAbsent(t, dir, "l")
	})
}

// TestReadlink: the stored text comes back as it is, whoever made the link;
// nothing is resolved.
// AC: SPEC-0003 AC-50
// Task: TASK-0575 AC-01
func TestReadlink(t *testing.T) {
	r, dir := linkFixture(t, Config{Limits: Limits{PathBytes: 64}})
	ctx := context.Background()
	for i, text := range []string{"f.txt", "/etc/passwd", "../../../etc/shadow", "a/../b//c/", "missing", "/proc/self/root", strings.Repeat("x", 64)} {
		name := "l" + string(rune('0'+i))
		must(t, os.Symlink(text, filepath.Join(dir, "a", name)))
		if got, err := r.Readlink(ctx, "a/"+name); err != nil || got != text {
			t.Fatalf("Readlink = %q, %v; want %q", got, err, text)
		}
	}
	must(t, os.Symlink(strings.Repeat("x", 65), filepath.Join(dir, "long")))
	_, err := r.Readlink(ctx, "long")
	wantError(t, err, ErrLimitExceeded)
	for _, name := range []string{"f.txt", "a", "fifo"} {
		_, err = r.Readlink(ctx, name)
		wantError(t, err, ErrInvalidArgument)
	}
	_, err = r.Readlink(ctx, "missing")
	wantError(t, err, ErrNotFound)
	must(t, os.Symlink("level.dat", filepath.Join(dir, "world", "l")))
	_, err = r.Readlink(ctx, "dirlink/l") // through a link
	wantError(t, err, ErrSymlinkRefused)
	setDenylist(r, denylist(t, "/a/l0"))
	_, err = r.Readlink(ctx, "a/l0")
	wantDenied(t, "a denied link", err)
	_, err = r.Readlink(BypassDenylist(ctx), "a/l0")
	must(t, err)
}

// TestAttackSymlinkIsNotFollowed: no operation reaches the target of a link
// that Symlink made; removing the link leaves the target.
// AC: SPEC-0003 AC-50
// Task: TASK-0575 AC-03
func TestAttackSymlinkIsNotFollowed(t *testing.T) {
	r, dir := linkFixture(t, Config{})
	ctx := context.Background()
	must(t, r.Symlink(ctx, "world/level.dat", "file"))
	must(t, r.Symlink(ctx, "world", "folder"))
	src := func() io.Reader { return strings.NewReader("bad") }
	for _, name := range []string{"file", "folder", "folder/level.dat"} {
		_, err := r.Open(ctx, name, 0)
		wantError(t, err, ErrSymlinkRefused)
		_, err = r.Stat(ctx, name)
		wantError(t, err, ErrSymlinkRefused)
		wantError(t, r.WriteFile(ctx, name, src(), 3, 0o600), ErrSymlinkRefused)
		wantError(t, r.Chmod(ctx, name, 0o777), ErrSymlinkRefused)
		wantError(t, r.Chtimes(ctx, name, time.Unix(1, 0), time.Unix(1, 0)), ErrSymlinkRefused)
		wantError(t, r.Rename(ctx, name, "renamed"), ErrSymlinkRefused)
		if _, _, err = r.CopyFile(ctx, name); err == nil {
			t.Fatal("copied", name)
		}
	}
	_, err := r.OpenDir(ctx, "folder")
	wantError(t, err, ErrSymlinkRefused)
	_, err = r.ReadDir(ctx, "folder", 0, 1)
	wantError(t, err, ErrSymlinkRefused)
	wantError(t, r.Mkdir(ctx, "folder/new", 0), ErrSymlinkRefused)
	wantError(t, r.Remove(ctx, "folder/level.dat"), ErrSymlinkRefused)
	wantError(t, r.Rename(ctx, "f.txt", "folder/f.txt"), ErrSymlinkRefused)
	found, err := r.Search(ctx, ".", SearchOptions{Query: "level.dat", MaxDepth: 10, MaxResults: 10, MaxVisited: 100, MaxDuration: time.Minute})
	must(t, err)
	if len(found.Hits) != 1 {
		t.Fatalf("search went through the link: %+v", found.Hits)
	}
	must(t, r.Remove(ctx, "file"))
	must(t, r.RemoveAll(ctx, "folder"))
	wantAbsent(t, dir, "file", "folder", "renamed", "world/new", "world/f.txt")
	if got := read(t, r, "world/level.dat"); got != "level" {
		t.Fatal(got)
	}
}

// TestAttackSymlinkDenied: a link gives no denied path a second name and
// places nothing at a denied one, whatever the target is now.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-02
func TestAttackSymlinkDenied(t *testing.T) {
	const anchored, folder = "/cfg/secret.yml", "/locked/"
	for _, tc := range []struct {
		what, pattern, name, target string
		allowed                     bool
	}{
		{"a denied target", anchored, "x", "cfg/secret.yml", false},
		{"a denied link name", anchored, "cfg/secret.yml", "/mine/f", false},
		{"the folder of a denied file", anchored, "x", "cfg", false},
		{"a folder in the place of cfg", "/new/secret.yml", "new", "mine", false},
		{"an empty folder in the place of cfg", "/new/secret.yml", "new", "empty", false},
		{"a file in the place of cfg", "/new/secret.yml", "new", "mine/f", false},
		{"a link that means cfg from its folder", anchored, "cfg/x", ".", false},
		{"the root, where the pattern starts", anchored, "mine/x", "/", false},
		{"a folder pattern, target a folder", folder, "locked", "mine", false},
		{"a folder pattern, target a file", folder, "locked", "mine/f", false},
		{"a globstar below a folder", "/cfg/**/secret.yml", "x", "cfg/sub", false},
		{"a globstar pattern at the link", "/new/**/secret.yml", "new", "mine", false},
		{"a wildcard folder", "/n*/secret.yml", "new", "empty", false},
		{"a negated pattern", "!/new/secret.yml", "new", "mine", false},
		{"a name denied only as a file", "/new !/new/", "new", "mine", false},
		{"a target denied only as a file", "/mine !/mine/", "x", "mine", false},
		{"a missing denied target", anchored + "x", "x", "cfg/secret.ymlx", false},
		{"unrelated names", anchored, "x", "mine", true},
		{"unrelated names in folders", anchored, "mine/x", "/empty", true},
		{"a file beside a denied one", anchored, "x", "cfg/ok.yml", true},
		{"a pattern without a slash", "secret.yml", "new", "mine", true},
		{"a pattern without a slash, its folder", "secret.yml", "x", "cfg", true},
		{"a pattern without a slash, the target", "secret.yml", "x", "cfg/secret.yml", false},
		{"no list", "", "x", "cfg/secret.yml", true},
	} {
		t.Run(tc.what, func(t *testing.T) {
			r, dir := fixture(t, Config{})
			ctx := context.Background()
			for _, d := range []string{"cfg/sub", "mine", "empty"} {
				must(t, r.MkdirAll(ctx, d, 0o700))
			}
			for _, f := range []string{"cfg/ok.yml", "mine/f"} {
				must(t, r.Create(ctx, f, strings.NewReader("x"), 1, 0o600))
			}
			if tc.name != "cfg/secret.yml" {
				must(t, r.Create(ctx, "cfg/secret.yml", strings.NewReader("x"), 1, 0o600))
			}
			setDenylist(r, denylist(t, strings.Fields(tc.pattern)...))
			err := r.Symlink(ctx, tc.target, tc.name)
			if tc.allowed {
				must(t, err)
				return
			}
			wantDenied(t, tc.what, err)
			wantAbsent(t, dir, tc.name)
			if tc.what != "a missing denied target" {
				must(t, r.Symlink(BypassDenylist(ctx), tc.target, tc.name))
			}
		})
	}
	t.Run("list not loaded", func(t *testing.T) {
		r, dir := fixture(t, Config{Denylist: NewDenylistSource()})
		must(t, os.Mkdir(filepath.Join(dir, "d"), 0o700))
		wantError(t, r.Symlink(context.Background(), "d", "l"), ErrDenylistPending)
		wantAbsent(t, dir, "l")
	})
}

// TestAttackRenameMovesLink: a rename must not bring an allowed link to a
// place where it names a denied path or leaves the root. Rename itself never
// moves a single link.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-02
func TestAttackRenameMovesLink(t *testing.T) {
	for _, tc := range []struct {
		what, pattern, link, text, from, to string
		allowed                             bool
	}{
		{"the link gets the name of a denied folder", "/new/cfg/secret.yml", "d/cfg", "../mine", "d", "new", false},
		{"deeper in the tree", "/new/s/cfg/secret.yml", "d/s/cfg", "../../mine", "d", "new", false},
		{"the link gets a name denied as a folder", "/new/cfg/", "d/cfg", "../mine", "d", "new", false},
		{"the link leaves such a place", "/d/cfg/secret.yml", "d/cfg", "../mine", "d", "new", false},
		{"the text means a denied folder there", "/up/cfg/secret.yml", "d/x", "../cfg", "d", "up/d", false},
		{"the same, deeper in the tree", "/up/cfg/secret.yml", "d/s/x", "../../cfg", "d", "up/d", false},
		{"the text means a denied file there", "/up/f", "d/x", "../f", "d", "up/d", false},
		{"the text means a folder denied there", "/up/cfg/", "d/x", "../cfg", "d", "up/d", false},
		// A text that starts to leave the root can come back by the name of the
		// mount (/home/container/cfg): refused with and without a list.
		{"leaves the root there", "/cfg/secret.yml", "up/s/x", "../..", "up/s", "s", false},
		{"leaves the root there, no list", "", "up/s/x", "../..", "up/s", "s", false},
		{"comes back through the mount", "/cfg/secret.yml", "up/s/x", "../../home/container/cfg", "up/s", "s", false},
		{"comes back through the mount, no list", "", "up/s/x", "../../home/container/cfg", "up/s", "s", false},
		{"leaves from a deeper folder, no list", "", "up/s/in/x", "../../../mine", "up/s", "s", false},
		{"left before from two levels, no list", "", "up/s/x", "../../../root/mine", "up/s", "s", true},
		{"left before", "/cfg/secret.yml", "d/x", "../../home/container/cfg", "d", "new", false},
		{"left before, no list", "", "d/x", "../../home/container/cfg", "d", "new", true},
		{"stays inside nearer to the root, no list", "", "up/s/x", "../mine", "up/s", "s", true},
		{"an absolute text nearer to the root, no list", "", "up/s/x", "/up/cfg", "up/s", "s", true},
		{"the text means the root from below", "/cfg/secret.yml", "d/x", "../..", "d", "up/d", false},
		{"an absolute text of the container", "/up/cfg/secret.yml", "d/x", "/up/cfg", "d", "up/d", true},
		{"the target moves along", "/cfg/secret.yml", "d/x", "in", "d", "new", true},
		{"a pattern without a slash", "secret.yml", "d/cfg", "../mine", "d", "new", true},
		{"no list", "", "d/cfg", "../mine", "d", "cfg", true},
	} {
		t.Run(tc.what, func(t *testing.T) {
			r, dir := fixture(t, Config{})
			ctx := context.Background()
			for _, d := range []string{"mine", "d/s", "d/in", "up/s/in"} {
				must(t, r.MkdirAll(ctx, d, 0o700))
			}
			must(t, os.Symlink(tc.text, filepath.Join(dir, tc.link)))
			setDenylist(r, denylist(t, strings.Fields(tc.pattern)...))
			err := r.Rename(ctx, tc.from, tc.to)
			if tc.allowed {
				must(t, err)
				return
			}
			wantDenied(t, tc.what, err)
			wantAbsent(t, dir, tc.to)
			if text, err := os.Readlink(filepath.Join(dir, tc.link)); err != nil || text != tc.text {
				t.Fatal(text, err)
			}
			err = r.Rename(BypassDenylist(ctx), tc.from, tc.to)
			if strings.HasPrefix(tc.what, "leaves") || strings.HasPrefix(tc.what, "comes back") {
				wantDenied(t, tc.what+", bypass", err)
				return
			}
			must(t, err)
		})
	}
	t.Run("more entries than the walk", func(t *testing.T) {
		// Without a list the rename goes on; with one it is refused.
		r, dir := fixture(t, Config{Limits: Limits{WalkEntries: 1}})
		ctx := context.Background()
		must(t, r.MkdirAll(ctx, "up/s/a", 0o700))
		must(t, r.Mkdir(ctx, "up/s/b", 0o700))
		must(t, os.Symlink("../../..", filepath.Join(dir, "up/s/a/x")))
		must(t, os.Symlink("../../..", filepath.Join(dir, "up/s/b/x")))
		must(t, r.Rename(ctx, "up/s", "s"))
		must(t, os.Rename(filepath.Join(dir, "s"), filepath.Join(dir, "up/s")))
		setDenylist(r, denylist(t, "/cfg/secret.yml"))
		if err := r.Rename(ctx, "up/s", "s"); err == nil {
			t.Fatal("moved without a complete check")
		}
	})
	t.Run("a single link", func(t *testing.T) {
		r, dir := fixture(t, Config{})
		ctx := context.Background()
		must(t, r.Mkdir(ctx, "mine", 0o700))
		setDenylist(r, denylist(t, "/cfg/secret.yml"))
		must(t, r.Symlink(ctx, "mine", "x"))
		wantError(t, r.Rename(ctx, "x", "cfg"), ErrSymlinkRefused)
		wantAbsent(t, dir, "cfg")
	})
	t.Run("a text over the limit", func(t *testing.T) {
		r, dir := fixture(t, Config{Limits: Limits{PathBytes: 32}})
		ctx := context.Background()
		must(t, r.Mkdir(ctx, "d", 0o700))
		must(t, os.Symlink(strings.Repeat("x", 33), filepath.Join(dir, "d/x")))
		setDenylist(r, denylist(t, "/cfg/secret.yml"))
		wantError(t, r.Rename(ctx, "d", "e"), ErrLimitExceeded)
	})
	t.Run("removal keeps its rules", func(t *testing.T) {
		r, dir := fixture(t, Config{})
		ctx := context.Background()
		must(t, r.Mkdir(ctx, "d", 0o700))
		must(t, os.Symlink("../cfg", filepath.Join(dir, "d/x")))
		setDenylist(r, denylist(t, "/cfg/secret.yml", "/d/x/"))
		must(t, r.RemoveAll(ctx, "d"))
	})
}

var aliasPatterns = []string{"/a/b", "/a/b/c", "/b/**/c", "/a/*/b", "/a/b/c/", "/c/a", "/*/a/b", "/d/", "d"}

// TestAttackRenameAliases moves a directory with a link to every place, for
// every kind of pattern and target, with the check of TestAttackLinkAliases.
// Task: TASK-0575 AC-02
func TestAttackRenameAliases(t *testing.T) {
	letters := []string{"a", "b", "c"}
	ctx := context.Background()
	moved, denied := 0, 0
	for _, pattern := range aliasPatterns {
		r, dir := fixture(t, Config{})
		host, err := filepath.EvalSymlinks(dir)
		must(t, err)
		for _, d := range []string{"a", "b/a", "x/a", "x/b"} {
			must(t, r.MkdirAll(ctx, d, 0o700))
		}
		list := denylist(t, pattern)
		setDenylist(r, list)
		for _, text := range []string{"..", "../a", "../b", "../b/a", "a", "."} {
			for _, to := range []string{"c", "a/a", "a/b", "a/c", "b/b", "b/c", "b/a/b", "b/a/c"} {
				must(t, os.Symlink(text, filepath.Join(dir, "x/c"))) // the link x/c
				err := r.Rename(ctx, "x", to)
				switch {
				case err == nil:
					moved++
					checkAliases(t, list, host, letters, "", pattern+", "+text+", "+to)
					must(t, r.Rename(BypassDenylist(ctx), to, "x"))
				case errors.Is(err, ErrDenied):
					denied++
				default:
					t.Fatal(err)
				}
				must(t, os.Remove(filepath.Join(dir, "x/c")))
			}
		}
	}
	if moved < 50 || denied < 50 {
		t.Fatalf("%d moved, %d refused", moved, denied)
	}
	t.Log(moved, denied)
}

// TestAttackLinkAliases plays a subuser who may only use the operations of
// this package, in any order, against lists of anchored patterns. Whatever
// they do, the list must decide every name that the server's process can use
// for a path as it decides the path itself.
// Task: TASK-0575 AC-02
func TestAttackLinkAliases(t *testing.T) {
	letters := []string{"a", "b", "c", "d"}
	ctx := context.Background()
	links, moves, denied := 0, 0, 0
	for seed := range uint64(90) {
		rng := rand.New(rand.NewPCG(seed, 575)) //nolint:gosec // reproducible test data
		r, dir := fixture(t, Config{})
		host, err := filepath.EvalSymlinks(dir)
		must(t, err)
		list := denylist(t, aliasPatterns[int(seed)%len(aliasPatterns)])
		setDenylist(r, list)
		name := func() string {
			parts := make([]string, 1+rng.IntN(5)/2) // mostly one or two
			for i := range parts {
				parts[i] = letters[rng.IntN(len(letters))]
			}
			return strings.Join(parts, "/")
		}
		// existing picks an entry that is there, mostly, so that most
		// operations have an effect.
		existing := func() string {
			var names []string
			must(t, filepath.WalkDir(dir, func(p string, _ iofs.DirEntry, err error) error {
				if p != dir {
					names = append(names, strings.TrimPrefix(p, dir+"/"))
				}
				return err
			}))
			if len(names) == 0 {
				return name()
			}
			return names[rng.IntN(len(names))]
		}
		for range 60 {
			var err error
			switch rng.IntN(8) {
			case 0, 1:
				err = r.Mkdir(ctx, name(), 0o700)
			case 2:
				err = r.Create(ctx, name(), strings.NewReader("x"), 1, 0o600)
			case 3, 4:
				if err = r.Symlink(ctx, "/"+existing(), name()); err == nil {
					links++
				}
			case 5, 6:
				if err = r.Rename(ctx, existing(), name()); err == nil {
					moves++
				}
			case 7:
				err = r.Remove(ctx, existing())
			}
			if errors.Is(err, ErrDenied) {
				denied++
			}
		}
		checkAliases(t, list, host, letters, "", fmt.Sprintf("seed %d", seed))
	}
}

// checkAliases compares the decisions for name, spelled as the process may
// spell it, and for the path it reaches, three levels deep.
func checkAliases(t *testing.T, list *Denylist, host string, letters []string, name, what string) {
	t.Helper()
	reached, err := filepath.EvalSymlinks(filepath.Join(host, name))
	if err != nil {
		return // missing, dangling or a loop
	}
	real, err := filepath.Rel(host, reached)
	must(t, err)
	if real == ".." || strings.HasPrefix(real, "../") {
		t.Fatalf("%s: %s reaches %s", what, name, reached)
	}
	if strings.Count(name, "/") > 3 {
		return
	}
	for _, l := range letters {
		spelled, is := path.Join(name, l), path.Join(real, l)
		for _, dir := range []bool{false, true} {
			if list.Match(spelled, dir) != list.Match(is, dir) {
				t.Fatalf("%s: %s (denied: %v) reaches %s (denied: %v)", what, spelled, list.Match(spelled, dir), is, list.Match(is, dir))
			}
		}
		checkAliases(t, list, host, letters, spelled, what)
	}
}

// TestAttackSymlinkSwap: directories that become links while a link is made
// or read never let it appear, or be read, outside the root.
// Task: TASK-0575 negative case 1
func TestAttackSymlinkSwap(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 32 << 20})
	ctx := context.Background()
	outside := outsideTree(t)
	must(t, os.Symlink("outside-text", filepath.Join(outside, "l")))
	before := snapshot(t, outside)
	must(t, r.Mkdir(ctx, "live", 0o700))
	must(t, r.Create(ctx, "live/marker", strings.NewReader("inside"), 6, 0o600))
	stop := swapDirectory(t, r, dir, outside)
	made := 0
	for range 2000 {
		if r.Symlink(ctx, "marker", "live/l") == nil { // the link's folder is swapped
			made++
		}
		if text, err := r.Readlink(ctx, "live/l"); err == nil && text != "marker" {
			t.Fatalf("read %q", text)
		}
		_ = r.Remove(ctx, "live/l")
		if r.Symlink(ctx, "live/marker", "t") == nil { // the target's folder is swapped
			must(t, r.Remove(ctx, "t"))
		}
	}
	stop()
	if made == 0 {
		t.Fatal("no link was made between the swaps")
	}
	assertSnapshot(t, outside, before)
}

// TestOwnLinkLeavesOthers: an entry swapped in for the new link keeps its
// owner and is reported.
// Task: TASK-0575 negative case 1
func TestOwnLinkLeavesOthers(t *testing.T) {
	r, dir := linkFixture(t, Config{})
	for _, name := range []string{"f.txt", "world", "fifo"} {
		if _, err := ownLink(r.dir, name, r.cfg.Options.Owner); err == nil {
			t.Fatal("changed the owner of", name)
		}
	}
	st, err := ownLink(r.dir, "filelink", r.cfg.Options.Owner)
	must(t, err)
	var now unix.Stat_t
	must(t, unix.Lstat(filepath.Join(dir, "filelink"), &now))
	if identityOf(st) != identityOf(now) || now.Mode&unix.S_IFMT != unix.S_IFLNK {
		t.Fatal("another entry")
	}
}

// checkLinks fails when a link below dir that is not in known leads out of
// dir (dangling ones included) or stores an absolute text.
func checkLinks(t testing.TB, dir string, known ...string) {
	t.Helper()
	must(t, filepath.WalkDir(dir, func(p string, e iofs.DirEntry, err error) error {
		if err != nil || e.Type()&iofs.ModeSymlink == 0 {
			return err
		}
		name, err := filepath.Rel(dir, p)
		if err != nil || slices.Contains(known, name) {
			return err
		}
		text, err := os.Readlink(p)
		if err != nil {
			return err
		}
		if to := path.Join(path.Dir(name), text); path.IsAbs(text) || to == ".." || strings.HasPrefix(to, "../") {
			t.Fatalf("%s -> %q leads out of the root", name, text)
		}
		return nil
	}))
}
