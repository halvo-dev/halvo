//go:build linux || darwin

package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
)

func regular(name, data string) tarEntry {
	return tarEntry{hdr: tar.Header{Name: name}, data: data}
}

// merge stores data as src and merges it into dest.
func (e *env) merge(t testing.TB, src string, data []byte, dest string, lim Limits) (Result, error) {
	t.Helper()
	e.put(t, src, data)
	return e.mergeWith(t, context.Background(), src, dest, lim, func() error { return nil }, nil)
}

// mergeWith merges src into dest and removes the staging directory, which
// must be there in every case.
func (e *env) mergeWith(t testing.TB, ctx context.Context, src, dest string, lim Limits, publishing func() error, report func(Progress)) (Result, error) { //nolint:revive // the test comes first in every helper here
	t.Helper()
	e.n++
	staging, err := e.root.CreateStaging(context.Background(), fmt.Sprintf("extract-%d", e.n))
	must(t, err)
	res, err := Merge(ctx, e.root, src, dest, staging, lim, publishing, report)
	if _, serr := os.Lstat(filepath.Join(e.area, staging.Name)); serr != nil {
		t.Fatalf("staging: %v", serr)
	}
	e.cleanup(t, staging)
	return res, err
}

// files renders the tree below dir, read with os: names, types and contents.
func files(t testing.TB, dir string) string {
	t.Helper()
	var out []string
	must(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case d.IsDir():
			out = append(out, rel+"/")
		case d.Type().IsRegular():
			b, err := os.ReadFile(p) //nolint:gosec // below the test directory
			if err != nil {
				return err
			}
			if len(b) > 40 {
				b = append(b[:40:40], '~')
			}
			out = append(out, rel+"="+string(b))
		default:
			target, _ := os.Readlink(p)
			out = append(out, rel+"@"+target)
		}
		return nil
	}))
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// SPEC-0003 AC-53: a merge adds new files and directories, replaces regular
// files, keeps everything else and counts what it left out, for a directory
// and for the server's root.
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestMergeFollowsTheConflictRule(t *testing.T) {
	for _, dest := range []string{"plugins", "."} {
		t.Run(dest, func(t *testing.T) {
			e := newEnv(t, 0)
			ctx := context.Background()
			dir := filepath.Join(e.dir, dest)
			outside := t.TempDir()
			must(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("untouched"), 0o600))
			must(t, e.root.MkdirAll(ctx, filepath.Join(dest, "cfg/old"), 0))
			must(t, e.root.MkdirAll(ctx, filepath.Join(dest, "was-dir"), 0))
			for name, data := range map[string]string{"cfg/a.yml": "old a", "cfg/keep.yml": "keep", "was-file": "file", "linked": "linked", "blocked.jar": "old jar"} {
				must(t, e.root.Create(ctx, filepath.Join(dest, name), strings.NewReader(data), int64(len(data)), 0))
			}
			must(t, os.Link(filepath.Join(dir, "linked"), filepath.Join(dir, "alias")))
			must(t, os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "link")))
			must(t, os.Symlink(outside, filepath.Join(dir, "linkdir")))
			must(t, unix.Mkfifo(filepath.Join(dir, "pipe"), 0o600))
			deny(t, e, "*.jar")
			src := filepath.Join(dest, "in.tar.xz")
			res, err := e.merge(t, src, xzed(t, makeTar(t,
				regular("cfg/a.yml", "new a"),
				regular("cfg/b.yml", "new b"),
				regular("fresh/deep/c.yml", "c"),
				regular("was-dir", "a file now"),
				regular("was-file/x", "below a file"),
				regular("linked", "x"),
				regular("link", "x"),
				regular("linkdir/evil", "x"),
				regular("pipe", "x"),
				regular("blocked.jar", "x"),
				regular("fresh/also.jar", "x"),
				regular("in.tar.xz", "the archive itself"),
				tarEntry{hdr: tar.Header{Name: "newlink", Typeflag: tar.TypeSymlink, Linkname: "/etc"}},
				tarEntry{hdr: tar.Header{Name: "newdev", Typeflag: tar.TypeBlock, Devmajor: 8}},
			)), dest, DefaultLimits())
			must(t, err)
			// Conflicts: was-dir, was-file and the file below it, linked,
			// link, linkdir and the file below it, pipe, the archive.
			want := Skips{Links: 1, Specials: 1, Conflicts: 9, Denied: 2}
			if res.SkippedBy != want || res.Skipped != 13 || res.Entries != 14 || res.Published < 4 {
				t.Fatalf("result %+v, want skips %+v", res, want)
			}
			must(t, os.Remove(filepath.Join(dir, "in.tar.xz")))
			got := files(t, dir)
			for _, line := range []string{
				"alias=linked", "blocked.jar=old jar", "cfg/", "cfg/a.yml=new a", "cfg/b.yml=new b", "cfg/keep.yml=keep", "cfg/old/",
				"fresh/", "fresh/deep/", "fresh/deep/c.yml=c", "link@" + filepath.Join(outside, "secret"), "linkdir@" + outside,
				"linked=linked", "pipe@", "was-dir/", "was-file=file",
			} {
				if !strings.Contains("\n"+got+"\n", "\n"+line+"\n") {
					t.Errorf("missing %q", line)
				}
			}
			if n := strings.Count(got, "\n") + 1; n != 17 { // with "./"
				t.Errorf("%d entries:\n%s", n, got)
			}
			if files(t, outside) != "./\nsecret=untouched" {
				t.Fatal("the merge left the root")
			}
		})
	}
}

// The archive that is being extracted survives an entry of its own name.
func TestMergeKeepsTheArchiveItself(t *testing.T) {
	e := newEnv(t, 0)
	data := makeZip(t, zipEntry{name: "sub/in.zip", data: "other"}, zipEntry{name: "in.zip", data: "self"})
	res, err := e.merge(t, "in.zip", data, ".", DefaultLimits())
	must(t, err)
	if e.content(t, "in.zip") != string(data) || e.content(t, "sub/in.zip") != "other" || res.SkippedBy != (Skips{Conflicts: 1}) {
		t.Fatalf("result %+v", res)
	}
}

// SPEC-0003 AC-54: a single-file decompression under merge replaces an
// existing file of the output name and treats anything else there as a
// conflict; a denied name is counted.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01, AC-02
func TestMergeSingleFile(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	for _, c := range compressors {
		must(t, e.root.MkdirAll(ctx, "db", 0))
		e.put(t, "db/dump.sql", []byte("old"))
		res, err := e.merge(t, "db/dump.sql"+c.ext, c.pack(t, []byte("restored")), "db", DefaultLimits())
		must(t, err)
		if e.content(t, "db/dump.sql") != "restored" || res.Published != 1 || res.Skipped != 0 || res.Entries != 1 {
			t.Fatalf("%s: %+v", c.ext, res)
		}
		must(t, e.root.RemoveAll(ctx, "db"))
	}
	must(t, e.root.MkdirAll(ctx, "a/dump.sql", 0))
	res, err := e.merge(t, "dump.sql.gz", gzipped(t, []byte("x")), "a", DefaultLimits())
	if err != nil || res.SkippedBy != (Skips{Conflicts: 1}) || res.Published != 0 {
		t.Fatalf("directory at the output name: %+v, %v", res, err)
	}
	deny(t, e, "*.jar")
	res, err = e.merge(t, "a.jar.gz", gzipped(t, []byte("x")), "a", DefaultLimits())
	if err != nil || res.SkippedBy != (Skips{Denied: 1}) || res.Published != 0 {
		t.Fatalf("denied output name: %+v, %v", res, err)
	}
}

// SPEC-0003 AC-53, AC-54: whatever stops the extraction (an unsafe name, a
// bomb, a lie, a full quota) stops it before anything is published, in every
// format: publishing never runs and the destination is unchanged.
// AC: SPEC-0003 AC-53
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-02
func TestAttackMergeRefusedArchives(t *testing.T) {
	e := newEnv(t, 8<<20)
	ctx := context.Background()
	must(t, e.root.MkdirAll(ctx, "dest/world", 0))
	e.put(t, "dest/a", []byte("old"))
	before := files(t, filepath.Join(e.dir, "dest"))
	first := regular("a", "new")
	bomb := DefaultLimits()
	bomb.MaxRatio, bomb.RatioGraceBytes = 10, 64<<10
	corrupt := makeTar(t, first, regular("b", strings.Repeat("b", 4000)))
	noise := strings.Repeat("0123456789abcdef", 600_000) // 9.6 MB, above the quota
	zipped := makeZip(t, zipEntry{name: "a", data: "new"}, zipEntry{name: "../evil", data: "x"})
	check := func(name string, data []byte, lim Limits, want error) {
		t.Helper()
		e.put(t, "in", data)
		res, err := e.mergeWith(t, ctx, "in", "dest", lim, func() error { t.Errorf("%s: publishing", name); return nil }, nil)
		if !errors.Is(err, want) || res.Published != 0 {
			t.Errorf("%s: %+v, %v, want %v", name, res, err, want)
		}
		must(t, e.root.Remove(ctx, "in"))
		if got := files(t, filepath.Join(e.dir, "dest")); got != before {
			t.Fatalf("%s changed the destination:\n%s", name, got)
		}
	}
	check("zip slip", zipped, DefaultLimits(), ErrUnsafeEntry)
	check("not an archive", []byte("plain"), DefaultLimits(), ErrInvalid)
	for _, c := range compressors {
		check("tar slip in "+c.ext, c.pack(t, append(makeTar(t, first)[:1024:1024], rawTar("../evil", '0', "x")...)), DefaultLimits(), ErrUnsafeEntry)
		check("truncated tar in "+c.ext, c.pack(t, corrupt[:2048]), DefaultLimits(), ErrInvalid)
		check("ratio bomb in "+c.ext, c.pack(t, makeTar(t, first, regular("zeros", strings.Repeat("\x00", 1<<20)))), bomb, ErrLimit)
		check("collision in "+c.ext, c.pack(t, makeTar(t, first, first)), DefaultLimits(), ErrInvalid)
	}
	check("quota", gzipped(t, makeTar(t, first, regular("big", noise))), DefaultLimits(), fs.ErrQuotaExceeded)
	if _, err := os.Lstat(filepath.Join(filepath.Dir(e.dir), "evil")); !os.IsNotExist(err) {
		t.Fatal("wrote outside the root")
	}
}

// The destination of a merge exists, is a directory and is not denied; no
// link leads to it.
// AC: SPEC-0003 AC-53
func TestAttackMergeDestinationKinds(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	outside := t.TempDir()
	must(t, e.root.MkdirAll(ctx, "real/sub", 0))
	must(t, e.root.MkdirAll(ctx, "secret", 0))
	e.put(t, "file", []byte("x"))
	must(t, os.Symlink(outside, filepath.Join(e.dir, "link")))
	must(t, os.Symlink("real", filepath.Join(e.dir, "inner")))
	deny(t, e, "secret/")
	e.put(t, "in.zip", makeZip(t, zipEntry{name: "a", data: "x"}))
	for dest, want := range map[string]error{
		"missing":   fs.ErrNotFound,
		"file":      fs.ErrNotRegular,
		"link":      fs.ErrNotRegular,
		"inner/sub": fs.ErrSymlinkRefused,
		"secret":    fs.ErrDenied,
		"":          fs.ErrInvalidPath,
		"..":        fs.ErrOutsideRoot,
		"real/..":   fs.ErrOutsideRoot,
	} {
		if err := MergeDestination(ctx, e.root, dest); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", dest, err, want)
		}
		_, err := e.mergeWith(t, ctx, "in.zip", dest, DefaultLimits(), func() error { t.Errorf("%q: publishing", dest); return nil }, nil)
		if !errors.Is(err, want) {
			t.Errorf("merge into %q: %v, want %v", dest, err, want)
		}
	}
	if files(t, outside) != "./" || files(t, filepath.Join(e.dir, "real")) != "./\nsub/" {
		t.Fatal("a refused destination received an entry")
	}
}

// SPEC-0003 AC-53: publishing starts after the whole archive is staged and
// only with the caller's consent; a merge that ends while it publishes stops
// at the next entry, keeps what is there and says how much.
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestMergePublishingAndStop(t *testing.T) {
	e := newEnv(t, 0)
	must(t, e.root.MkdirAll(context.Background(), "dest", 0))
	dir := filepath.Join(e.dir, "dest")
	e.put(t, "in.tar", makeTar(t, regular("a", "1"), regular("b", "2"), regular("c", "3"), regular("d/e", "4")))

	broken := errors.New("journal")
	res, err := e.mergeWith(t, context.Background(), "in.tar", "dest", DefaultLimits(), func() error {
		if got := files(t, dir); got != "./" {
			t.Errorf("published before publishing: %s", got)
		}
		return broken
	}, nil)
	if !errors.Is(err, broken) || res.Published != 0 || res.Entries != 4 || files(t, dir) != "./" {
		t.Fatalf("refused publishing: %+v, %v", res, err)
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	stop := errors.New("revoked")
	var last Progress
	res, err = e.mergeWith(t, ctx, "in.tar", "dest", DefaultLimits(), func() error { return nil }, func(p Progress) {
		last = p
		if p.Published == 2 {
			cancel(stop)
		}
	})
	if !errors.Is(err, stop) || res.Published != 2 || last.Published != 2 || last.Entries != 4 {
		t.Fatalf("stopped merge: %+v, last report %+v, %v", res, last, err)
	}
	if got := files(t, dir); got != "./\na=1\nb=2" {
		t.Fatalf("after the stop:\n%s", got)
	}

	res, err = e.mergeWith(t, context.Background(), "in.tar", "dest", DefaultLimits(), func() error { return nil }, nil)
	must(t, err)
	if got := files(t, dir); got != "./\na=1\nb=2\nc=3\nd/\nd/e=4" || res.Published != 4 || res.Skipped != 0 {
		t.Fatalf("second merge: %+v\n%s", res, got)
	}
}

// S-06: a merge needs the whole extracted size free, also when it only
// replaces files, and leaves the accounting exact.
// AC: SPEC-0003 AC-53
func TestMergeNeedsTheStagedSize(t *testing.T) {
	e := newEnv(t, 5<<20)
	must(t, e.root.MkdirAll(context.Background(), "dest", 0))
	big := bytes.Repeat([]byte("0123456789abcdef"), 2<<16) // 2 MiB
	e.put(t, "dest/big", big)
	data := gzipped(t, makeTar(t, regular("big", string(big))))
	res, err := e.merge(t, "fits.tar.gz", data, "dest", DefaultLimits())
	if err != nil || res.Published != 1 {
		t.Fatalf("replacement that fits: %+v, %v", res, err)
	}
	_, used, _ := e.root.UsageState()
	actual, err := e.root.DiskUsage(context.Background())
	must(t, err)
	if used != actual {
		t.Fatalf("accounted %d bytes, on disk %d", used, actual)
	}
	e.put(t, "filler", make([]byte, 2<<20))
	if res, err = e.merge(t, "full.tar.gz", data, "dest", DefaultLimits()); !errors.Is(err, fs.ErrQuotaExceeded) || res.Published != 0 {
		t.Fatalf("replacement without room to stage: %+v, %v", res, err)
	}
}

// A merge without the private recovery area is refused (D44).
func TestMergeWithoutRecoveryArea(t *testing.T) {
	r, err := fs.New(context.Background(), t.TempDir(), fs.Config{QuotaBytes: 1 << 20, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}})
	must(t, err)
	defer func() { _ = r.Close(context.Background()) }()
	if _, err = Merge(context.Background(), r, "a", ".", fs.TempRecord{}, Limits{}, func() error { return nil }, nil); !errors.Is(err, fs.ErrNoRecovery) {
		t.Fatal(err)
	}
}
