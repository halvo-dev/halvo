//go:build linux || darwin

package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// SPEC-0003 AC-11: archives of one tree produced by Info-ZIP zip, Go
// archive/zip, GNU tar and POSIX/PAX tar (gzip, bzip2) extract to the same
// tree (testdata/generate.sh).
// AC: SPEC-0003 AC-11
func TestStandardTreesExtractToTheSameTree(t *testing.T) {
	e := newEnv(t, 0)
	var first map[string]node
	var firstName string
	for _, name := range []string{"tree-infozip.zip", "tree-go.zip", "tree-gnu.tar", "tree-gnu.tar.gz", "tree-pax.tar", "tree-pax.tar.bz2"} {
		data, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed testdata names
		must(t, err)
		dest, res, err := e.extract(t, data, Limits{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := e.tree(t, dest)
		if res.Skipped != 0 || res.Entries < 10 {
			t.Fatalf("%s: %+v", name, res)
		}
		if first == nil {
			first, firstName = got, name
			for _, want := range []string{"top/README.txt", "top/bin/run.sh", "top/empty", "top/ünïcödé.txt", "top/deep/a/b/c/d/e/f/file.txt", "top/data.bin", "top/" + strings.Repeat("l", 150) + ".txt"} {
				if _, ok := got[want]; !ok {
					t.Fatalf("%s lacks %q:\n%s", name, want, keys(got))
				}
			}
			if !got["top/bin/run.sh"].exec || got["top/README.txt"].exec || !got["top/empty"].dir {
				t.Fatalf("%s: modes %+v %+v", name, got["top/bin/run.sh"], got["top/README.txt"])
			}
			continue
		}
		if keys(got) != keys(first) {
			t.Fatalf("%s and %s differ:\n%s\n---\n%s", name, firstName, keys(got), keys(first))
		}
		for k, v := range got {
			if first[k] != v {
				t.Fatalf("%s: %s differs from %s", name, k, firstName)
			}
		}
	}
	if e.m.len() != 0 {
		t.Fatal("records left")
	}
}

// patchCentral rewrites a field of every central directory entry of a zip
// whose name matches.
func patchCentral(t *testing.T, data []byte, name string, field int, value uint32) []byte {
	t.Helper()
	out := append([]byte{}, data...)
	patched := false
	for i := 0; i+46 <= len(out); i++ {
		if binary.LittleEndian.Uint32(out[i:]) != 0x02014b50 {
			continue
		}
		n := int(binary.LittleEndian.Uint16(out[i+28:]))
		if string(out[i+46:i+46+n]) == name {
			switch field {
			case 8: // general purpose flags, 2 bytes
				binary.LittleEndian.PutUint16(out[i+8:], uint16(value&0xffff))
			default:
				binary.LittleEndian.PutUint32(out[i+field:], value)
			}
			patched = true
		}
	}
	if !patched {
		t.Fatalf("no central entry %q", name)
	}
	return out
}

func localOffset(t *testing.T, data []byte, name string) uint32 {
	t.Helper()
	for i := 0; i+46 <= len(data); i++ {
		if binary.LittleEndian.Uint32(data[i:]) == 0x02014b50 {
			n := int(binary.LittleEndian.Uint16(data[i+28:]))
			if string(data[i+46:i+46+n]) == name {
				return binary.LittleEndian.Uint32(data[i+42:])
			}
		}
	}
	t.Fatalf("no central entry %q", name)
	return 0
}

// SPEC-0003 AC-11: unsafe names, collisions, corrupt and lying archives,
// bombs and limits. Every failure leaves no destination and Cleanup finishes
// the staging directory (checked by env.extract).
// AC: SPEC-0003 AC-11
func TestExtractRefusals(t *testing.T) {
	e := newEnv(t, 0)
	z := func(entries ...zipEntry) []byte { return makeZip(t, entries...) }
	ta := func(entries ...tarEntry) []byte { return makeTar(t, entries...) }
	reg := func(name, data string) tarEntry { return tarEntry{hdr: tar.Header{Name: name}, data: data} }
	dir := func(name string) tarEntry {
		return tarEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0755}}
	}

	two := z(zipEntry{name: "a", data: "aaaaaaaaaaaaaaaaaaaa"}, zipEntry{name: "b", data: "bbbbbbbbbbbbbbbbbbbb"})
	overlap := patchCentral(t, two, "b", 42, localOffset(t, two, "a"))
	sizeShort := patchCentral(t, z(zipEntry{name: "a", data: strings.Repeat("x", 100)}), "a", 24, 50)
	sizeLong := patchCentral(t, z(zipEntry{name: "a", data: strings.Repeat("x", 100)}), "a", 24, 150)
	encrypted := patchCentral(t, z(zipEntry{name: "a", data: "x"}), "a", 8, 0x1|0x8)
	full := z(zipEntry{name: "a", data: strings.Repeat("y", 4000)})
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(ta(reg("a", strings.Repeat("z", 5000))))
	_ = gw.Close()
	paxBomb := append(rawTarHeader("././@PaxHeader", 'x', 2<<20), pad512(append([]byte("2097161 comment="), bytes.Repeat([]byte("p"), 2<<20)...))...)
	paxBomb = append(paxBomb, make([]byte, 1024)...)
	sparseOld := append(rawTarHeader("sparse", 'S', 0), make([]byte, 1024)...)
	tarLie := append(rawTarHeader("short", '0', 4096), pad512([]byte("only a little"))...)
	deep := strings.Repeat("d/", 64) + "f"
	long := strings.Repeat("n", 200) + "/" + strings.Repeat("m", 200)
	for len(long) <= 4096 {
		long += "/" + strings.Repeat("m", 200)
	}
	var zeros bytes.Buffer
	zw := zip.NewWriter(&zeros)
	w, _ := zw.Create("zeros")
	_, _ = w.Write(make([]byte, 40<<20))
	_ = zw.Close()

	for _, c := range []struct {
		name string
		data []byte
		lim  Limits
		want error
	}{
		{"zip slip dot-dot", z(zipEntry{name: "../evil", data: "x"}), Limits{}, ErrUnsafeEntry},
		{"zip slip nested", z(zipEntry{name: "a/../../evil", data: "x"}), Limits{}, ErrUnsafeEntry},
		{"zip absolute", z(zipEntry{name: "/etc/passwd", data: "x"}), Limits{}, ErrUnsafeEntry},
		{"zip drive letter", z(zipEntry{name: "C:/evil", data: "x"}), Limits{}, ErrUnsafeEntry},
		{"zip backslash", z(zipEntry{name: `a\..\..\evil`, data: "x"}), Limits{}, ErrUnsafeEntry},
		{"zip empty component", z(zipEntry{name: "a//b", data: "x"}), Limits{}, ErrUnsafeEntry},
		{"zip dot component", z(zipEntry{name: "./a", data: "x"}), Limits{}, ErrUnsafeEntry},
		{"zip recovery area", z(zipEntry{name: ".halvo-tmp/x", data: "x"}), Limits{}, ErrUnsafeEntry},
		{"zip two trailing slashes", z(zipEntry{name: "d//"}), Limits{}, ErrUnsafeEntry},
		{"tar trailing slash on a file", rawTar("file/", '0', "x"), Limits{}, ErrUnsafeEntry},
		{"tar two trailing slashes", rawTar("d//", '5', ""), Limits{}, ErrUnsafeEntry},
		{"tar slip", ta(reg("../../evil", "x")), Limits{}, ErrUnsafeEntry},
		{"tar absolute", ta(reg("/abs", "x")), Limits{}, ErrUnsafeEntry},
		{"zip NUL", z(zipEntry{name: "a\x00b", data: "x"}), Limits{}, ErrUnsafeEntry},
		{"duplicate file", z(zipEntry{name: "a", data: "1"}, zipEntry{name: "a", data: "2"}), Limits{}, ErrInvalid},
		{"duplicate directory", ta(dir("d/"), dir("d")), Limits{}, ErrInvalid},
		{"file then directory", ta(reg("a", "x"), dir("a/")), Limits{}, ErrInvalid},
		{"directory then file", ta(dir("a/"), reg("a", "x")), Limits{}, ErrInvalid},
		{"file as parent", ta(reg("a", "x"), reg("a/b", "y")), Limits{}, ErrInvalid},
		{"overlapping zip entries", overlap, Limits{}, ErrInvalid},
		{"zip size shorter than declared", sizeLong, Limits{}, ErrInvalid},
		{"zip size longer than declared", sizeShort, Limits{}, ErrInvalid},
		{"truncated zip", full[:len(full)/2], Limits{}, ErrInvalid},
		{"truncated tar.gz", gz.Bytes()[:gz.Len()/2], Limits{}, ErrInvalid},
		{"tar body shorter than its header", tarLie, Limits{}, ErrInvalid},
		{"encrypted zip", encrypted, Limits{}, ErrInvalid},
		{"not an archive", []byte("plain text, not an archive"), Limits{}, ErrInvalid},
		{"ratio bomb", zeros.Bytes(), Limits{MaxRatio: 250, RatioGraceBytes: 1 << 20}, ErrLimit},
		{"count bomb", ta(reg("1", "x"), reg("2", "x"), reg("3", "x"), reg("4", "x")), Limits{MaxEntries: 3}, ErrLimit},
		{"implied directories count", ta(reg("a/b/c/d", "x")), Limits{MaxEntries: 3}, ErrLimit},
		{"total-size bomb", ta(reg("a", strings.Repeat("x", 2000))), Limits{MaxTotalBytes: 1000}, ErrLimit},
		{"depth", ta(reg(deep, "x")), Limits{}, ErrLimit},
		{"name length", ta(tarEntry{hdr: tar.Header{Name: long, Format: tar.FormatPAX}, data: "x"}), Limits{}, ErrLimit},
		{"PAX bomb", paxBomb, Limits{}, ErrInvalid},
		{"sparse tar", sparseOld, Limits{}, ErrInvalid},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := e.extract(t, c.data, c.lim)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
	if e.m.len() != 0 {
		t.Fatalf("%d records left", e.m.len())
	}
}

// Link, device, FIFO and socket entries are skipped and counted; setuid,
// setgid and sticky never survive; an explicit directory after an implied
// one is a no-op.
func TestExtractSkipsSpecialEntriesAndStripsModes(t *testing.T) {
	e := newEnv(t, 0)
	data := makeTar(t,
		tarEntry{hdr: tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}},
		tarEntry{hdr: tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "a/b"}},
		tarEntry{hdr: tar.Header{Name: "dev", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 5}},
		tarEntry{hdr: tar.Header{Name: "blk", Typeflag: tar.TypeBlock, Devmajor: 8}},
		tarEntry{hdr: tar.Header{Name: "fifo", Typeflag: tar.TypeFifo}},
		tarEntry{hdr: tar.Header{Name: "a/b", Mode: 04755}, data: "suid"},
		tarEntry{hdr: tar.Header{Name: "a/", Typeflag: tar.TypeDir, Mode: 07777}},
		tarEntry{hdr: tar.Header{Name: "plain", Mode: 02644}, data: "sgid"},
	)
	dest, res, err := e.extract(t, data, Limits{})
	must(t, err)
	if res.Skipped != 5 || res.Entries != 8 {
		t.Fatalf("result %+v", res)
	}
	tree := e.tree(t, dest)
	if keys(tree) != "a\na/b\nplain" {
		t.Fatalf("tree:\n%s", keys(tree))
	}
	if !tree["a/b"].exec || tree["plain"].exec {
		t.Fatal("execute bits not mapped")
	}
	b, err := e.root.Lstat(context.Background(), dest+"/a/b")
	must(t, err)
	if b.Perm() != 0755 || b.Mode&07000 != 0 {
		t.Fatalf("mode %o", b.Mode)
	}
	a, err := e.root.Lstat(context.Background(), dest+"/a")
	must(t, err)
	if a.Perm() != 0755 || a.Mode&07000 != 0 {
		t.Fatalf("directory mode %o", a.Mode)
	}
	// zip symlink entries are skipped too.
	zdata := makeZip(t, zipEntry{name: "zlink", data: "/etc/passwd", mode: os.ModeSymlink | 0777}, zipEntry{name: "ok", data: "fine"})
	dest, res, err = e.extract(t, zdata, Limits{})
	must(t, err)
	if res.Skipped != 1 || keys(e.tree(t, dest)) != "ok" {
		t.Fatalf("zip symlink: %+v %s", res, keys(e.tree(t, dest)))
	}
}

// The destination must not exist; a canceled extraction publishes nothing.
func TestExtractDestinationAndCancel(t *testing.T) {
	e := newEnv(t, 0)
	data := makeZip(t, zipEntry{name: "a", data: "x"})
	e.put(t, "src.zip", data)
	must(t, e.root.Mkdir(context.Background(), "exists", 0))
	staging, err := e.root.CreateStaging(context.Background(), "extract-dest")
	must(t, err)
	_, err = Extract(context.Background(), e.root, "src.zip", "exists", staging, Limits{}, nil)
	if !errors.Is(err, ErrDestination) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Extract(ctx, e.root, "src.zip", "new", staging, Limits{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if _, err := e.root.Lstat(context.Background(), "new"); !errors.Is(err, fs.ErrNotFound) {
		t.Fatal("canceled extraction published")
	}
	e.cleanup(t, staging)
	// Progress is reported.
	staging, err = e.root.CreateStaging(context.Background(), "extract-progress")
	must(t, err)
	var last Progress
	_, err = Extract(context.Background(), e.root, "src.zip", "new", staging, Limits{}, func(p Progress) { last = p })
	must(t, err)
	if last.Entries != 1 || last.ProcessedBytes != 1 || last.TotalBytes != -1 {
		t.Fatalf("progress %+v", last)
	}
}

// Quota exhaustion during extraction publishes nothing and keeps its sentinel.
func TestExtractQuota(t *testing.T) {
	e := newEnv(t, 256<<10)
	data := makeZip(t, zipEntry{name: "big", data: strings.Repeat("q", 1<<20)})
	_, _, err := e.extract(t, data, Limits{})
	if !errors.Is(err, fs.ErrQuotaExceeded) {
		t.Fatalf("err = %v", err)
	}
}

// TASK-0022 review S6: Detect is bounded by the file and the quota, not by
// fs's default 8 GiB read cap.
func TestDetectSparseFileOver8GiB(t *testing.T) {
	e := newEnv(t, 64<<20)
	f, err := os.Create(filepath.Join(e.dir, "big.zip"))
	must(t, err)
	_, err = f.Write([]byte("PK\x03\x04"))
	must(t, err)
	must(t, f.Truncate(9<<30))
	must(t, f.Close())
	got, err := Detect(context.Background(), e.root, "big.zip")
	if err != nil || got != FormatZip {
		t.Fatalf("Detect: %v %v", got, err)
	}
}

// TASK-0022 review S3: a root without a recovery area is refused (fail
// closed) instead of extracting or compressing without D44/D48.
func TestRootWithoutRecoveryAreaRefused(t *testing.T) {
	dir := t.TempDir()
	r, err := fs.New(context.Background(), dir, fs.Config{QuotaBytes: 1 << 20, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}})
	must(t, err)
	defer func() { _ = r.Close(context.Background()) }()
	if r.RecoveryActive() {
		t.Fatal("RecoveryActive without a configured area")
	}
	must(t, r.Create(context.Background(), "a", strings.NewReader("x"), 1, 0))
	if _, err := Compress(context.Background(), r, []string{"a"}, "a.zip", FormatZip, Limits{}, nil); !errors.Is(err, fs.ErrNoRecovery) {
		t.Fatalf("Compress: %v", err)
	}
	if _, err := Extract(context.Background(), r, "a", "out", fs.TempRecord{}, Limits{}, nil); !errors.Is(err, fs.ErrNoRecovery) {
		t.Fatalf("Extract: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("root changed: %v", entries)
	}
}
