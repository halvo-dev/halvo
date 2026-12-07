//go:build linux || darwin

package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// streamOf runs StreamTree over root and returns the stream.
func streamOf(t testing.TB, root *fs.Root, lim fs.RestoreLimits) ([]byte, StreamResult) {
	t.Helper()
	var b bytes.Buffer
	res, err := StreamTree(context.Background(), root, &b, lim, nil)
	must(t, err)
	return b.Bytes(), res
}

// craftStream wraps an arbitrary tar into a transfer stream with a correct
// trailer, as a malicious but protocol-conforming source would.
func craftStream(t testing.TB, tarData []byte, entries int64) []byte {
	t.Helper()
	tr := StreamTrailer{Entries: entries, TarBytes: int64(len(tarData)), SHA256: sha256.Sum256(tarData)}
	b, err := tr.MarshalBinary()
	must(t, err)
	return gzipBytes(t, tarData, b)
}

func gzipBytes(t testing.TB, parts ...[]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw, err := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	must(t, err)
	for _, p := range parts {
		_, err = zw.Write(p)
		must(t, err)
	}
	must(t, zw.Close())
	return out.Bytes()
}

// unpack splits a transfer stream into its tar and trailer bytes.
func unpack(t testing.TB, stream []byte) ([]byte, []byte) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(stream))
	must(t, err)
	plain, err := io.ReadAll(zr)
	must(t, err)
	n := len(plain) - StreamTrailerSize
	return plain[:n], plain[n:]
}

// receive extracts stream into a fresh restore staging of a 64 MiB root.
func receive(t testing.TB, stream []byte, lim TransferLimits) (*env, *fs.FenceOwner, *fs.RestoreStaging, TransferResult, error) {
	t.Helper()
	e, o, s := restoreEnv(t, fs.RestoreLimits{})
	if lim.MaxTotalBytes == 0 {
		lim.MaxTotalBytes = 64 << 20
	}
	res, err := ExtractTransferStream(context.Background(), s, bytes.NewReader(stream), lim, nil)
	return e, o, s, res, err
}

// purged asserts that a failed receive discarded its staging tree and left
// the live root empty (S-16: nothing outside the staging tree).
func purged(t testing.TB, e *env, s *fs.RestoreStaging) {
	t.Helper()
	if len(entriesAt(t, e.area)) != 0 || e.m.has(s.Record().Name) {
		t.Fatalf("staging not purged: %v", entriesAt(t, e.area))
	}
	if len(entriesAt(t, e.dir)) != 0 {
		t.Fatal("failed transfer changed the live tree")
	}
	// Next to the test's roots there are only roots and recovery areas.
	for _, entry := range entriesAt(t, filepath.Dir(e.dir)) {
		if strings.Trim(strings.TrimSuffix(entry.Name(), ".recovery"), "0123456789") != "" {
			t.Fatalf("%s appeared next to the roots", entry.Name())
		}
	}
}

// publish verifies and publishes a received staging tree.
func publish(t testing.TB, e *env, o *fs.FenceOwner, s *fs.RestoreStaging) {
	t.Helper()
	ctx := context.Background()
	_, err := e.root.VerifyTree(ctx, s.Record(), fs.VerifyLimits{})
	must(t, err)
	var cursor fs.PublishCursor
	for done := false; !done; {
		cursor, done, err = e.root.PublishTree(ctx, o, s.Record(), fs.PublishReplace, cursor, fs.Budget{})
		must(t, err)
	}
}

type snapNode struct {
	kind   uint32
	perm   uint32
	data   string
	target string
	ino    uint64
	mtime  int64 // regular files and directories
}

// snapshot reads a host tree without following links (test side only).
func snapshot(t testing.TB, dir string) map[string]snapNode {
	t.Helper()
	out := map[string]snapNode{}
	must(t, filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		var st unix.Stat_t
		must(t, unix.Lstat(p, &st))
		n := snapNode{kind: uint32(st.Mode) & unix.S_IFMT, perm: uint32(st.Mode) & 07777, ino: uint64(st.Ino)} //nolint:unconvert // platform widths
		if n.kind == unix.S_IFREG || n.kind == unix.S_IFDIR {
			n.mtime = int64(st.Mtim.Sec) //nolint:unconvert // platform widths
		}
		switch n.kind {
		case unix.S_IFREG:
			b, err := os.ReadFile(p) //nolint:gosec // test temp dir
			must(t, err)
			n.data = fmt.Sprintf("%x", sha256.Sum256(b))
		case unix.S_IFLNK:
			n.target, err = os.Readlink(p)
			must(t, err)
		}
		out[rel] = n
		return nil
	}))
	return out
}

// sourceTree fills dir with links, special files, sparse, large, deep,
// long and non-ASCII names.
func sourceTree(t testing.TB, dir string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Join(dir, "world/region"), 0750))
	must(t, os.WriteFile(filepath.Join(dir, "world/region/r.0.0.mca"), bytes.Repeat([]byte("chunk"), 1000), 0640)) //nolint:gosec // fixture mode
	must(t, os.WriteFile(filepath.Join(dir, "start.sh"), []byte("#!/bin/sh\n"), 0750))                             //nolint:gosec // fixture mode
	must(t, os.WriteFile(filepath.Join(dir, "empty"), nil, 0600))
	must(t, os.Link(filepath.Join(dir, "start.sh"), filepath.Join(dir, "world/start-link")))
	must(t, os.Symlink("region/r.0.0.mca", filepath.Join(dir, "world/latest")))
	must(t, os.Symlink("world", filepath.Join(dir, "dirlink")))
	must(t, os.Symlink("dangling", filepath.Join(dir, "dangling-link")))
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "absolute")))
	must(t, os.Symlink("../../escape", filepath.Join(dir, "world/escape")))
	must(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0600))
	// A sparse file: 24 MiB apparent, a few bytes of data.
	f, err := os.Create(filepath.Join(dir, "sparse.dat")) //nolint:gosec // test temp dir
	must(t, err)
	must(t, f.Truncate(24<<20))
	_, err = f.WriteAt([]byte("middle"), 12<<20)
	must(t, err)
	must(t, f.Close())
	// A large file beyond fs's 8 MiB reservation window and the gzip window.
	large := make([]byte, 12<<20)
	for i := range large {
		large[i] = byte(i * 7 % 251)
	}
	must(t, os.WriteFile(filepath.Join(dir, "large.bin"), large, 0600))
	deep := filepath.Join(dir, strings.Repeat("d/", 69)+"d")
	must(t, os.MkdirAll(deep, 0700))
	must(t, os.WriteFile(filepath.Join(deep, "leaf"), []byte("deeper than the tenant path policy"), 0600))
	must(t, os.WriteFile(filepath.Join(dir, strings.Repeat("long-name-", 20)), []byte("pax"), 0600))
	must(t, os.WriteFile(filepath.Join(dir, "plugins-äöü-配置.yml"), []byte("utf8"), 0600))
}

func TestStreamTreeRoundTrip(t *testing.T) {
	src := newEnv(t, 1<<30)
	sourceTree(t, src.dir)
	ageTree(t, src.dir)
	measured, err := src.root.MeasureTree(context.Background(), fs.RestoreLimits{})
	must(t, err)
	stream, res := streamOf(t, src.root, fs.RestoreLimits{MaxTotalBytes: measured.Bytes})
	if res.Entries != measured.Entries || res.Bytes != measured.Bytes || res.Usage != measured.Usage || res.Trailer.Entries != res.Entries {
		t.Fatalf("stream %+v measure %+v", res, measured)
	}
	if res.Skipped != 1 || res.SkippedSymlinks != 2 || res.Hardlinks != 1 || res.Symlinks != 3 {
		t.Fatalf("%+v", res)
	}
	tarData, trailer := unpack(t, stream)
	if got, _ := parseStreamTrailer(trailer); got != res.Trailer || int64(len(tarData)) != res.Trailer.TarBytes || sha256.Sum256(tarData) != res.Trailer.SHA256 {
		t.Fatalf("trailer %+v", got)
	}
	// gzip level 1 (header XFL = 4 marks the fastest algorithm).
	if stream[8] != 4 {
		t.Fatalf("gzip XFL %d", stream[8])
	}
	// The receiver bounds extraction by the claimed size and the quota.
	e, o, s, got, err := receive(t, stream, TransferLimits{ClaimedBytes: measured.Bytes})
	must(t, err)
	if int64(got.Entries) != res.Entries || got.Bytes != res.Bytes || got.Trailer != res.Trailer {
		t.Fatalf("received %+v sent %+v", got, res)
	}
	publish(t, e, o, s)
	want, have := snapshot(t, src.dir), snapshot(t, e.dir)
	for _, skipped := range []string{"absolute", "world/escape", "fifo"} {
		delete(want, skipped)
	}
	if len(want) != len(have) {
		t.Fatalf("%d entries sent, %d received", len(want), len(have))
	}
	for name, w := range want {
		h, ok := have[name]
		if !ok || h.kind != w.kind || h.data != w.data || h.target != w.target || (w.kind != unix.S_IFLNK && h.perm != w.perm) || h.mtime != w.mtime {
			t.Fatalf("%s: sent %+v received %+v", name, w, h)
		}
	}
	if have["start.sh"].ino != have["world/start-link"].ino {
		t.Fatal("hardlink not preserved")
	}
}

func TestStreamTreeEmptyRoot(t *testing.T) {
	src := newEnv(t, 0)
	stream, res := streamOf(t, src.root, fs.RestoreLimits{})
	if res.Entries != 0 || res.Trailer.TarBytes != 1024 {
		t.Fatalf("%+v", res)
	}
	e, o, s, got, err := receive(t, stream, TransferLimits{})
	must(t, err)
	if got.Entries != 0 {
		t.Fatal(got)
	}
	publish(t, e, o, s)
	if len(entriesAt(t, e.dir)) != 0 {
		t.Fatal("empty stream created entries")
	}
}

// smallStream is a valid stream of a small tree.
func smallStream(t testing.TB) ([]byte, StreamResult) {
	t.Helper()
	src := newEnv(t, 0)
	must(t, os.MkdirAll(filepath.Join(src.dir, "dir"), 0700))
	for i := range 5 {
		must(t, os.WriteFile(filepath.Join(src.dir, fmt.Sprintf("dir/f%d", i)), bytes.Repeat([]byte{byte('a' + i)}, 3000+i), 0600))
	}
	return streamOf(t, src.root, fs.RestoreLimits{})
}

func TestTransferStreamTrailerMismatchPurges(t *testing.T) {
	stream, res := smallStream(t)
	tarData, trailer := unpack(t, stream)
	mutate := func(fn func(*StreamTrailer)) []byte {
		tr := res.Trailer
		fn(&tr)
		b, err := tr.MarshalBinary()
		must(t, err)
		return gzipBytes(t, tarData, b)
	}
	flipped := append([]byte(nil), tarData...)
	flipped[len(flipped)-1024-1000] ^= 0x01 // inside the last file's content
	for name, s := range map[string][]byte{
		"digest":       mutate(func(tr *StreamTrailer) { tr.SHA256[0] ^= 1 }),
		"entries":      mutate(func(tr *StreamTrailer) { tr.Entries++ }),
		"fewer":        mutate(func(tr *StreamTrailer) { tr.Entries-- }),
		"length":       mutate(func(tr *StreamTrailer) { tr.TarBytes += 512 }),
		"content":      gzipBytes(t, flipped, trailer),
		"extra-blocks": gzipBytes(t, tarData, make([]byte, 512), trailer),
	} {
		t.Run(name, func(t *testing.T) {
			e, _, st, _, err := receive(t, s, TransferLimits{ClaimedBytes: res.Bytes})
			if !errors.Is(err, ErrStreamMismatch) && !errors.Is(err, ErrInvalid) {
				t.Fatalf("error %v", err)
			}
			if name != "extra-blocks" && !errors.Is(err, ErrStreamMismatch) {
				t.Fatalf("error %v, want a trailer mismatch", err)
			}
			purged(t, e, st)
		})
	}
}

func TestTransferStreamTruncatedOrTrailingPurges(t *testing.T) {
	stream, res := smallStream(t)
	tarData, trailer := unpack(t, stream)
	cases := map[string][]byte{
		"no-trailer":       gzipBytes(t, tarData),
		"short-trailer":    gzipBytes(t, tarData, trailer[:StreamTrailerSize-1]),
		"after-trailer":    gzipBytes(t, tarData, trailer, []byte{0}),
		"after-member":     append(append([]byte(nil), stream...), 0),
		"second-member":    append(append([]byte(nil), stream...), gzipBytes(t, nil)...),
		"no-end-marker":    craftStream(t, tarData[:len(tarData)-1024], res.Trailer.Entries),
		"one-end-block":    craftStream(t, tarData[:len(tarData)-512], res.Trailer.Entries),
		"not-gzip":         tarData,
		"empty":            nil,
		"corrupt-checksum": append(append([]byte(nil), stream[:len(stream)-8]...), 0, 0, 0, 0, 0, 0, 0, 0),
	}
	for _, cut := range []int{1, 10, 11, len(stream) / 3, len(stream) / 2, len(stream) - 9, len(stream) - 8, len(stream) - 1} {
		cases[fmt.Sprintf("cut-%d", cut)] = stream[:cut]
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			e, _, st, _, err := receive(t, s, TransferLimits{ClaimedBytes: res.Bytes})
			if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrStreamMismatch) {
				t.Fatalf("error %v", err)
			}
			purged(t, e, st)
		})
	}
}

type failingReader struct {
	r     io.Reader
	after int
}

var errNetwork = errors.New("connection reset")

func (f *failingReader) Read(p []byte) (int, error) {
	if f.after <= 0 {
		return 0, errNetwork
	}
	p = p[:min(len(p), f.after)]
	n, err := f.r.Read(p)
	f.after -= n
	return n, err
}

func TestTransferStreamSourceErrorPurges(t *testing.T) {
	stream, res := smallStream(t)
	e, _, s := restoreEnv(t, fs.RestoreLimits{})
	_, err := ExtractTransferStream(context.Background(), s, &failingReader{r: bytes.NewReader(stream), after: len(stream) / 2}, TransferLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 1 << 20}, ClaimedBytes: res.Bytes}, nil)
	if !errors.Is(err, errNetwork) || !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	purged(t, e, s)
	// Cancellation fails and purges too.
	e, _, s = restoreEnv(t, fs.RestoreLimits{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = ExtractTransferStream(ctx, s, bytes.NewReader(stream), TransferLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 1 << 20}, ClaimedBytes: res.Bytes}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	purged(t, e, s)
}

func TestTransferStreamLimits(t *testing.T) {
	stream, res := smallStream(t)
	// S-06: the claimed size bounds extraction.
	e, _, s, _, err := receive(t, stream, TransferLimits{ClaimedBytes: res.Bytes - 1})
	if !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	purged(t, e, s)
	e, _, s, _, err = receive(t, stream, TransferLimits{ClaimedBytes: res.Bytes, RestoreLimits: fs.RestoreLimits{MaxTotalBytes: res.Bytes - 1}})
	if !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	purged(t, e, s)
	e, _, s, _, err = receive(t, stream, TransferLimits{ClaimedBytes: res.Bytes, RestoreLimits: fs.RestoreLimits{MaxEntries: res.Entries - 1}})
	if !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	purged(t, e, s)
	// S-06: the server's disk limit bounds extraction independently of
	// a claim (the staging admits every window against the quota).
	big := newEnv(t, 0)
	must(t, os.WriteFile(filepath.Join(big.dir, "big"), bytes.Repeat([]byte{1}, 80<<20), 0600))
	bigStream, bigRes := streamOf(t, big.root, fs.RestoreLimits{})
	e, _, s, _, err = receive(t, bigStream, TransferLimits{ClaimedBytes: bigRes.Bytes, RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 1 << 30}})
	// The staging's total bound defaults to the quota (fs.RestoreLimits).
	if !errors.Is(err, fs.ErrQuotaExceeded) && !errors.Is(err, fs.ErrNoSpace) && !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	purged(t, e, s)
	// Invalid arguments have no effect.
	_, _, s = restoreEnv(t, fs.RestoreLimits{})
	if _, err = ExtractTransferStream(context.Background(), s, bytes.NewReader(stream), TransferLimits{ClaimedBytes: -1}, nil); !errors.Is(err, fs.ErrInvalidArgument) {
		t.Fatal(err)
	}
	if _, err = ExtractTransferStream(context.Background(), nil, bytes.NewReader(stream), TransferLimits{}, nil); !errors.Is(err, fs.ErrInvalidArgument) {
		t.Fatal(err)
	}
	must(t, s.Discard(context.Background()))
	// The source side is bounded by the same limits.
	src := newEnv(t, 0)
	for i := range 4 {
		must(t, os.WriteFile(filepath.Join(src.dir, fmt.Sprint(i)), []byte("1234"), 0600))
	}
	for _, lim := range []fs.RestoreLimits{{MaxEntries: 3}, {MaxTotalBytes: 15}} {
		_, err = StreamTree(context.Background(), src.root, io.Discard, lim, nil)
		if !errors.Is(err, ErrLimit) || !errors.Is(err, fs.ErrLimitExceeded) {
			t.Fatal(lim, err)
		}
	}
	_, err = StreamTree(context.Background(), src.root, io.Discard, fs.RestoreLimits{MaxDepth: 1000}, nil)
	if !errors.Is(err, fs.ErrInvalidArgument) {
		t.Fatal(err)
	}
}

type brokenWriter struct{ after int }

func (w *brokenWriter) Write(p []byte) (int, error) {
	if w.after <= 0 {
		return 0, errNetwork
	}
	w.after -= len(p)
	return len(p), nil
}

func TestStreamTreeWriterErrorAndProgress(t *testing.T) {
	src := newEnv(t, 0)
	must(t, os.WriteFile(filepath.Join(src.dir, "big"), bytes.Repeat([]byte("incompressible?"), 1<<20), 0600))
	_, err := StreamTree(context.Background(), src.root, &brokenWriter{after: 1 << 10}, fs.RestoreLimits{}, nil)
	if !errors.Is(err, errNetwork) {
		t.Fatal(err)
	}
	var last Progress
	_, err = StreamTree(context.Background(), src.root, io.Discard, fs.RestoreLimits{}, func(p Progress) { last = p })
	must(t, err)
	if last.Entries != 1 || last.ProcessedBytes != 15<<20 {
		t.Fatalf("%+v", last)
	}
	if _, err = StreamTree(context.Background(), nil, io.Discard, fs.RestoreLimits{}, nil); !errors.Is(err, fs.ErrInvalidArgument) {
		t.Fatal(err)
	}
}

// TestAttackTransferStreamEscapes: S-16 / T-X01. A source that computes a
// correct trailer still cannot write outside the staging tree, follow or
// plant a link, or create a special file.
func TestAttackTransferStreamEscapes(t *testing.T) {
	file := restoreTarEntry{name: "dir/file", body: "safe"}
	dir := restoreTarEntry{name: "dir/", kind: tar.TypeDir, mode: 0755}
	unsafe := map[string][]restoreTarEntry{
		"dotdot":            {{name: "../escape", body: "bad"}},
		"inner-dotdot":      {dir, {name: "dir/../../escape", body: "bad"}},
		"absolute":          {{name: "/etc/cron.d/x", body: "bad"}},
		"backslash":         {{name: "..\\escape", body: "bad"}},
		"symlink-escape":    {{name: "link", kind: tar.TypeSymlink, link: "../../outside"}},
		"symlink-absolute":  {{name: "link", kind: tar.TypeSymlink, link: "/etc"}},
		"write-through-dir": {{name: "link", kind: tar.TypeSymlink, link: "dir"}, dir, {name: "link/file", body: "bad"}},
		"through-symlink":   {dir, {name: "link", kind: tar.TypeSymlink, link: "dir"}, {name: "link/file", body: "bad"}},
		"symlink-chain":     {dir, {name: "dir/up", kind: tar.TypeSymlink, link: ".."}, {name: "out", kind: tar.TypeSymlink, link: "dir/up/.."}},
		"hardlink-outside":  {{name: "hard", kind: tar.TypeLink, link: "../foreign/file"}},
		"hardlink-absolute": {{name: "hard", kind: tar.TypeLink, link: "/etc/shadow"}},
		"hardlink-unstaged": {{name: "hard", kind: tar.TypeLink, link: "live-file"}},
		"hardlink-symlink":  {{name: "link", kind: tar.TypeSymlink, link: "dir"}, {name: "hard", kind: tar.TypeLink, link: "link"}},
		"char-device":       {{name: "dev", kind: tar.TypeChar}},
		"block-device":      {{name: "dev", kind: tar.TypeBlock}},
		"fifo":              {{name: "fifo", kind: tar.TypeFifo}},
		"global-header":     nil,
	}
	cases := map[string]struct {
		entries []restoreTarEntry
		want    error
	}{"duplicate": {[]restoreTarEntry{dir, file, file}, ErrInvalid}}
	for name, entries := range unsafe {
		cases[name] = struct {
			entries []restoreTarEntry
			want    error
		}{entries, ErrUnsafeEntry}
	}
	for name, c := range cases {
		entries := c.entries
		t.Run(name, func(t *testing.T) {
			data := restoreTar(t, entries...)
			if entries == nil {
				var b bytes.Buffer
				w := tar.NewWriter(&b)
				must(t, w.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "x"}}))
				must(t, w.Close())
				data, entries = b.Bytes(), make([]restoreTarEntry, 1)
			}
			e, _, s, _, err := receive(t, craftStream(t, data, int64(len(entries))), TransferLimits{ClaimedBytes: 1 << 20})
			if err == nil {
				t.Fatal("unsafe stream accepted")
			}
			if !errors.Is(err, c.want) || errors.Is(err, ErrStreamMismatch) {
				t.Fatalf("error %v, want %v", err, c.want)
			}
			purged(t, e, s)
		})
	}
}

// TestAttackTransferStreamSparseAndOversize: entries the conforming source
// never sends are refused, and a header that lies about its size cannot
// write beyond the claim.
func TestAttackTransferStreamSparseAndOversize(t *testing.T) {
	sparse := append(rawTarHeader("sparse", tar.TypeGNUSparse, 0), make([]byte, 1024)...)
	e, _, s, _, err := receive(t, craftStream(t, sparse, 1), TransferLimits{ClaimedBytes: 1 << 20})
	if !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	purged(t, e, s)
	huge := restoreTar(t, restoreTarEntry{name: "a", body: strings.Repeat("x", 4096)})
	e, _, s, _, err = receive(t, craftStream(t, huge, 1), TransferLimits{ClaimedBytes: 4095})
	if !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	purged(t, e, s)
}

func TestStreamTrailerParser(t *testing.T) {
	good := StreamTrailer{Entries: 3, TarBytes: 4096}
	good.SHA256[31] = 9
	b, err := good.MarshalBinary()
	must(t, err)
	if got, err := parseStreamTrailer(b); err != nil || got != good {
		t.Fatal(got, err)
	}
	if got, err := readStreamTrailer(bytes.NewReader(b)); err != nil || got != good {
		t.Fatal(got, err)
	}
	set := func(off int, v byte) []byte { c := append([]byte(nil), b...); c[off] = v; return c }
	u64 := func(off int, v uint64) []byte {
		c := append([]byte(nil), b...)
		binary.BigEndian.PutUint64(c[off:], v)
		return c
	}
	for name, bad := range map[string][]byte{
		"short": b[:63], "long": append(append([]byte(nil), b...), 0), "magic": set(0, 'X'), "version": set(8, 2),
		"reserved": set(12, 1), "entries-range": u64(16, 1<<63), "tar-range": u64(24, 1<<63),
		"tar-unaligned": u64(24, 1025), "tar-small": u64(24, 512),
	} {
		if _, err := parseStreamTrailer(bad); !errors.Is(err, ErrInvalid) {
			t.Fatal(name, err)
		}
	}
	if _, err := readStreamTrailer(bytes.NewReader(append(append([]byte(nil), b...), 0))); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := readStreamTrailer(bytes.NewReader(b[:10])); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for _, tr := range []StreamTrailer{{Entries: -1, TarBytes: 1024}, {TarBytes: 1000}, {TarBytes: 0}} {
		if _, err := tr.MarshalBinary(); !errors.Is(err, ErrInvalid) {
			t.Fatal(tr, err)
		}
	}
}

// FuzzStreamTrailer fuzzes the trailer parser (S-07) and its use by the
// receiver: a stream with a fixed, valid tar and a fuzzed, parsable trailer
// is accepted exactly when the trailer is the correct one.
func FuzzStreamTrailer(f *testing.F) {
	tarData := restoreTar(f, restoreTarEntry{name: "file", body: "fuzz"})
	valid := StreamTrailer{Entries: 1, TarBytes: int64(len(tarData)), SHA256: sha256.Sum256(tarData)}
	good, err := valid.MarshalBinary()
	must(f, err)
	f.Add(good)
	f.Add(good[:StreamTrailerSize-1])
	f.Add(append(append([]byte(nil), good...), 0))
	f.Add(make([]byte, StreamTrailerSize))
	f.Add([]byte("HALVOTRS\x01"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<10 {
			return
		}
		tr, perr := parseStreamTrailer(data)
		if perr == nil {
			if len(data) != StreamTrailerSize || tr.Entries < 0 || tr.TarBytes < 1024 || tr.TarBytes%512 != 0 {
				t.Fatalf("accepted %+v from %x", tr, data)
			}
			again, err := tr.MarshalBinary()
			if err != nil || !bytes.Equal(again, data) {
				t.Fatalf("round trip %x != %x (%v)", again, data, err)
			}
		} else if !errors.Is(perr, ErrInvalid) {
			t.Fatalf("unclassified error %v", perr)
		}
		rt, rerr := readStreamTrailer(bytes.NewReader(data))
		if (rerr == nil) != (perr == nil) || rt != tr {
			t.Fatalf("readStreamTrailer %v/%v disagrees with parse %v", rt, rerr, perr)
		}
		// The receiver runs for every parsed trailer (a restore staging per
		// iteration is too slow for every input); refusals of unparsable
		// trailers are covered by TestTransferStreamTruncatedOrTrailingPurges.
		if perr != nil {
			return
		}
		e, _, s, _, err := receive(t, gzipBytes(t, tarData, data), TransferLimits{ClaimedBytes: 1 << 10})
		if bytes.Equal(data, good) {
			must(t, err)
			must(t, s.Discard(context.Background()))
			return
		}
		// With a valid fixed tar, a parsed but different trailer can only
		// be a mismatch.
		if !errors.Is(err, ErrStreamMismatch) {
			t.Fatalf("stream with trailer %x: %v", data, err)
		}
		purged(t, e, s)
	})
}

func TestStreamTreeTarIsStandard(t *testing.T) {
	src := newEnv(t, 0)
	sourceTree(t, src.dir)
	stream, res := streamOf(t, src.root, fs.RestoreLimits{})
	tarData, _ := unpack(t, stream)
	tr := tar.NewReader(bytes.NewReader(tarData))
	var names []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		must(t, err)
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Mode&^0777 != 0 {
			t.Fatalf("%s: %+v", h.Name, h)
		}
		names = append(names, h.Name)
	}
	if int64(len(names)) != res.Entries {
		t.Fatal(len(names), res.Entries)
	}
	sort.Strings(names)
	for _, n := range names {
		if strings.HasPrefix(n, "/") || strings.Contains(n, "..") || n == "fifo" || n == "absolute" {
			t.Fatal(n)
		}
	}
}

// ageTree gives every regular file and directory below dir a distinct,
// whole-second modification time in the past (SPEC-0011 D44 round trip).
func ageTree(t testing.TB, dir string) {
	t.Helper()
	base := time.Date(2018, 3, 4, 5, 6, 7, 0, time.UTC)
	i := 0
	must(t, filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || p == dir || info.Mode()&(os.ModeSymlink|os.ModeNamedPipe|os.ModeSocket|os.ModeDevice) != 0 {
			return err
		}
		i++
		stamp := base.Add(time.Duration(i) * time.Hour)
		return os.Chtimes(p, stamp, stamp) //nolint:gosec // test temp dir, no concurrent writer
	}))
}

// TestExtractStreamKeepsModTimes: backup restores keep file and directory
// modification times too (SPEC-0011 D44, the shared restore staging).
func TestExtractStreamKeepsModTimes(t *testing.T) {
	e, o, s := restoreEnv(t, fs.RestoreLimits{})
	tDir := time.Date(2017, 1, 1, 0, 0, 1, 0, time.UTC)
	tFile := time.Date(2016, 5, 5, 5, 5, 5, 0, time.UTC)
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	must(t, w.WriteHeader(&tar.Header{Name: "plugins/", Typeflag: tar.TypeDir, Mode: 0750, ModTime: tDir}))
	must(t, w.WriteHeader(&tar.Header{Name: "plugins/a.jar", Typeflag: tar.TypeReg, Mode: 0640, Size: 3, ModTime: tFile}))
	_, err := w.Write([]byte("jar"))
	must(t, err)
	must(t, w.Close())
	_, err = ExtractStream(context.Background(), s, bytes.NewReader(b.Bytes()), RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 1 << 20}}, nil)
	must(t, err)
	publish(t, e, o, s)
	got := snapshot(t, e.dir)
	if got["plugins"].mtime != tDir.Unix() || got["plugins/a.jar"].mtime != tFile.Unix() || got["plugins"].perm != 0750 || got["plugins/a.jar"].perm != 0640 {
		t.Fatalf("%+v", got)
	}
}

// TestStreamTreeSkipsLinksFailingVerification: SPEC-0011 D44 with the
// review's pair. The chain link is skipped and reported, and the transfer
// verifies and publishes instead of failing at VerifyTree on every attempt.
func TestStreamTreeSkipsLinksFailingVerification(t *testing.T) {
	src := newEnv(t, 0)
	must(t, os.Mkdir(filepath.Join(src.dir, "a"), 0700))
	must(t, os.Symlink("..", filepath.Join(src.dir, "a/up")))
	must(t, os.Symlink("a/up/..", filepath.Join(src.dir, "out")))
	must(t, os.WriteFile(filepath.Join(src.dir, "data"), []byte("data"), 0600))
	stream, res := streamOf(t, src.root, fs.RestoreLimits{})
	if res.SkippedSymlinks != 1 || len(res.SkippedNames) != 1 || res.SkippedNames[0] != "out" || res.Symlinks != 1 {
		t.Fatalf("%+v", res)
	}
	e, o, s, _, err := receive(t, stream, TransferLimits{ClaimedBytes: res.Bytes})
	must(t, err)
	publish(t, e, o, s)
	if target, err := os.Readlink(filepath.Join(e.dir, "a/up")); err != nil || target != ".." {
		t.Fatal(target, err)
	}
	if _, err := os.Lstat(filepath.Join(e.dir, "out")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("chain link transferred", err)
	}
}

// paxFlood writes tar plaintext made only of PAX extended headers of almost
// 1 MiB each (archive/tar's bound per record), which yield no entry.
func paxFlood(w io.Writer, headers int) error {
	value := strings.Repeat("x", 1<<20-2048)
	rec := fmt.Sprintf(" comment=%s\n", value)
	rec = fmt.Sprintf("%d%s", len(rec)+7, rec) // 7 digits of length
	block := append(rawTarHeader("PaxHeaders/x", tar.TypeXHeader, int64(len(rec))), pad512([]byte(rec))...)
	for range headers {
		if _, err := w.Write(block); err != nil {
			return err
		}
	}
	return nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// TestAttackTransferStreamHeaderFlood: SPEC-0011 D44 with the review's
// probe. About 210 KB of gzip expand to 195 MiB of PAX headers without a
// single entry; the receiver stops after one per-entry allowance.
func TestAttackTransferStreamHeaderFlood(t *testing.T) {
	var probe bytes.Buffer
	zw, err := gzip.NewWriterLevel(&probe, gzip.BestCompression)
	must(t, err)
	must(t, paxFlood(zw, 195))
	must(t, zw.Close())
	if probe.Len() > 400<<10 {
		t.Fatalf("probe is %d bytes", probe.Len())
	}
	// Stream it through a pipe and count the plaintext the source produced.
	pr, pw := io.Pipe()
	gz, err := gzip.NewWriterLevel(pw, gzip.BestCompression)
	must(t, err)
	plain := &countingWriter{w: gz}
	produced := make(chan struct{})
	go func() {
		defer close(produced)
		err := paxFlood(plain, 195)
		if err == nil {
			err = gz.Close()
		}
		_ = pw.CloseWithError(err)
	}()
	e, _, s := restoreEnv(t, fs.RestoreLimits{})
	start := time.Now()
	_, err = ExtractTransferStream(context.Background(), s, pr, TransferLimits{RestoreLimits: fs.RestoreLimits{MaxEntries: 10, MaxTotalBytes: 1 << 20}, ClaimedBytes: 0}, nil)
	_ = pr.CloseWithError(errors.New("receiver done"))
	<-produced // plain is read only after the producer stopped
	if !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	purged(t, e, s)
	// One allowance plus the end marker, plus what gzip and the pipe buffer.
	if plain.n > 8<<20 {
		t.Fatalf("receiver consumed about %d plaintext bytes", plain.n)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("flood not stopped promptly")
	}
}

// TestTransferStreamLongNamesWithinAllowance: names and link targets at the
// restore bounds stay inside the per-entry header allowance.
func TestTransferStreamLongNamesWithinAllowance(t *testing.T) {
	src := newEnv(t, 0)
	// Beyond PATH_MAX as host paths: created by descriptor, one level each.
	component := strings.Repeat("n", 250)
	fd, err := unix.Open(src.dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	must(t, err)
	for range 16 {
		must(t, unix.Mkdirat(fd, component, 0700))
		next, err := unix.Openat(fd, component, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		must(t, err)
		must(t, unix.Close(fd))
		fd = next
	}
	file, err := unix.Openat(fd, strings.Repeat("f", 4096-16*251), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	must(t, err)
	_, err = unix.Write(file, []byte("x"))
	must(t, err)
	must(t, unix.Close(file))
	hops := 818 // a 4090-byte target
	if runtime.GOOS == "darwin" {
		hops = 200 // APFS link targets end at 1023 bytes
	}
	must(t, unix.Symlinkat(strings.Repeat("a/../", hops), fd, "link"))
	must(t, unix.Close(fd))
	stream, res := streamOf(t, src.root, fs.RestoreLimits{})
	if res.Unrepresentable != 0 || res.SkippedSymlinks != 0 || res.Symlinks != 1 {
		t.Fatalf("%+v", res)
	}
	tarData, _ := unpack(t, stream)
	if per := (int64(len(tarData)) - 1024 - res.Bytes) / res.Entries; per > streamHeaderAllowance {
		t.Fatalf("%d header bytes per entry", per)
	}
	e, o, s, _, err := receive(t, stream, TransferLimits{ClaimedBytes: res.Bytes})
	must(t, err)
	publish(t, e, o, s)
}
