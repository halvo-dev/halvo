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
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
)

type restoreTarEntry struct {
	name, link, body string
	kind             byte
	mode             int64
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
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: kind, Mode: mode, Uid: 0, Gid: 0}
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
