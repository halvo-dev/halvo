//go:build linux || darwin

package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
)

type restoreTarEntry struct {
	name, link, body string
	kind             byte
	mode             int64
	mtime            time.Time
}

func restoreTar(t testing.TB, entries ...restoreTarEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0644
		}
		kind := e.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: kind, Mode: mode, Uid: 0, Gid: 0, ModTime: e.mtime}
		if kind == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		must(t, w.WriteHeader(h))
		if h.Size > 0 {
			_, err := io.WriteString(w, e.body)
			must(t, err)
		}
	}
	must(t, w.Close())
	return b.Bytes()
}
func restoreEnv(t testing.TB, limits fs.RestoreLimits) (*env, *fs.FenceOwner, *fs.RestoreStaging) {
	t.Helper()
	e := newEnv(t, 64<<20)
	// Roots share a default gate, but callers normally get it from the data
	// directory identity. This fixture opens with an explicitly shared gate.
	must(t, e.root.Close(context.Background()))
	g := fs.NewRepairGate()
	r, err := fs.New(context.Background(), e.dir, fs.Config{QuotaBytes: 64 << 20, Gate: g, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}, TempManifest: e.m, RootID: rootID, RecoveryDir: e.area, ScanBudget: fs.ScanBudget{MaxEntries: 10_000_000}})
	must(t, err)
	e.root = r
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	o, err := g.AcquireFence(context.Background(), "restore", r)
	must(t, err)
	t.Cleanup(o.Release)
	s, err := r.OpenRestoreStaging(context.Background(), o, limits)
	must(t, err)
	return e, o, s
}

// AC: SPEC-0006 AC-08
func TestExtractStreamRestoreFilesLinksAndModes(t *testing.T) {
	e, o, s := restoreEnv(t, fs.RestoreLimits{})
	data := restoreTar(t,
		restoreTarEntry{name: "data/", kind: tar.TypeDir, mode: 0755},
		restoreTarEntry{name: "data/dir/", kind: tar.TypeDir, mode: 07777},
		restoreTarEntry{name: "data/dir/file", body: "content", mode: 06754},
		restoreTarEntry{name: "data/hard", kind: tar.TypeLink, link: "data/dir/file"},
		restoreTarEntry{name: "data/dir/link", kind: tar.TypeSymlink, link: "../hard"},
	)
	progress := 0
	got, err := ExtractStream(context.Background(), s, bytes.NewReader(data), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 1 << 20}, RootPrefix: "data"}, func(Progress) { progress++ })
	must(t, err)
	if got.Entries != 5 || got.Bytes != 7 || got.Skipped != 0 || progress != 1 {
		t.Fatal(got, progress)
	}
	stats, err := e.root.VerifyTree(context.Background(), s.Record(), fs.VerifyLimits{})
	must(t, err)
	if stats.Bytes != 7 || stats.Files != 2 || stats.Symlinks != 1 {
		t.Fatal(stats)
	}
	stage := filepath.Join(e.area, s.Record().Name)
	var a, b unix.Stat_t
	must(t, unix.Lstat(filepath.Join(stage, "dir/file"), &a))
	must(t, unix.Lstat(filepath.Join(stage, "hard"), &b))
	if a.Ino != b.Ino || a.Nlink != 2 || a.Mode&07777 != 0754 || int(a.Uid) != owner().UID || int(a.Gid) != owner().GID {
		t.Fatal(a, b)
	}
	if len(entriesAt(t, e.dir)) != 0 {
		t.Fatal("extract published before verification")
	}
	var cursor fs.PublishCursor
	for {
		var done bool
		cursor, done, err = e.root.PublishTree(context.Background(), o, s.Record(), fs.PublishReplace, cursor, fs.Budget{Entries: 1})
		must(t, err)
		if done {
			break
		}
	}
	if got, err := os.ReadFile(filepath.Join(e.dir, "dir/file")); err != nil || string(got) != "content" {
		t.Fatal(string(got), err)
	}
}

// AC: SPEC-0006 AC-08
func TestAttackExtractStreamUnsafeEntries(t *testing.T) {
	for _, e := range []restoreTarEntry{
		{name: "../escape", body: "bad"}, {name: "/absolute", body: "bad"}, {name: "a/../../escape", body: "bad"},
		{name: "link", kind: tar.TypeSymlink, link: "../escape"}, {name: "link", kind: tar.TypeSymlink, link: "/etc/passwd"},
		{name: "hard", kind: tar.TypeLink, link: "live"}, {name: "hard", kind: tar.TypeLink, link: "../foreign/file"},
		{name: "device", kind: tar.TypeChar}, {name: "device", kind: tar.TypeBlock}, {name: "fifo", kind: tar.TypeFifo},
		{name: "slash\\name", body: "bad"},
	} {
		t.Run(fmt.Sprintf("%d-%s", e.kind, strings.ReplaceAll(e.name, "/", "_")), func(t *testing.T) {
			env, _, stage := restoreEnv(t, fs.RestoreLimits{})
			_, err := ExtractStream(context.Background(), stage, bytes.NewReader(restoreTar(t, e)), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 1 << 20}, AbortAbsoluteSymlinks: true}, nil)
			if err == nil {
				t.Fatal("unsafe entry accepted")
			}
			if len(entriesAt(t, env.dir)) != 0 {
				t.Fatal("failed extraction changed live tree")
			}
			must(t, stage.Discard(context.Background()))
		})
	}
	// An earlier symlink cannot become an extraction parent, even if its
	// literal target points inside the staging tree.
	_, _, s := restoreEnv(t, fs.RestoreLimits{})
	_, err := ExtractStream(context.Background(), s, bytes.NewReader(restoreTar(t,
		restoreTarEntry{name: "link", kind: tar.TypeSymlink, link: "safe"},
		restoreTarEntry{name: "link/file", body: "bad"},
	)), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 1 << 20}}, nil)
	if err == nil {
		t.Fatal("symlink parent accepted")
	}
}

// AC: SPEC-0006 AC-08
func TestExtractStreamRestoreLimits(t *testing.T) {
	for _, test := range []struct {
		name    string
		entries []restoreTarEntry
		lim     fs.RestoreLimits
		want    error
	}{
		{"entries-at", []restoreTarEntry{{name: "a", body: "a"}, {name: "b", body: "b"}}, fs.RestoreLimits{MaxEntries: 2, MaxTotalBytes: 2}, nil},
		{"entries-over", []restoreTarEntry{{name: "a"}, {name: "b"}, {name: "c"}}, fs.RestoreLimits{MaxEntries: 2, MaxTotalBytes: 2}, ErrLimit},
		{"bytes-at", []restoreTarEntry{{name: "a", body: "ab"}}, fs.RestoreLimits{MaxTotalBytes: 2}, nil},
		{"bytes-over", []restoreTarEntry{{name: "a", body: "abc"}}, fs.RestoreLimits{MaxTotalBytes: 2}, ErrLimit},
		{"depth-at", []restoreTarEntry{{name: strings.Repeat("a/", 255) + "f", body: "x"}}, fs.RestoreLimits{MaxTotalBytes: 1}, nil},
		{"depth-over", []restoreTarEntry{{name: strings.Repeat("a/", 256) + "f", body: "x"}}, fs.RestoreLimits{MaxTotalBytes: 1}, ErrLimit},
		{"name-at", []restoreTarEntry{{name: strings.Repeat("a", 255), body: "x"}}, fs.RestoreLimits{MaxTotalBytes: 1}, nil},
		{"name-over", []restoreTarEntry{{name: strings.Repeat("a", 256), body: "x"}}, fs.RestoreLimits{MaxTotalBytes: 1}, ErrLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, s := restoreEnv(t, test.lim)
			_, err := ExtractStream(context.Background(), s, bytes.NewReader(restoreTar(t, test.entries...)), RestoreLimits{RestoreLimits: test.lim}, nil)
			if test.want == nil {
				must(t, err)
			} else if !errors.Is(err, test.want) {
				t.Fatal(err, test.want)
			}
			must(t, s.Discard(context.Background()))
		})
	}
}

func TestExtractStreamAbsoluteSymlinksSkipAndAbort(t *testing.T) {
	for _, abort := range []bool{false, true} {
		env, _, stage := restoreEnv(t, fs.RestoreLimits{})
		data := restoreTar(t, restoreTarEntry{name: "absolute", kind: tar.TypeSymlink, link: "/etc/passwd"}, restoreTarEntry{name: "file", body: "ok"})
		result, err := ExtractStream(t.Context(), stage, bytes.NewReader(data), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 10}, AbortAbsoluteSymlinks: abort}, nil)
		if abort {
			if !errors.Is(err, ErrUnsafeEntry) {
				t.Fatal("abort policy", err)
			}
		} else {
			must(t, err)
			if result.Skipped != 1 || result.Entries != 2 || result.Bytes != 2 {
				t.Fatal(result)
			}
			stats, err := env.root.VerifyTree(t.Context(), stage.Record(), fs.VerifyLimits{})
			must(t, err)
			if stats.Symlinks != 0 || stats.Files != 1 {
				t.Fatal(stats)
			}
		}
	}
}

// TestAttackExtractStreamLeavingSymlinks: a relative link that leaves the root
// is left out, reported and never created, and the rest is restored: a backup
// that holds one, such as after a rename of its folder, stays usable. A
// transfer, whose source never sends one, still ends.
// Task: TASK-0575 (SPEC-0006 D112)
func TestAttackExtractStreamLeavingSymlinks(t *testing.T) {
	link := func(name, target string) restoreTarEntry {
		return restoreTarEntry{name: name, kind: tar.TypeSymlink, link: target}
	}
	dir := func(name string) restoreTarEntry {
		return restoreTarEntry{name: name, kind: tar.TypeDir, mode: 0o755}
	}
	extract := func(t *testing.T, abort bool, entries ...restoreTarEntry) (*env, *fs.RestoreStaging, Result, error) {
		t.Helper()
		e, _, stage := restoreEnv(t, fs.RestoreLimits{})
		res, err := ExtractStream(t.Context(), stage, bytes.NewReader(restoreTar(t, entries...)), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 10}, AbortAbsoluteSymlinks: abort}, nil)
		return e, stage, res, err
	}
	tree := []restoreTarEntry{dir("world/"), dir("b/"), link("b/up", "..")}
	for name, leaving := range map[string]restoreTarEntry{
		"moved folder":          link("b/l", "../../world"),
		"at the root":           link("l", "../etc/passwd"),
		"leaves and comes back": link("l", "../data/world"),
		"through another link":  link("l", "b/up/../etc"),
	} {
		t.Run(name, func(t *testing.T) {
			entries := append(slices.Clone(tree), leaving, link("b/ok", "../world"), restoreTarEntry{name: "file", body: "ok"})
			e, stage, res, err := extract(t, false, entries...)
			must(t, err)
			if res.Entries != 6 || res.Bytes != 2 || res.Skipped != 1 || res.SkippedAbsoluteSymlinks != 1 || !slices.Equal(res.SkippedAbsoluteSymlinkNames, []string{leaving.name}) {
				t.Fatalf("%+v", res)
			}
			stats, err := e.root.VerifyTree(t.Context(), stage.Record(), fs.VerifyLimits{})
			must(t, err)
			if stats.Symlinks != 2 || stats.Files != 1 {
				t.Fatalf("%+v", stats)
			}
			if _, _, _, err := extract(t, true, entries...); !errors.Is(err, ErrUnsafeEntry) {
				t.Fatal("transfer", err)
			}
			if _, _, _, err := extract(t, false, append(slices.Clone(tree), leaving, restoreTarEntry{name: leaving.name, body: "x"})...); !errors.Is(err, ErrInvalid) {
				t.Fatal("the name of a link that was left out is taken", err)
			}
		})
	}
}

// TestAttackExtractStreamMalformedLinks: a link whose target is no valid path is
// left out, alone and as a step of another link, and the rest is restored. A
// container can create all of them but the last one. A transfer still ends.
// Task: TASK-0575 (SPEC-0006 D112)
func TestAttackExtractStreamMalformedLinks(t *testing.T) {
	link := func(name, target string) restoreTarEntry {
		return restoreTarEntry{name: name, kind: tar.TypeSymlink, link: target}
	}
	extract := func(t *testing.T, abort bool, entries ...restoreTarEntry) (*env, *fs.RestoreStaging, Result, error) {
		t.Helper()
		e, _, stage := restoreEnv(t, fs.RestoreLimits{})
		res, err := ExtractStream(t.Context(), stage, bytes.NewReader(restoreTar(t, entries...)), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 10}, AbortAbsoluteSymlinks: abort}, nil)
		return e, stage, res, err
	}
	long := func(n int) string { return strings.Repeat("a/", n/2) + strings.Repeat("b", n%2) }
	for name, target := range map[string]string{
		"backslash":               "..\\x",
		"backslash in the middle": "s/a\\b/c",
		"no UTF-8":                "s/\xff\xfe",
		"component":               "s/" + strings.Repeat("c", 256),
		"component, then up":      strings.Repeat("c", 256) + "/../../../etc",
		"up, then component":      "../../" + strings.Repeat("c", 256),
		"too long to create":      long(4096),
	} {
		t.Run(name, func(t *testing.T) {
			at := time.Unix(1_700_000_000, 0)
			links := []restoreTarEntry{link("s/bad", target), link("a", "s/bad/x"), link("b", "s/bad/../../../etc")}
			permutations(links, func(links []restoreTarEntry) {
				entries := slices.Concat([]restoreTarEntry{{name: "s/", kind: tar.TypeDir, mode: 0o755, mtime: at}}, links, []restoreTarEntry{{name: "file", body: "ok"}})
				e, stage, res, err := extract(t, false, entries...)
				if err != nil {
					t.Fatal(err)
				}
				// b leaves the root by itself; a stays and leads to nothing,
				// unless the bad target already leaves the root.
				out := []string{"b", "s/bad"}
				if strings.HasPrefix(target, "../../") {
					out = []string{"a", "b", "s/bad"}
				}
				names := slices.Sorted(slices.Values(res.SkippedAbsoluteSymlinkNames))
				if res.Skipped != len(out) || res.SkippedAbsoluteSymlinks != len(out) || !slices.Equal(names, out) {
					t.Errorf("left out %d, %q", res.Skipped, names)
				}
				stats, err := e.root.VerifyTree(t.Context(), stage.Record(), fs.VerifyLimits{})
				if err != nil || stats.Symlinks != int64(3-len(out)) || stats.Files != 1 {
					t.Errorf("%+v, %v", stats, err)
				}
				if st, err := os.Stat(filepath.Join(e.area, stage.Record().Name, "s")); err != nil || !st.ModTime().Equal(at) {
					t.Errorf("the time of the folder changed: %v", err)
				}
			})
			if _, _, _, err := extract(t, true, link("l", target)); err == nil {
				t.Error("transfer accepted")
			}
			for _, again := range []restoreTarEntry{{name: "l", body: "x"}, link("l", target), link("l", "s")} {
				if _, _, _, err := extract(t, false, link("l", target), again); !errors.Is(err, ErrInvalid) {
					t.Error("the name is taken", err)
				}
			}
			if _, _, _, err := extract(t, false, link("l", target), restoreTarEntry{name: "l/x", body: "x"}); err == nil {
				t.Error("wrote below the name of a link that was left out")
			}
		})
	}
	for name, entry := range map[string]restoreTarEntry{
		"link with a malformed name": link("a\\b", "s"),
		"link without a UTF-8 name":  link("a\xff", "s"),
		"hard link":                  {name: "l", kind: tar.TypeLink, link: "a\\b"},
	} {
		if _, _, _, err := extract(t, false, entry); !errors.Is(err, ErrUnsafeEntry) {
			t.Error(name, err)
		}
	}
	if _, _, _, err := extract(t, false, link("l", long(4097))); !errors.Is(err, ErrLimit) {
		t.Error("over the limit", err)
	}
}

// permutations calls f with every order of entries.
func permutations(entries []restoreTarEntry, f func([]restoreTarEntry)) {
	if len(entries) < 2 {
		f(entries)
		return
	}
	for i := range entries {
		rest := slices.Concat(entries[:i], entries[i+1:])
		permutations(rest, func(tail []restoreTarEntry) { f(append([]restoreTarEntry{entries[i]}, tail...)) })
	}
}

// TestAttackExtractStreamLinkOrder: which links are left out does not depend on
// their order in the archive, and none of them ends the restore. Otherwise a
// container could make its later backups impossible to restore.
// Task: TASK-0575 (SPEC-0006 D112)
func TestAttackExtractStreamLinkOrder(t *testing.T) {
	link := func(name, target string) restoreTarEntry {
		return restoreTarEntry{name: name, kind: tar.TypeSymlink, link: target}
	}
	at := time.Unix(1_700_000_000, 0)
	for name, tc := range map[string]struct {
		links []restoreTarEntry
		out   []string // left out, in the order of their names
	}{
		"two links":             {[]restoreTarEntry{link("a", "s/up/../etc"), link("s/up", "..")}, []string{"a"}},
		"two that leave":        {[]restoreTarEntry{link("a", "b/x"), link("b", "../etc")}, []string{"a", "b"}},
		"chain of three":        {[]restoreTarEntry{link("a", "b/x"), link("b", "s/up/../etc"), link("s/up", "..")}, []string{"a", "b"}},
		"chain that stays":      {[]restoreTarEntry{link("a", "b/x"), link("b", "s/up/s"), link("s/up", "..")}, nil},
		"past a missing link":   {[]restoreTarEntry{link("s/y", ".."), link("a", "s/y/.."), link("s/z", "gone/../..")}, []string{"a"}},
		"loop":                  {[]restoreTarEntry{link("a", "b"), link("b", "a"), link("s/up", "../..")}, []string{"s/up"}},
		"loop that climbs":      {[]restoreTarEntry{link("a", "b/.."), link("b", "a/.."), link("s/up", "..")}, []string{"a", "b"}},
		"absolute in the chain": {[]restoreTarEntry{link("a", "b/x"), link("b", "/etc"), link("s/up", "..")}, []string{"b"}},
	} {
		t.Run(name, func(t *testing.T) {
			permutations(tc.links, func(links []restoreTarEntry) {
				e, _, stage := restoreEnv(t, fs.RestoreLimits{})
				entries := slices.Concat([]restoreTarEntry{{name: "s/", kind: tar.TypeDir, mode: 0o755, mtime: at}}, links, []restoreTarEntry{{name: "file", body: "ok"}})
				res, err := ExtractStream(t.Context(), stage, bytes.NewReader(restoreTar(t, entries...)), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 10}}, nil)
				if err != nil {
					t.Fatalf("%v: %v", links, err)
				}
				if res.Skipped != len(tc.out) || res.SkippedAbsoluteSymlinks != len(tc.out) || !slices.Equal(res.SkippedAbsoluteSymlinkNames, tc.out) {
					t.Errorf("%v: left out %d, %v; want %v", links, res.Skipped, res.SkippedAbsoluteSymlinkNames, tc.out)
				}
				stats, err := e.root.VerifyTree(t.Context(), stage.Record(), fs.VerifyLimits{})
				if err != nil || stats.Symlinks != int64(len(links)-len(tc.out)) || stats.Files != 1 {
					t.Errorf("%v: %+v, %v", links, stats, err)
				}
				if st, err := os.Stat(filepath.Join(e.area, stage.Record().Name, "s")); err != nil || !st.ModTime().Equal(at) {
					t.Errorf("%v: the time of the folder changed: %v", links, err)
				}
			})
		})
	}
}

// TestAttackExtractStreamLinkBelowTheDeepestFolder: a link whose target is
// deeper than a path may be is left out and does not end the restore.
// Task: TASK-0575 (SPEC-0006 D112)
func TestAttackExtractStreamLinkBelowTheDeepestFolder(t *testing.T) {
	deepest := strings.TrimSuffix(strings.Repeat("d/", 256), "/")
	link := restoreTarEntry{name: "a", kind: tar.TypeSymlink, link: deepest + "/x"}
	folder := restoreTarEntry{name: deepest + "/", kind: tar.TypeDir, mode: 0o755}
	for name, entries := range map[string][]restoreTarEntry{"link first": {link, folder}, "folder first": {folder, link}} {
		e, _, stage := restoreEnv(t, fs.RestoreLimits{})
		res, err := ExtractStream(t.Context(), stage, bytes.NewReader(restoreTar(t, entries...)), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 10}}, nil)
		if err != nil || !slices.Equal(res.SkippedAbsoluteSymlinkNames, []string{"a"}) {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
		if _, err := e.root.VerifyTree(t.Context(), stage.Record(), fs.VerifyLimits{}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestAttackExtractStreamNothingThroughLinks: no entry is written through a
// link, also not through one that is left out at the end.
// Task: TASK-0575 (SPEC-0006 D112)
func TestAttackExtractStreamNothingThroughLinks(t *testing.T) {
	link := func(name, target string) restoreTarEntry {
		return restoreTarEntry{name: name, kind: tar.TypeSymlink, link: target}
	}
	dir := func(name string) restoreTarEntry {
		return restoreTarEntry{name: name, kind: tar.TypeDir, mode: 0o755}
	}
	hard := func(name, target string) restoreTarEntry {
		return restoreTarEntry{name: name, kind: tar.TypeLink, link: target}
	}
	evil := func(name string) restoreTarEntry { return restoreTarEntry{name: name, body: "evil"} }
	list := func(dir string) (names []string) {
		entries, err := os.ReadDir(dir)
		must(t, err)
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	for name, entries := range map[string][]restoreTarEntry{
		"below a relative link that leaves":   {link("l", ".."), evil("l/x")},
		"below an absolute link":              {link("l", "/tmp"), evil("l/x")},
		"below a link that stays":             {dir("d/"), link("l", "d"), evil("l/x")},
		"folder over a link that leaves":      {link("l", ".."), dir("l/"), evil("l/x")},
		"folder over a link that stays":       {dir("d/"), link("l", "d"), dir("l/"), evil("l/x")},
		"file over a link that leaves":        {link("l", "../x"), evil("l")},
		"file over a link that stays":         {evil("f"), link("l", "f"), evil("l")},
		"hard link to a link that leaves":     {link("l", "../x"), hard("h", "l")},
		"hard link to a link that stays":      {evil("f"), link("l", "f"), hard("h", "l")},
		"hard link through a link":            {dir("d/"), evil("d/f"), link("l", "d"), hard("h", "l/f")},
		"below a chain that leaves":           {dir("s/"), link("s/up", ".."), link("l", "s/up/.."), evil("l/x")},
		"below a link decided by a later one": {link("a", "s/up/../x"), dir("s/"), link("s/up", ".."), evil("a/x")},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, stage := restoreEnv(t, fs.RestoreLimits{})
			parent := filepath.Dir(e.dir)
			before := list(parent)
			if _, err := ExtractStream(t.Context(), stage, bytes.NewReader(restoreTar(t, entries...)), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 100}}, nil); err == nil {
				t.Error("accepted")
			}
			if after := list(parent); !slices.Equal(after, before) || len(list(e.dir)) != 0 {
				t.Errorf("written outside: %v, before %v; in the server %v", after, before, list(e.dir))
			}
		})
	}
}

func TestExtractStreamReportsAbsoluteSymlinkSamplesAndRefusesDuplicates(t *testing.T) {
	_, _, stage := restoreEnv(t, fs.RestoreLimits{})
	var entries []restoreTarEntry
	for i := 0; i < 20; i++ {
		entries = append(entries, restoreTarEntry{name: fmt.Sprintf("%d-\n\u202e%s/%s", i, strings.Repeat("é", 120), strings.Repeat("z", 40)), kind: tar.TypeSymlink, link: "/outside"})
	}
	var progress Progress
	result, err := ExtractStream(t.Context(), stage, bytes.NewReader(restoreTar(t, entries...)), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 10}}, func(p Progress) { progress = p })
	must(t, err)
	if result.SkippedAbsoluteSymlinks != 20 || progress.SkippedAbsoluteSymlinks != 20 || len(result.SkippedAbsoluteSymlinkNames) != 16 || len(progress.SkippedAbsoluteSymlinkNames) != 16 {
		t.Fatal("skip detail missing", result, progress)
	}
	for _, name := range result.SkippedAbsoluteSymlinkNames {
		if len(name) > 256 || !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
			t.Fatal("unsafe sample", name)
		}
	}
	for _, kind := range []byte{tar.TypeReg, tar.TypeDir, tar.TypeSymlink} {
		_, _, stage = restoreEnv(t, fs.RestoreLimits{})
		_, err = ExtractStream(t.Context(), stage, bytes.NewReader(restoreTar(t, restoreTarEntry{name: "x", kind: tar.TypeSymlink, link: "/absolute"}, restoreTarEntry{name: "x", kind: kind, link: "relative"})), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 10}}, nil)
		if !errors.Is(err, ErrInvalid) {
			t.Fatal("duplicate omitted name accepted", kind, err)
		}
	}
}

func TestExtractStreamTruncatedPrefixAndCanceled(t *testing.T) {
	for _, data := range [][]byte{
		[]byte("broken"),
		restoreTar(t, restoreTarEntry{name: "file", body: "contents"})[:514],
		restoreTar(t, restoreTarEntry{name: "other/file", body: "bad"}),
	} {
		_, _, s := restoreEnv(t, fs.RestoreLimits{})
		_, err := ExtractStream(context.Background(), s, bytes.NewReader(data), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 100}, RootPrefix: "data"}, nil)
		if err == nil {
			t.Fatal("bad archive accepted")
		}
	}
	_, _, s := restoreEnv(t, fs.RestoreLimits{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := ExtractStream(ctx, s, bytes.NewReader(nil), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 100}}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestExtractStreamOnlyUsesStagingAPI(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "restore.go", nil, 0)
	must(t, err)
	for _, imp := range f.Imports {
		if strings.Contains(imp.Path.Value, "os") || strings.Contains(imp.Path.Value, "syscall") || strings.Contains(imp.Path.Value, "unix") {
			t.Fatal("extractor imports filesystem syscalls", imp.Path.Value)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if ok && (ident.Name == "os" || ident.Name == "unix" || ident.Name == "syscall") {
			t.Fatal("filesystem syscall outside fs")
		}
		return true
	})
}

func entriesAt(t testing.TB, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	return entries
}

func FuzzExtractStream(f *testing.F) {
	f.Add(restoreTar(f, restoreTarEntry{name: "file", body: "safe"}))
	f.Add(restoreTar(f, restoreTarEntry{name: "../outside", body: "bad"}))
	f.Add([]byte("invalid"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		env, _, stage := restoreEnv(t, fs.RestoreLimits{MaxEntries: 128, MaxTotalBytes: 64 << 10, MaxDepth: 16})
		_, _ = ExtractStream(context.Background(), stage, bytes.NewReader(data), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxEntries: 128, MaxTotalBytes: 64 << 10, MaxDepth: 16}}, nil)
		if len(entriesAt(t, env.dir)) != 0 {
			t.Fatal("extractor escaped staging")
		}
		must(t, stage.Discard(context.Background()))
	})
}
