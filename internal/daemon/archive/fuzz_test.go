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
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// fuzzLimits keep every fuzz iteration small and fast.
var fuzzLimits = Limits{MaxEntries: 64, MaxTotalBytes: 1 << 20, MaxRatio: 250, RatioGraceBytes: 64 << 10, MaxDuration: 10 * time.Second, IdleTimeout: 5 * time.Second}

// fuzzExtract extracts data and asserts the invariants of AC-11: no panic,
// nothing outside the staging directory and the destination, the limits
// hold, and Cleanup finishes after a failure.
func fuzzExtract(t *testing.T, e *env, data []byte) {
	e.n++
	src, dest := fmt.Sprintf("in-%d", e.n), fmt.Sprintf("out-%d", e.n)
	ctx := context.Background()
	if err := e.root.Create(ctx, src, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		return // the input does not fit the fuzz quota
	}
	defer func() { _ = e.root.Remove(ctx, src) }()
	before := topLevel(t, e.dir)
	parentBefore := topLevel(t, filepath.Dir(e.dir))
	staging, err := e.root.CreateStaging(ctx, fmt.Sprintf("extract-%d", e.n))
	must(t, err)
	res, err := Extract(ctx, e.root, src, dest, staging, fuzzLimits, nil)
	after := topLevel(t, e.dir)
	if err != nil {
		for done := false; !done; {
			done, err = Cleanup(ctx, e.root, staging)
			must(t, err)
		}
		if after != before {
			t.Fatalf("failed extraction changed the root: %q → %q", before, after)
		}
	} else {
		if after != sortedJoin(before, dest) {
			t.Fatalf("extraction wrote outside its destination: %q → %q", before, after)
		}
		if res.Entries > fuzzLimits.MaxEntries || res.Bytes > fuzzLimits.MaxTotalBytes {
			t.Fatalf("limits exceeded: %+v", res)
		}
		// The ratio bound: extracted ≤ ratio × archive bytes + grace.
		if res.Bytes > fuzzLimits.MaxRatio*int64(len(data))+fuzzLimits.RatioGraceBytes {
			t.Fatalf("ratio bound exceeded: %d bytes from %d", res.Bytes, len(data))
		}
		must(t, removeAll(ctx, e.root, dest))
	}
	if area, _ := os.ReadDir(e.area); len(area) != 0 || e.m.len() != 0 {
		t.Fatalf("recovery area not clean: %v, %d records", area, e.m.len())
	}
	if final := topLevel(t, e.dir); final != before {
		t.Fatalf("root changed: %q → %q", before, final)
	}
	if parent := topLevel(t, filepath.Dir(e.dir)); parent != parentBefore {
		t.Fatalf("the root's parent changed: %q → %q", parentBefore, parent)
	}
}

func removeAll(ctx context.Context, r *fs.Root, name string) error {
	for {
		err := r.RemoveAll(ctx, name)
		if !errors.Is(err, fs.ErrLimitExceeded) {
			return err
		}
	}
}

// topLevel lists the root's top level, the only place an escape could land
// besides the destination (symlinks are never created, so nothing below the
// destination can point elsewhere).
func topLevel(t *testing.T, dir string) string {
	entries, err := os.ReadDir(dir)
	must(t, err)
	var names []string
	for _, e := range entries {
		if e.Name() == ".halvo-tmp" || strings.HasPrefix(e.Name(), "in-") {
			continue
		}
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}

func sortedJoin(a, b string) string {
	parts := strings.Fields(a + " " + b)
	for i := 1; i < len(parts); i++ {
		for j := i; j > 0 && parts[j] < parts[j-1]; j-- {
			parts[j], parts[j-1] = parts[j-1], parts[j]
		}
	}
	return strings.Join(parts, " ")
}

func fuzzEnv(f *testing.F) *env {
	return newEnv(f, 64<<20)
}

// FuzzExtractZip (SPEC-0003 AC-11, S-07, S-12).
// AC: SPEC-0003 AC-11
func FuzzExtractZip(f *testing.F) {
	for _, name := range []string{"tree-infozip.zip", "tree-go.zip"} {
		data, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed testdata names
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add(makeZip(f, zipEntry{name: "../evil", data: "x"}))
	f.Add(makeZip(f, zipEntry{name: "a", data: "1"}, zipEntry{name: "a/b", data: "2"}))
	f.Add(makeZip(f, zipEntry{name: "d/"}, zipEntry{name: "d/f", data: strings.Repeat("z", 4096)}))
	f.Add(makeZip(f, zipEntry{name: "link", data: "/etc/passwd", mode: os.ModeSymlink | 0777}))
	e := fuzzEnv(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		fuzzExtract(t, e, data)
	})
}

// FuzzExtractTar (SPEC-0003 AC-11, S-07, S-12), plain, gzip and bzip2.
// AC: SPEC-0003 AC-11
func FuzzExtractTar(f *testing.F) {
	for _, name := range []string{"tree-gnu.tar", "tree-pax.tar", "tree-gnu.tar.gz", "tree-pax.tar.bz2"} {
		data, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed testdata names
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add(makeTar(f, tarEntry{hdr: tar.Header{Name: "../../evil"}, data: "x"}))
	f.Add(makeTar(f, tarEntry{hdr: tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/"}}, tarEntry{hdr: tar.Header{Name: "l/x"}, data: "y"}))
	f.Add(rawTar("file/", '0', "x"))
	e := fuzzEnv(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		fuzzExtract(t, e, data)
	})
}
