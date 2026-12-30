//go:build linux || darwin

package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ulikunitz/xz"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// fuzzLimits keep every fuzz iteration small and fast.
var fuzzLimits = Limits{MaxEntries: 64, MaxTotalBytes: 1 << 20, MaxRatio: 250, RatioGraceBytes: 64 << 10, MaxDuration: 10 * time.Second, IdleTimeout: 5 * time.Second}

// fuzzExtract extracts data and asserts the invariants of AC-11: no panic,
// nothing outside the staging directory and the destination, the limits
// hold, and Cleanup finishes after a failure.
func fuzzExtract(t *testing.T, e *env, data []byte) { fuzzExtractWith(t, e, data, fuzzLimits) }

func fuzzExtractWith(t *testing.T, e *env, data []byte, lim Limits) {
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
	res, err := Extract(ctx, e.root, src, dest, staging, lim, nil)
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
		if res.Entries > lim.MaxEntries || res.Bytes > lim.MaxTotalBytes {
			t.Fatalf("limits exceeded: %+v", res)
		}
		// The ratio bound: extracted ≤ ratio × archive bytes + grace.
		if res.Bytes > lim.MaxRatio*int64(len(data))+lim.RatioGraceBytes {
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

// repairXZ recomputes the checksums of the stream header and of the first
// block header, so that mutations of them reach the decoder.
func repairXZ(data []byte) []byte {
	if len(data) < 13 || !bytes.HasPrefix(data, xzMagic) {
		return data
	}
	out := bytes.Clone(data)
	binary.LittleEndian.PutUint32(out[8:], crc32.ChecksumIEEE(out[6:8]))
	if size := (int(out[12]) + 1) * 4; size >= 8 && 12+size <= len(out) {
		header := out[12 : 12+size]
		binary.LittleEndian.PutUint32(header[size-4:], crc32.ChecksumIEEE(header[:size-4]))
	}
	return out
}

// FuzzExtractXz (SPEC-0003 AC-54, S-07, S-12): tar.xz and single xz files.
// Whatever the decoder reads to the end, the block counter has followed: it
// neither refuses a valid archive nor loses count.
// AC: SPEC-0003 AC-54
func FuzzExtractXz(f *testing.F) {
	// A small tree: the recorded one has a dictionary of 64 MiB, which leaves a
	// few runs per second (TestXzAndZstdTreesExtract reads it).
	f.Add(xzed(f, makeTar(f, regular("d/a", "one"), regular("b", "two"))))
	small := xzed(f, []byte("one file"))
	f.Add(small)
	f.Add(append(append(bytes.Clone(small), make([]byte, 8)...), small...))
	f.Add(xzed(f, makeTar(f, tarEntry{hdr: tar.Header{Name: "../evil"}, data: "x"})))
	f.Add(xzBlocksOf(f, []byte(strings.Repeat("block ", 99)), 100, xz.CRC32))
	f.Add(emptyXZStream(3))
	f.Add(withXZDictionary(f, small, xzDictionary64+1))
	e := fuzzEnv(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		data = repairXZ(data)
		if r, err := (xz.ReaderConfig{DictCap: maxXZDictionary}).NewReader(bytes.NewReader(data)); err == nil {
			if n, err := io.CopyN(io.Discard, r, 4<<20); errors.Is(err, io.EOF) {
				blocks := newXZBlocks(bytes.NewReader(data), len(data))
				if got, err := io.Copy(io.Discard, blocks); err != nil || got != int64(len(data)) {
					t.Fatalf("the decoder reads %d bytes, the block counter stops after %d of %d: %v", n, got, len(data), err)
				}
			}
		}
		fuzzExtract(t, e, data)
	})
}

// FuzzExtractZstd (SPEC-0003 AC-54, S-07, S-12): tar.zst and single zstd
// files.
// AC: SPEC-0003 AC-54
func FuzzExtractZstd(f *testing.F) {
	f.Add(zstded(f, makeTar(f, regular("d/a", "one"), regular("b", "two"))))
	f.Add(zstded(f, []byte("one file")))
	f.Add(zstded(f, makeTar(f, tarEntry{hdr: tar.Header{Name: "../evil"}, data: "x"})))
	f.Add(zstdFrame("raw", 0x00, 17<<3))
	f.Add(zstdFrame("raw", 0x00, 18<<3))
	f.Add(append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x20, 0, 1, 0, 0, 0x50, 0x2a, 0x4d, 0x18, 4, 0, 0, 0}, "skip"...))
	e := fuzzEnv(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		fuzzExtract(t, e, data)
	})
}

// FuzzDecompressFile (SPEC-0003 AC-54, S-12): the archive's own name decides
// where a single file goes; no name leads out of the destination, and the
// content survives. Only a name that no entry may have is refused.
// AC: SPEC-0003 AC-54
func FuzzDecompressFile(f *testing.F) {
	format := uint8(0)
	for _, name := range []string{"dump.sql.gz", "x.BZ2", ".xz", "...zst", "a.out", "\xc3\xa4.gz", "-rf.gz", "A:", "c:x.gz"} {
		f.Add(name, format, []byte("content"))
		format++ // the target takes it modulo the number of formats
	}
	e := fuzzEnv(f)
	f.Fuzz(func(t *testing.T, name string, format uint8, content []byte) {
		if len(content) > 64<<10 || strings.Contains(name, "/") || fs.ValidatePath("d/"+name) != nil {
			return
		}
		ctx := context.Background()
		must(t, e.root.Mkdir(ctx, "d", 0))
		defer func() { must(t, removeAll(ctx, e.root, "d")) }()
		packed := compressors[int(format)%len(compressors)].pack(t, content)
		if err := e.root.Create(ctx, "d/"+name, bytes.NewReader(packed), int64(len(packed)), 0); err != nil {
			return // a name the test's file system cannot store
		}
		if len(content) >= 512 && tarHeader((*[512]byte)(content)) {
			return
		}
		e.n++
		staging, err := e.root.CreateStaging(ctx, fmt.Sprintf("extract-%d", e.n))
		must(t, err)
		res, err := Extract(ctx, e.root, "d/"+name, "d/out dir", staging, fuzzLimits, nil)
		if err != nil {
			e.cleanup(t, staging)
			if errors.Is(err, ErrLimit) {
				return // too long a name or too good a ratio
			}
			if _, bad := entryName(singleName(name), false, false); bad != nil && errors.Is(err, ErrUnsafeEntry) {
				return // a name that is refused inside an archive too: "A:"
			}
			t.Fatalf("%q: %v", name, err)
		}
		if got := e.content(t, "d/out dir/"+singleName(name)); got != string(content) || res.Entries != 1 {
			t.Fatalf("%q: %d bytes for %d", name, len(got), len(content))
		}
	})
}

// FuzzHelperStream (SPEC-0003 AC-55, S-07, S-12): whatever the helper of 7z
// and rar answers, and whatever it says at its end, the extraction keeps the
// rules of every other archive, and the answer is closed.
// AC: SPEC-0003 AC-55
func FuzzHelperStream(f *testing.F) {
	f.Add(makeTar(f, regular("d/a", "one"), regular("b", "two")), uint8(0))
	f.Add(makeTar(f, regular("a", "x")), uint8(HelperInvalid))
	f.Add(makeTar(f, regular("a", "x"))[:700], uint8(137))
	f.Add(rawTar("../../evil", '0', "x"), uint8(0))
	f.Add(rawTar("/etc/passwd", '0', "x"), uint8(HelperEntries))
	f.Add(makeTar(f, tarEntry{hdr: tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/"}}, regular("l/x", "y")), uint8(0))
	f.Add(rawTarHeader("a", '0', 1<<40), uint8(0))
	e := fuzzEnv(f)
	f.Fuzz(func(t *testing.T, stream []byte, code uint8) {
		if len(stream) > 1<<20 {
			return
		}
		h := &fakeHelper{stream: stream}
		if code != 0 {
			h.end = HelperError(int(code))
		}
		lim := fuzzLimits
		lim.Helper = h
		fuzzExtractWith(t, e, helperArchives[Format7z], lim)
		if h.closed != 1 {
			t.Fatalf("the answer was closed %d times", h.closed)
		}
	})
}

// FuzzMergeArchive (SPEC-0003 AC-53, S-12): whatever an archive holds, a
// merge writes only inside its destination, never through a link, and leaves
// everything in conflict and everything denied as it is.
// AC: SPEC-0003 AC-53
func FuzzMergeArchive(f *testing.F) {
	entries := []tarEntry{regular("file", "new"), regular("dir/file", "new"), regular("link/x", "new"), regular("linked", "new"), regular("no.jar", "new"), regular("fresh/x", "new")}
	f.Add(makeTar(f, entries...))
	f.Add(gzipped(f, makeTar(f, entries[2:]...)))
	f.Add(xzed(f, []byte("one file")))
	f.Add(zstded(f, makeTar(f, entries...)))
	f.Add(makeZip(f, zipEntry{name: "link", data: "x"}, zipEntry{name: "dir", data: "x"}, zipEntry{name: "in", data: "x"}, zipEntry{name: "linked/y/z", data: "x"}))
	e := fuzzEnv(f)
	list, err := fs.CompileDenylist([]string{"*.jar"})
	if err != nil {
		f.Fatal(err)
	}
	e.src.Set(list)
	outside := f.TempDir()
	must(f, os.WriteFile(filepath.Join(outside, "x"), []byte("outside"), 0o600))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 || len(data) == 0 {
			return
		}
		ctx := context.Background()
		must(t, e.root.MkdirAll(ctx, "dest/dir", 0))
		defer func() { must(t, removeAll(ctx, e.root, "dest")) }()
		e.put(t, "dest/file", []byte("old"))
		e.put(t, "dest/linked", []byte("linked"))
		e.put(t, "dest/in", data)
		must(t, os.Link(filepath.Join(e.dir, "dest/linked"), filepath.Join(e.dir, "dest/alias")))
		must(t, os.Symlink(outside, filepath.Join(e.dir, "dest/link")))
		before := topLevel(t, e.dir)
		res, err := e.mergeWith(t, ctx, "dest/in", "dest", fuzzLimits, func() error { return nil }, nil)
		if err != nil && res.Published != 0 {
			t.Fatalf("a refused archive was published in part: %+v, %v", res, err)
		}
		if after := topLevel(t, e.dir); after != before {
			t.Fatalf("the merge wrote outside its destination: %q → %q", before, after)
		}
		if got := files(t, outside); got != "./\nx=outside" {
			t.Fatalf("the merge followed a link: %s", got)
		}
		if e.content(t, "dest/in") != string(data) || e.content(t, "dest/linked") != "linked" || e.content(t, "dest/alias") != "linked" {
			t.Fatal("the merge changed the archive or a multiply linked file")
		}
		if target, err := os.Readlink(filepath.Join(e.dir, "dest/link")); err != nil || target != outside {
			t.Fatalf("the merge replaced a link: %v", err)
		}
		if info, err := os.Lstat(filepath.Join(e.dir, "dest/dir")); err != nil || !info.IsDir() {
			t.Fatalf("the merge replaced a directory: %v", err)
		}
		if jars, _ := filepath.Glob(filepath.Join(e.dir, "dest/*.jar")); len(jars) != 0 {
			t.Fatalf("the merge created denied files: %q", jars)
		}
		if area, _ := os.ReadDir(e.area); len(area) != 0 || e.m.len() != 0 {
			t.Fatalf("recovery area not clean: %v", area)
		}
	})
}
