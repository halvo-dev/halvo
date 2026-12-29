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
	iofs "io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dsnet/compress/bzip2"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// compressors are the compressed formats of SPEC-0003 D59 by extension.
var compressors = []struct {
	ext  string
	pack func(testing.TB, []byte) []byte
}{
	{".gz", gzipped},
	{".bz2", bzip2ed},
	{".xz", xzed},
	{".zst", zstded},
}

func bzip2ed(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := bzip2.NewWriter(&buf, &bzip2.WriterConfig{Level: 9})
	must(t, err)
	_, err = w.Write(b)
	must(t, err)
	must(t, w.Close())
	return buf.Bytes()
}

func xzed(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := xz.WriterConfig{DictCap: 1 << 20}.NewWriter(&buf)
	must(t, err)
	_, err = w.Write(b)
	must(t, err)
	must(t, w.Close())
	return buf.Bytes()
}

func zstded(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	// Streaming, so the frame declares a window and no content size.
	w, err := zstd.NewWriter(&buf, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(1<<20))
	must(t, err)
	_, err = w.Write(b)
	must(t, err)
	must(t, w.Close())
	return buf.Bytes()
}

// content reads the root file name.
func (e *env) content(t testing.TB, name string) string {
	t.Helper()
	b, err := iofs.ReadFile(os.DirFS(e.dir), name)
	must(t, err)
	return string(b)
}

// extractAs extracts data stored as src to a fresh destination.
func (e *env) extractAs(t testing.TB, src string, data []byte, lim Limits) (string, Result, error) {
	t.Helper()
	e.n++
	dest := fmt.Sprintf("out-%d", e.n)
	e.put(t, src, data)
	defer func() { must(t, e.root.Remove(context.Background(), src)) }()
	staging, err := e.root.CreateStaging(context.Background(), fmt.Sprintf("extract-%d", e.n))
	must(t, err)
	res, err := Extract(context.Background(), e.root, src, dest, staging, lim, nil)
	if err != nil {
		e.cleanup(t, staging)
		if _, lerr := e.root.Lstat(context.Background(), dest); !errors.Is(lerr, fs.ErrNotFound) {
			t.Fatalf("failed extraction left a destination: %v", lerr)
		}
	}
	return dest, res, err
}

// SPEC-0003 AC-54: tar.xz (xz -9e, which declares the whole 64 MiB
// dictionary) and tar.zst made by the standard tools extract to the same tree
// as the plain tar.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestXzAndZstdTreesExtract(t *testing.T) {
	e := newEnv(t, 0)
	trees := map[string]map[string]node{}
	for _, name := range []string{"tree-gnu.tar", "tree-gnu.tar.xz", "tree-gnu.tar.zst"} {
		data, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed testdata names
		must(t, err)
		// A misleading name: the format comes from the content.
		dest, res, err := e.extractAs(t, "backup.zip", data, DefaultLimits())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Skipped != 0 || res.Entries < 10 {
			t.Fatalf("%s: %+v", name, res)
		}
		trees[name] = e.tree(t, dest)
	}
	want := trees["tree-gnu.tar"]
	for name, got := range trees {
		if keys(got) != keys(want) {
			t.Fatalf("%s:\n%s\n---\n%s", name, keys(got), keys(want))
		}
		for k, v := range got {
			if want[k] != v {
				t.Fatalf("%s: %s differs", name, k)
			}
		}
	}
}

// SPEC-0003 AC-54: the compressed formats are detected by their content. A
// tar inside is extracted whatever the archive is called, a V7 header (no
// "ustar" magic) and a signed checksum included.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestCompressedTarDetection(t *testing.T) {
	e := newEnv(t, 0)
	v7 := func(name string, signed bool) []byte {
		h := rawTarHeader(name, 0, 5)
		copy(h[257:265], make([]byte, 8))
		sum := 0
		copy(h[148:156], "        ")
		for _, c := range h {
			if signed {
				sum += int(int8(c)) //nolint:gosec // the old writers' sum
			} else {
				sum += int(c)
			}
		}
		copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
		return append(append(h, pad512([]byte("hello"))...), make([]byte, 1024)...)
	}
	for _, c := range compressors {
		for name, data := range map[string][]byte{
			"ustar":     makeTar(t, tarEntry{hdr: tar.Header{Name: "in.txt"}, data: "hello"}),
			"V7":        v7("in.txt", false),
			"signed V7": v7("in.txt\xc3\xa4", true),
		} {
			dest, res, err := e.extractAs(t, "notes.txt", c.pack(t, data), DefaultLimits())
			if err != nil {
				t.Fatalf("%s in %s: %v", name, c.ext, err)
			}
			want := "in.txt"
			if name == "signed V7" {
				want = "in.txtä"
			}
			if res.Entries != 1 || e.content(t, dest+"/"+want) != "hello" {
				t.Fatalf("%s in %s: %+v", name, c.ext, res)
			}
		}
	}
}

// SPEC-0003 AC-54: a compressed stream without a tar becomes one file in the
// destination, named after the archive; a gzip FNAME header is ignored.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestSingleFileDecompression(t *testing.T) {
	e := newEnv(t, 0)
	long := strings.Repeat("0123456789abcdef", 20_000)
	for _, c := range compressors {
		// The third one has an octal number where a tar header has its checksum.
		for _, content := range []string{"INSERT INTO t;\n", "", strings.Repeat("1", 600), long} {
			dest, res, err := e.extractAs(t, "dump.sql"+c.ext, c.pack(t, []byte(content)), DefaultLimits())
			if err != nil {
				t.Fatalf("%s: %v", c.ext, err)
			}
			if tree := e.tree(t, dest); keys(tree) != "dump.sql" || tree["dump.sql"].exec {
				t.Fatalf("%s: %s", c.ext, keys(tree))
			}
			if e.content(t, dest+"/dump.sql") != content || res.Entries != 1 || res.Bytes != int64(len(content)) || res.Skipped != 0 {
				t.Fatalf("%s: %+v", c.ext, res)
			}
		}
	}
	// FNAME "../../evil" in the gzip header.
	named := append([]byte{0x1f, 0x8b, 8, 8, 0, 0, 0, 0, 0, 255}, "../../evil\x00"...)
	named = append(named, gzipped(t, []byte("x"))[10:]...)
	dest, _, err := e.extractAs(t, "safe.gz", named, DefaultLimits())
	must(t, err)
	if keys(e.tree(t, dest)) != "safe" {
		t.Fatalf("gzip FNAME used: %s", keys(e.tree(t, dest)))
	}
	// Several members, frames and streams (with padding) are one file.
	two := func(pack func(testing.TB, []byte) []byte, pad int) []byte {
		return append(append(pack(t, []byte("one ")), make([]byte, pad)...), pack(t, []byte("two"))...)
	}
	for name, data := range map[string][]byte{"m.gz": two(gzipped, 0), "m.bz2": two(bzip2ed, 0), "m.xz": two(xzed, 8), "m.zst": two(zstded, 0)} {
		dest, _, err := e.extractAs(t, name, data, DefaultLimits())
		if err != nil || e.content(t, dest+"/m") != "one two" {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// The output name of a single-file decompression (D59).
func TestSingleName(t *testing.T) {
	long := strings.Repeat("n", 252)
	for src, want := range map[string]string{
		"dump.sql.gz":       "dump.sql",
		"a/b/dump.sql.BZ2":  "dump.sql",
		"world.tar.xz":      "world.tar",
		"level.dat.Zst":     "level.dat",
		"level.dat":         "level.dat.out",
		"noext":             "noext.out",
		"archive.tgz":       "archive.tgz.out",
		".gz":               ".gz.out",
		"...xz":             "...xz.out",
		"..gz":              "..gz.out",
		".halvo-tmp.gz":     ".halvo-tmp.gz.out",
		"sub/.halvo-tmp.xz": ".halvo-tmp.xz.out",
		long + ".gz":        long,
	} {
		if got := singleName(src); got != want {
			t.Errorf("%q → %q, want %q", src, got, want)
		}
		if err := fs.ValidatePath(singleName(src)); err != nil {
			t.Errorf("%q: %v", src, err)
		}
	}
	// A name that leaves no room for ".out" is a limit, not a cut name.
	e := newEnv(t, 0)
	if _, _, err := e.extractAs(t, long+"xyz", gzipped(t, []byte("x")), DefaultLimits()); !errors.Is(err, ErrLimit) {
		t.Fatalf("overlong output name: %v", err)
	}
}

// xzDictionary64 is the dictionary byte of 64 MiB; the next one is 96 MiB,
// which every size above 64 MiB is rounded up to.
const xzDictionary64 = 28

// withXZDictionary rewrites the dictionary size in the first block header.
func withXZDictionary(t testing.TB, data []byte, size byte) []byte {
	t.Helper()
	out := bytes.Clone(data)
	header := out[12 : 12+(int(out[12])+1)*4]
	i := bytes.Index(header, []byte{0x21, 0x01})
	if i < 0 {
		t.Fatal("no LZMA2 filter")
	}
	header[i+2] = size
	binary.LittleEndian.PutUint32(header[len(header)-4:], crc32.ChecksumIEEE(header[:len(header)-4]))
	return out
}

// zstdFrame is a frame with one raw block and the given header bytes after
// the magic.
func zstdFrame(content string, header ...byte) []byte {
	out := append([]byte{0x28, 0xb5, 0x2f, 0xfd}, header...)
	size := len(content)<<3 | 1
	out = append(out, byte(size), byte(size>>8), byte(size>>16)) //nolint:gosec // short test content
	return append(out, content...)
}

// SPEC-0003 AC-54, S-07: a decoder never allocates what the archive asks for
// beyond the bounds of D59: an xz block with a dictionary above 64 MiB and a
// zstd frame with a window above 128 MiB are refused; the bounds themselves
// are accepted.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestAttackDecoderMemory(t *testing.T) {
	e := newEnv(t, 0)
	small := xzed(t, []byte("small"))
	second := append(bytes.Clone(small), withXZDictionary(t, small, xzDictionary64+1)...)
	for _, c := range []struct {
		name string
		data []byte
		want error
	}{
		{"xz 64 MiB", withXZDictionary(t, small, xzDictionary64), nil},
		{"xz 96 MiB", withXZDictionary(t, small, xzDictionary64+1), ErrInvalid},
		{"xz 4 GiB", withXZDictionary(t, small, 40), ErrInvalid},
		{"xz 96 MiB in the second stream", second, ErrInvalid},
		{"zstd 128 MiB", zstdFrame("small", 0x00, 17<<3), nil},
		{"zstd 144 MiB", zstdFrame("small", 0x00, 17<<3|1), ErrInvalid},
		{"zstd 256 MiB", zstdFrame("small", 0x00, 18<<3), ErrInvalid},
		{"zstd 256 MiB as a single segment", zstdFrame("small", 0xa0, 0, 0, 0, 0x10), ErrInvalid},
		{"zstd with a dictionary", zstdFrame("small", 0x01, 10<<3, 7), ErrInvalid},
	} {
		t.Run(c.name, func(t *testing.T) {
			dest, _, err := e.extractAs(t, "file", c.data, DefaultLimits())
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if c.want == nil && e.content(t, dest+"/file.out") != "small" {
				t.Fatal("content")
			}
		})
	}
}

// SPEC-0003 AC-54: ratio and size bombs, unsafe names, links and devices in
// every compressed format, as a tar and as a single file. Nothing is
// published (checked by extractAs) and no quota stays used.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestAttackCompressedArchives(t *testing.T) {
	e := newEnv(t, 0)
	const bomb = 8 << 20
	zeros := make([]byte, bomb)
	tarBomb := append(append(rawTarHeader("zeros", '0', bomb), zeros...), make([]byte, 1024)...)
	trailing := append(makeTar(t, tarEntry{hdr: tar.Header{Name: "a"}, data: "x"}), zeros...)
	// Each limit alone, so that no other one answers for it.
	tight, bytesOnly, entriesOnly := DefaultLimits(), DefaultLimits(), DefaultLimits()
	tight.MaxRatio, tight.RatioGraceBytes = 100, 1<<20
	bytesOnly.MaxTotalBytes, bytesOnly.MaxRatio = 1<<20, 1<<40
	entriesOnly.MaxEntries = 1
	used := func() int64 {
		_, n, _ := e.root.UsageState()
		return n
	}
	for _, c := range compressors {
		t.Run(c.ext, func(t *testing.T) {
			before, bombTar, bombFile := used(), c.pack(t, tarBomb), c.pack(t, zeros)
			for _, a := range []struct {
				name string
				data []byte
				lim  Limits
				want error
			}{
				{"ratio bomb in a tar", bombTar, tight, ErrLimit},
				{"ratio bomb as a file", bombFile, tight, ErrLimit},
				{"size bomb in a tar", bombTar, bytesOnly, ErrLimit},
				{"size bomb as a file", bombFile, bytesOnly, ErrLimit},
				{"count bomb", c.pack(t, makeTar(t, tarEntry{hdr: tar.Header{Name: "a"}}, tarEntry{hdr: tar.Header{Name: "b"}})), entriesOnly, ErrLimit},
				{"traversal", c.pack(t, rawTar("../../evil", '0', "x")), DefaultLimits(), ErrUnsafeEntry},
				{"absolute", c.pack(t, rawTar("/etc/evil", '0', "x")), DefaultLimits(), ErrUnsafeEntry},
				{"truncated tar", c.pack(t, tarBomb[:4096]), DefaultLimits(), ErrInvalid},
				{"truncated stream", func() []byte { b := c.pack(t, []byte(strings.Repeat("text ", 999))); return b[:len(b)-9] }(), DefaultLimits(), ErrInvalid},
				{"garbage after the magic", append(bytes.Clone(c.pack(t, []byte("x"))[:4]), "garbage garbage garbage"...), DefaultLimits(), ErrInvalid},
			} {
				if _, _, err := e.extractAs(t, "in"+c.ext, a.data, a.lim); !errors.Is(err, a.want) {
					t.Errorf("%s: %v, want %v", a.name, err, a.want)
				}
			}
			// The data behind the tar is read for its checksum in xz and
			// zstd, under the same bounds.
			if c.ext == ".xz" || c.ext == ".zst" {
				packed := c.pack(t, trailing)
				for _, lim := range []Limits{tight, bytesOnly} {
					if _, _, err := e.extractAs(t, "in"+c.ext, packed, lim); !errors.Is(err, ErrLimit) {
						t.Errorf("trailing data: %v", err)
					}
				}
			}
			if after := used(); after != before {
				t.Errorf("used bytes %d → %d after refused archives", before, after)
			}
			dest, res, err := e.extractAs(t, "in"+c.ext, c.pack(t, makeTar(t,
				tarEntry{hdr: tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"}},
				tarEntry{hdr: tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}},
				tarEntry{hdr: tar.Header{Name: "dev", Typeflag: tar.TypeBlock, Devmajor: 8}},
				tarEntry{hdr: tar.Header{Name: "null", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}},
				tarEntry{hdr: tar.Header{Name: "fifo", Typeflag: tar.TypeFifo}},
				tarEntry{hdr: tar.Header{Name: "ok"}, data: "x"},
			)), DefaultLimits())
			must(t, err)
			if keys(e.tree(t, dest)) != "ok" || res.Skipped != 5 || res.SkippedBy != (Skips{Links: 2, Specials: 3}) {
				t.Errorf("links and devices: %+v, %s", res, keys(e.tree(t, dest)))
			}
		})
	}
}

// The checksum behind the last block of a tar.xz or tar.zst is verified,
// although the tar reader stops before it: a damaged one publishes nothing.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestCompressedTarChecksumIsVerified(t *testing.T) {
	e := newEnv(t, 0)
	data := makeTar(t, tarEntry{hdr: tar.Header{Name: "a"}, data: strings.Repeat("payload ", 5000)})
	x := xzed(t, data)
	index := (int(binary.LittleEndian.Uint32(x[len(x)-8:])) + 1) * 4
	check := len(x) - 12 - index - 1 // the last byte of the block's CRC64
	z := zstded(t, data)
	for name, c := range map[string]struct {
		data []byte
		at   int
	}{"a.tar.xz": {x, check}, "a.tar.zst": {z, len(z) - 1}} {
		if _, _, err := e.extractAs(t, name, c.data, DefaultLimits()); err != nil {
			t.Fatalf("%s intact: %v", name, err)
		}
		damaged := bytes.Clone(c.data)
		damaged[c.at] ^= 1
		if _, _, err := e.extractAs(t, name, damaged, DefaultLimits()); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s damaged: %v", name, err)
		}
	}
}

// SPEC-0014 D15 for a single file: a denied output name is refused.
func TestSingleFileDenied(t *testing.T) {
	e := newEnv(t, 0)
	deny(t, e, "*.jar")
	if _, _, err := e.extractAs(t, "server.jar.xz", xzed(t, []byte("x")), DefaultLimits()); !errors.Is(err, fs.ErrDenied) {
		t.Fatalf("denied output: %v", err)
	}
	if dest, _, err := e.extractAs(t, "server.txt.xz", xzed(t, []byte("x")), DefaultLimits()); err != nil || keys(e.tree(t, dest)) != "server.txt" {
		t.Fatalf("allowed output: %v", err)
	}
	// The refusal comes before the content is written (S-06).
	small := newEnv(t, 4<<20)
	deny(t, small, "*.jar")
	if _, _, err := small.extractAs(t, "server.jar.xz", xzed(t, bytes.Repeat([]byte("quota "), 1<<20)), DefaultLimits()); !errors.Is(err, fs.ErrDenied) {
		t.Fatalf("denied output larger than the quota: %v", err)
	}
}

// endless repeats a compressed stream without content. It ends the operation
// after some of them and reports how much was read after that.
type endless struct {
	empty       []byte
	cancel      context.CancelFunc
	pending     []byte
	read, after int
}

func (r *endless) Read(p []byte) (int, error) {
	if r.after > 4<<20 {
		return 0, io.EOF // the decoder read on
	}
	if len(r.pending) == 0 {
		r.pending = r.empty
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if r.read += n; r.read > 256<<10 {
		r.cancel()
		r.after += n
	}
	return n, nil
}

// A decoder that finds no output in an endless run of empty members, streams
// or frames ends with the operation: cancel, revocation and the time limits
// hold without a single decoded byte (S-07).
//
// AC: SPEC-0003 AC-54
func TestAttackDecoderWithoutOutput(t *testing.T) {
	for i, format := range []Format{FormatTarGzip, FormatTarBzip2, FormatTarXz, FormatTarZstd} {
		ctx, cancel := context.WithCancel(t.Context())
		g, stop := newGuard(ctx, DefaultLimits())
		src := &endless{empty: compressors[i].pack(t, nil), cancel: cancel}
		x := &extractor{g: g, lim: DefaultLimits()}
		decoded, end, err := x.decoder(format, &countingReader{g: g, r: src, n: &x.consumed})
		if err == nil {
			_, err = decoded.Read(make([]byte, 512))
			err = x.decodeError(err)
			end()
		}
		if !errors.Is(err, context.Canceled) || src.after > compressedBuffer {
			t.Errorf("%s: err = %v after another %d bytes", format, err, src.after)
		}
		stop()
		cancel()
	}
}

// A single file of unknown size respects the server's quota (S-06).
func TestSingleFileQuota(t *testing.T) {
	e := newEnv(t, 4<<20)
	for _, c := range compressors {
		_, before, _ := e.root.UsageState()
		if _, _, err := e.extractAs(t, "big"+c.ext, c.pack(t, bytes.Repeat([]byte("quota "), 1<<20)), DefaultLimits()); !errors.Is(err, fs.ErrQuotaExceeded) {
			t.Fatalf("%s: %v", c.ext, err)
		}
		if _, after, _ := e.root.UsageState(); after != before {
			t.Fatalf("%s: used bytes %d → %d", c.ext, before, after)
		}
	}
}

// systemTar lists and extracts an archive with the system's tar.
func systemTar(t *testing.T, file string) string {
	t.Helper()
	out := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "tar", "-xf", file, "-C", out) //nolint:gosec // fixed program, test paths
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("system tar: %v\n%s", err, b)
	}
	return out
}

// SPEC-0003 AC-54: Compress writes tar.bz2 and tar.xz that extract again and
// that the system's tar reads; links are skipped and counted as in the other
// formats.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestCompressBzip2AndXz(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	must(t, e.root.MkdirAll(ctx, "srv/world/empty", 0))
	big := strings.Repeat("a", 1<<20) + strings.Repeat("minecraft:stone,", 60_000) + strings.Repeat("\x00\xff", 1<<19)
	must(t, e.root.Create(ctx, "srv/world/level.dat", strings.NewReader(big), int64(len(big)), 0))
	must(t, e.root.Create(ctx, "srv/start.sh", strings.NewReader("#!/bin/sh\n"), 10, 0o755))
	must(t, os.Symlink("/etc/passwd", filepath.Join(e.dir, "srv/world/link")))
	for _, f := range []Format{FormatTarBzip2, FormatTarXz} {
		dest := "backup." + string(f)
		res, err := Compress(ctx, e.root, []string{"srv"}, dest, f, DefaultLimits(), nil)
		must(t, err)
		staging, err := e.root.CreateStaging(ctx, "extract-rt")
		must(t, err)
		_, err = Extract(ctx, e.root, dest, dest+".out", staging, DefaultLimits(), nil)
		must(t, err)
		tree := e.tree(t, dest+".out")
		if want := "srv\nsrv/start.sh\nsrv/world\nsrv/world/empty\nsrv/world/level.dat"; keys(tree) != want {
			t.Fatalf("%s tree:\n%s", f, keys(tree))
		}
		if !tree["srv/start.sh"].exec || tree["srv/world/level.dat"].exec || res.Skipped != 1 || res.Entries != 5 || res.Bytes != int64(len(big))+10 {
			t.Fatalf("%s: %+v", f, res)
		}
		if got, err := Detect(ctx, e.root, dest); err != nil || got != f {
			t.Fatalf("%s detected as %v, %v", f, got, err)
		}
		out := systemTar(t, filepath.Join(e.dir, dest))
		b, err := iofs.ReadFile(os.DirFS(out), "srv/world/level.dat")
		if err != nil || string(b) != big {
			t.Fatalf("%s through the system tar: %v", f, err)
		}
		if info, err := os.Stat(filepath.Join(out, "srv/start.sh")); err != nil || info.Mode().Perm()&0o100 == 0 {
			t.Fatalf("%s: execute bit lost: %v", f, err)
		}
		if e.size(t, dest) > int64(len(big))/20 {
			t.Fatalf("%s: %d bytes, not compressed", f, e.size(t, dest))
		}
	}
	if e.m.len() != 0 {
		t.Fatal("records left")
	}
}

// S-06: tar.bz2 and tar.xz have no size bound to reserve, so quota is
// admitted while they are written; running out publishes nothing and gives
// everything back.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestCompressUnknownSizeQuota(t *testing.T) {
	e := newEnv(t, 3<<20)
	noise := make([]byte, 2<<20)
	state := uint32(1)
	for i := range noise { // xorshift: incompressible and repeatable
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		noise[i] = byte(state & 0xff)
	}
	e.put(t, "data", noise)
	_, before, _ := e.root.UsageState()
	for _, f := range []Format{FormatTarBzip2, FormatTarXz} {
		if _, err := Compress(context.Background(), e.root, []string{"data"}, "data.out", f, DefaultLimits(), nil); !errors.Is(err, fs.ErrQuotaExceeded) {
			t.Fatalf("%s: %v", f, err)
		}
		if _, err := e.root.Lstat(context.Background(), "data.out"); !errors.Is(err, fs.ErrNotFound) {
			t.Fatalf("%s: published", f)
		}
		if _, after, _ := e.root.UsageState(); after != before {
			t.Fatalf("%s: used bytes %d → %d", f, before, after)
		}
		if entries, _ := os.ReadDir(e.area); len(entries) != 0 || e.m.len() != 0 {
			t.Fatalf("%s: temp left: %v", f, entries)
		}
	}
}
