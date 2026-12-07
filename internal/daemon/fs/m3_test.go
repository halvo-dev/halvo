//go:build linux || darwin

package fs

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
)

// SPEC-0003 AC-05: Lstat never follows, reports every type, returns ModTime
// and a stable Identity; OpenDir pages carry the same metadata.
// AC: SPEC-0003 AC-05
func TestLstatNoFollowIdentityModTime(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Create(ctx, "file", strings.NewReader("hello"), 5, 0))
	must(t, r.Mkdir(ctx, "dir", 0))
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "link")))
	must(t, os.Symlink("file", filepath.Join(dir, "inroot")))
	must(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0600))

	file, err := r.Lstat(ctx, "file")
	must(t, err)
	info, err := os.Lstat(filepath.Join(dir, "file"))
	must(t, err)
	if file.Name != "file" || file.Size != 5 || file.Mode&unix.S_IFMT != unix.S_IFREG || !file.ModTime.Equal(info.ModTime()) || file.Identity == "" {
		t.Fatalf("file entry %+v (os %v)", file, info.ModTime())
	}
	must(t, r.Chmod(ctx, "file", 0600))
	again, err := r.Lstat(ctx, "file")
	must(t, err)
	if again.Identity != file.Identity || again.Identity != statIdentity(t, filepath.Join(dir, "file")) {
		t.Fatalf("identity not stable: %q %q", file.Identity, again.Identity)
	}
	for name, want := range map[string]uint32{"link": unix.S_IFLNK, "inroot": unix.S_IFLNK, "fifo": unix.S_IFIFO, "dir": unix.S_IFDIR} {
		e, err := r.Lstat(ctx, name)
		must(t, err)
		if e.Mode&unix.S_IFMT != want {
			t.Errorf("%s: mode %o, want type %o", name, e.Mode, want)
		}
		if e.Identity == file.Identity {
			t.Errorf("%s shares the file's identity", name)
		}
	}
	link, _ := r.Lstat(ctx, "inroot")
	if link.Identity == file.Identity || link.Size == 5 {
		t.Fatal("Lstat followed an in-root symlink")
	}
	rootEntry, err := r.Lstat(ctx, ".")
	must(t, err)
	if rootEntry.Mode&unix.S_IFMT != unix.S_IFDIR {
		t.Fatal(rootEntry)
	}
	_, err = r.Lstat(ctx, "link/x")
	wantError(t, err, ErrSymlinkRefused)
	_, err = r.Lstat(ctx, "missing")
	wantError(t, err, ErrNotFound)
	_, err = r.Lstat(ctx, "../x")
	wantError(t, err, ErrOutsideRoot)

	// A replaced file has another identity.
	must(t, r.WriteFile(ctx, "file", strings.NewReader("new"), 3, 0))
	replaced, err := r.Lstat(ctx, "file")
	must(t, err)
	if replaced.Identity == file.Identity {
		t.Fatal("identity survived a replace")
	}

	cursor, err := r.OpenDir(ctx, ".")
	must(t, err)
	defer func() { must(t, cursor.Close()) }()
	page, err := cursor.Next(ctx, 16)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	for _, e := range page {
		l, err := r.Lstat(ctx, e.Name)
		must(t, err)
		if l.Identity != e.Identity || !l.ModTime.Equal(e.ModTime) || l.Mode != e.Mode {
			t.Errorf("listing %+v != Lstat %+v", e, l)
		}
	}
	old, err := r.ReadDir(ctx, ".", 0, 16)
	must(t, err)
	for _, e := range old {
		if e.Identity == "" || e.ModTime.IsZero() {
			t.Errorf("ReadDir entry without metadata: %+v", e)
		}
	}
}

// SPEC-0003 AC-05: ReadAt equals sequential reads at every offset, refuses
// reads beyond maxBytes, works concurrently; Stat answers from the descriptor
// after the path was renamed and replaced.
// AC: SPEC-0003 AC-05
func TestReaderReadAtAndStat(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	data := make([]byte, 70<<10+13)
	_, _ = rand.Read(data)
	must(t, r.Create(ctx, "data", bytes.NewReader(data), int64(len(data)), 0))
	f, err := r.Open(ctx, "data", int64(len(data)))
	must(t, err)
	defer func() { must(t, f.Close()) }()
	buf := make([]byte, 17)
	for off := 0; off <= len(data); off++ {
		n, err := f.ReadAt(buf, int64(off))
		want := data[off:min(off+len(buf), len(data))]
		if !bytes.Equal(buf[:n], want) {
			t.Fatalf("offset %d: %d bytes differ", off, n)
		}
		if n < len(buf) && !errors.Is(err, io.EOF) || n == len(buf) && err != nil {
			t.Fatalf("offset %d: n=%d err=%v", off, n, err)
		}
	}
	// ReadAt does not move the sequential offset.
	head := make([]byte, 5)
	_, err = io.ReadFull(f, head)
	must(t, err)
	if !bytes.Equal(head, data[:5]) {
		t.Fatal("sequential read moved by ReadAt")
	}
	// Concurrent positional reads.
	var wg sync.WaitGroup
	var bad atomic.Int32
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			b := make([]byte, 4096)
			for off := g * 997; off < len(data)-len(b); off += 8 * 997 {
				n, err := f.ReadAt(b, int64(off))
				if err != nil || !bytes.Equal(b[:n], data[off:off+n]) {
					bad.Add(1)
				}
			}
		}(g)
	}
	wg.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d concurrent reads differ", bad.Load())
	}
	_, err = f.ReadAt(buf, -1)
	wantError(t, err, ErrInvalidArgument)

	// The file grows beyond maxBytes behind the reader: reads beyond the cap fail.
	grow, err := os.OpenFile(filepath.Join(dir, "data"), os.O_WRONLY|os.O_APPEND, 0) //nolint:gosec // test temp dir
	must(t, err)
	_, err = grow.Write([]byte("more"))
	must(t, err)
	must(t, grow.Close())
	n, err := f.ReadAt(make([]byte, 10), int64(len(data)-3))
	if n != 3 {
		t.Fatalf("read up to the cap: %d", n)
	}
	wantError(t, err, ErrLimitExceeded)
	_, err = f.ReadAt(make([]byte, 1), int64(len(data)))
	wantError(t, err, ErrLimitExceeded)

	// Stat comes from the descriptor: rename and replace the path.
	before := f.Stat()
	must(t, r.Rename(ctx, "data", "moved"))
	must(t, r.Create(ctx, "data", strings.NewReader("x"), 1, 0))
	after := f.Stat()
	if after.Identity != before.Identity || after.Size != int64(len(data))+4 || after.Name != "data" {
		t.Fatalf("Stat after rename: %+v (before %+v)", after, before)
	}
	current, err := r.Lstat(ctx, "data")
	must(t, err)
	if current.Identity == after.Identity {
		t.Fatal("Stat followed the path")
	}

	// A small cap: everything beyond it is refused, within it readable.
	small, err := r.Open(ctx, "moved", 0)
	must(t, err)
	defer func() { must(t, small.Close()) }()
	capped, err := r.Open(ctx, "data", 1)
	must(t, err)
	defer func() { must(t, capped.Close()) }()
	if n, err := capped.ReadAt(make([]byte, 4), 0); n != 1 || !errors.Is(err, io.EOF) {
		t.Fatalf("capped read: %d %v", n, err)
	}
}

// ReadAt honors the reader's context.
func TestReaderReadAtContext(t *testing.T) {
	r, _ := fixture(t, Config{})
	must(t, r.Create(context.Background(), "f", strings.NewReader("abc"), 3, 0))
	ctx, cancel := context.WithCancel(context.Background())
	f, err := r.Open(ctx, "f", 0)
	must(t, err)
	defer func() { must(t, f.Close()) }()
	cancel()
	_, err = f.ReadAt(make([]byte, 1), 0)
	wantError(t, err, context.Canceled)
}

// SPEC-0003 AC-06: two parallel unknown-size writes of one tenant succeed
// when their sum fits; the crossing one fails with ErrQuotaExceeded, leaves no
// temp and keeps the old destination.
// AC: SPEC-0003 AC-06
func TestSizeUnknownQuotaWindows(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 1 << 20})
	_, block, err := space(int(r.dir.Fd()))
	must(t, err)
	r.cfg.QuotaBytes = 64 * block
	r.cfg.ReservationChunkBytes = block
	ctx := context.Background()
	must(t, r.Create(ctx, "old", strings.NewReader("keep"), 4, 0))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, name := range []string{"a", "b"} {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			errs[i] = r.Create(ctx, name, io.LimitReader(zeroReader{}, 20*block), SizeUnknown, 0)
		}(i, name)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("parallel unknown-size write %d: %v", i, err)
		}
	}
	// Used now: old (1 block) + a + b (20 blocks each) = 41 of 64 blocks.
	wantError(t, r.WriteFile(ctx, "old", io.LimitReader(zeroReader{}, 30*block), SizeUnknown, 0), ErrQuotaExceeded)
	if got := read(t, r, "old"); got != "keep" {
		t.Fatal("old destination changed:", got)
	}
	wantError(t, r.Create(ctx, "c", io.LimitReader(zeroReader{}, 30*block), SizeUnknown, 0), ErrQuotaExceeded)
	assertNoTemps(t, dir)
	if _, err := r.Lstat(ctx, "c"); !errors.Is(err, ErrNotFound) {
		t.Fatal("crossing write published:", err)
	}
	// After the failures the counters are back: a fitting write succeeds.
	must(t, r.Create(ctx, "d", io.LimitReader(zeroReader{}, 10*block), SizeUnknown, 0))
	usage, err := r.DiskUsage(ctx)
	must(t, err)
	if usage > r.cfg.QuotaBytes {
		t.Fatal(usage)
	}
	// SizeUnknown never disables the quota: an endless source stops at it.
	wantError(t, r.Create(ctx, "endless", zeroReader{}, SizeUnknown, 0), ErrQuotaExceeded)
	assertNoTemps(t, dir)
}

// SPEC-0003 AC-07: on an unreconciled root allocations match ErrUsageUnknown
// (and ErrBusy and the scan's cause); reads and deletes work; UsageState
// reports unknown until DiskUsage succeeds.
// AC: SPEC-0003 AC-07
func TestDegradedSentinel(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("inside"), 0600))
	}
	r, err := New(context.Background(), dir, Config{QuotaBytes: 1 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}, Limits: Limits{WalkEntries: 2}})
	must(t, err)
	defer func() { must(t, r.Close(context.Background())) }()
	ctx := context.Background()
	known, _, at := r.UsageState()
	if known || !at.IsZero() {
		t.Fatal("degraded root reports known usage")
	}
	for name, err := range map[string]error{
		"create":       r.Create(ctx, "n", strings.NewReader("x"), 1, 0),
		"unknown-size": r.Create(ctx, "u", strings.NewReader("x"), SizeUnknown, 0),
		"mkdir":        r.Mkdir(ctx, "d", 0),
		"replace":      r.WriteFile(ctx, "a", strings.NewReader("x"), 1, 0),
	} {
		for _, target := range []error{ErrUsageUnknown, ErrBusy, ErrLimitExceeded} {
			if !errors.Is(err, target) {
				t.Errorf("%s: %v does not match %v", name, err, target)
			}
		}
	}
	if got := read(t, r, "a"); got != "inside" {
		t.Fatal(got)
	}
	_, err = r.Lstat(ctx, "a")
	must(t, err)
	must(t, r.Rename(ctx, "a", "a2"))
	must(t, r.Remove(ctx, "b"))
	must(t, r.Remove(ctx, "c"))
	_, err = r.DiskUsage(ctx)
	must(t, err)
	known, used, at := r.UsageState()
	if !known || used <= 0 || at.IsZero() {
		t.Fatalf("after reconciliation: %v %d %v", known, used, at)
	}
	must(t, r.Create(ctx, "n", strings.NewReader("x"), 1, 0))
	must(t, r.Create(ctx, "u", strings.NewReader("xyz"), SizeUnknown, 0))
}

// The degraded error renders no host path and keeps its sentinels through
// failure().
func TestDegradedErrorIsSanitized(t *testing.T) {
	err := failure("write", "x", degraded(&os.PathError{Op: "open", Path: "/srv/host/secret", Err: unix.ELOOP}))
	if strings.Contains(err.Error(), "/srv") || !errors.Is(err, ErrUsageUnknown) || !errors.Is(err, ErrBusy) || !errors.Is(err, ErrSymlinkRefused) {
		t.Fatalf("%v", err)
	}
}

type modeReader struct {
	io.Reader
	mode iofs.FileMode
}

func (m modeReader) PublishMode() (iofs.FileMode, bool) { return m.mode, m.mode != 0 }

// fs.PublishModer: the source's mode at publication replaces the call's.
func TestPublishModer(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Create(ctx, "a", modeReader{Reader: strings.NewReader("x"), mode: 0600}, 1, 0644))
	must(t, r.Create(ctx, "b", modeReader{Reader: strings.NewReader("x")}, 1, 0640))
	for name, want := range map[string]iofs.FileMode{"a": 0600, "b": 0640} {
		st, err := os.Stat(filepath.Join(dir, name))
		must(t, err)
		if st.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v", name, st.Mode().Perm(), want)
		}
	}
}
