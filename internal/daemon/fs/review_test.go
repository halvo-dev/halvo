//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

type heldReader struct {
	started, unblock       chan struct{}
	startOnce, releaseOnce sync.Once
	source                 io.Reader
}

func held(t *testing.T, data string) *heldReader {
	t.Helper()
	r := &heldReader{started: make(chan struct{}), unblock: make(chan struct{}), source: strings.NewReader(data)}
	t.Cleanup(r.release)
	return r
}
func (r *heldReader) release()                   { r.releaseOnce.Do(func() { close(r.unblock) }) }
func (r *heldReader) Read(p []byte) (int, error) { return r.ReadContext(context.Background(), p) }
func (r *heldReader) ReadContext(ctx context.Context, p []byte) (int, error) {
	r.startOnce.Do(func() { close(r.started) })
	select {
	case <-r.unblock:
		return r.source.Read(p)
	case <-ctx.Done():
		return 0, context.Cause(ctx)
	}
}
func awaitSource(t *testing.T, r *heldReader) {
	t.Helper()
	select {
	case <-r.started:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not reach its source after reserving")
	}
}

func TestSlowUploadDoesNotBlockAnotherRoot(t *testing.T) {
	a, _ := fixture(t, Config{})
	b, _ := fixture(t, Config{})
	source := held(t, "data")
	result := make(chan error, 1)
	go func() { result <- a.Create(context.Background(), "file", source, 4, 0600) }()
	awaitSource(t, source)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err := b.Stat(ctx, ".")
	must(t, err)
	must(t, b.Create(ctx, "other", strings.NewReader("ok"), 2, 0600))
	// Metadata on A also remains available while its upload is parked.
	_, err = a.Stat(ctx, ".")
	must(t, err)
	source.release()
	must(t, <-result)
}

func TestReservationIsBeforeReadingAndAcrossRootHandles(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 10})
	_, block, err := space(int(r.dir.Fd()))
	must(t, err)
	// Derive a portable quota before any operation starts.
	r.cfg.QuotaBytes = 16 * block
	reads := 0
	counting := callbackReader{func([]byte) (int, error) { reads++; return 0, io.EOF }}
	wantError(t, r.Create(context.Background(), "too-big", counting, r.cfg.QuotaBytes, 0600), ErrQuotaExceeded)
	if reads != 0 {
		t.Fatal("read before quota admission")
	}
	second, err := New(context.Background(), dir, r.cfg)
	must(t, err)
	defer func() { must(t, second.Close(context.Background())) }()
	source := held(t, strings.Repeat("x", int(10*block)))
	result := make(chan error, 1)
	go func() { result <- r.Create(context.Background(), "first", source, 10*block, 0600) }()
	awaitSource(t, source)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	// The first upload is now definitely reserved, but has written no bytes.
	// Without in-flight counters both calls would incorrectly be admitted.
	wantError(t, second.Create(ctx, "second", counting, 10*block, 0600), ErrQuotaExceeded)
	wantError(t, r.Create(ctx, "third", counting, 10*block, 0600), ErrQuotaExceeded)
	if reads != 0 {
		t.Fatal("rejected reservation consumed its source")
	}
	source.release()
	must(t, <-result)
	usage, err := r.DiskUsage(context.Background())
	must(t, err)
	if usage > r.cfg.QuotaBytes {
		t.Fatal("quota oversubscribed", usage)
	}
}

func TestFilesystemReservationsAcrossDifferentRoots(t *testing.T) {
	a, _ := fixture(t, Config{})
	b, _ := fixture(t, Config{})
	if a.accounting != b.accounting {
		t.Fatal("test roots must share a filesystem")
	}
	fs := a.accounting
	_, block, err := space(int(a.dir.Fd()))
	must(t, err)
	fs.Lock()
	old := fs.space
	// A deterministic statfs boundary, independent of other host activity.
	fs.space = func(int) (int64, int64, error) { return 18 * block, block, nil }
	fs.Unlock()
	defer func() { fs.Lock(); fs.space = old; fs.Unlock() }()
	a.cfg.Options.MinFreeBytes = block
	b.cfg.Options.MinFreeBytes = block
	parked := held(t, strings.Repeat("a", int(10*block)-1))
	source := &firstByteThenHeld{parked: parked}
	result := make(chan error, 1)
	go func() { result <- a.Create(context.Background(), "first", source, 10*block, 0600) }()
	awaitSource(t, parked)
	wantError(t, b.Create(context.Background(), "second", strings.NewReader("x"), 10*block, 0600), ErrNoSpace)
	parked.release()
	must(t, <-result)
	must(t, b.Create(context.Background(), "after-release", strings.NewReader("x"), 1, 0600))
}

func TestIncrementalUsageAndExplicitReconciliation(t *testing.T) {
	r, dir := fixture(t, Config{Limits: Limits{WalkEntries: 2}})
	for _, name := range []string{"a", "b", "c"} {
		must(t, r.Create(context.Background(), name, strings.NewReader("x"), 1, 0600))
	}
	// Writes beyond the scan-entry cap prove admission does not walk the tree.
	_, err := r.DiskUsage(context.Background())
	wantError(t, err, ErrLimitExceeded)
	wantError(t, r.Create(context.Background(), "d", strings.NewReader("x"), 1, 0600), ErrLimitExceeded)
	must(t, r.Remove(context.Background(), "c"))
	_, err = r.DiskUsage(context.Background())
	must(t, err)
	must(t, r.Create(context.Background(), "d", strings.NewReader("x"), 1, 0600))
	if _, err := os.Stat(filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
}

func TestFailedAndPanickingWritersReleaseReservations(t *testing.T) {
	r, _ := fixture(t, Config{QuotaBytes: 64 << 10})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected source panic")
			}
		}()
		_ = r.Create(context.Background(), "panic", callbackReader{func([]byte) (int, error) { panic("source") }}, 40<<10, 0600)
	}()
	must(t, r.Create(context.Background(), "after", strings.NewReader("x"), 40<<10, 0600))
	r.accounting.Lock()
	active, reserved := r.usageState.active, r.usageState.reserved
	r.accounting.Unlock()
	if active != 0 || reserved != 0 {
		t.Fatal("leaked reservation", active, reserved)
	}
}

type pacedReader struct{ left int }

func (r *pacedReader) Read(p []byte) (int, error) { return r.ReadContext(context.Background(), p) }
func (r *pacedReader) ReadContext(ctx context.Context, p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	select {
	case <-time.After(750 * time.Millisecond):
	case <-ctx.Done():
		return 0, context.Cause(ctx)
	}
	p[0] = 'x'
	r.left--
	return 1, nil
}

func TestStreamUsesIdleTimeoutInsteadOfTotalDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := fixture(t, Config{Limits: Limits{Duration: time.Second}, IdleTimeout: 2 * time.Second})
		start := time.Now()
		must(t, r.Create(context.Background(), "long", &pacedReader{left: 4}, 4, 0600))
		if time.Since(start) <= r.cfg.Limits.Duration {
			t.Fatal("transfer did not exceed metadata budget")
		}
		if got := read(t, r, "long"); got != "xxxx" {
			t.Fatal(got)
		}
	})
}

func TestIdleUploadCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, dir := fixture(t, Config{IdleTimeout: time.Second})
		source := held(t, "")
		wantError(t, r.Create(context.Background(), "stalled", source, 1, 0600), context.DeadlineExceeded)
		entries, err := os.ReadDir(dir)
		must(t, err)
		if len(entries) != 0 {
			t.Fatal("partial file", entries)
		}
	})
}

func TestLargeReadOptionsAndIdleReader(t *testing.T) {
	r, dir := fixture(t, Config{Limits: Limits{ReadBytes: 16 << 30, Duration: time.Hour}})
	anchor, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { must(t, anchor.Close()) }()
	f, err := anchor.Create("large")
	must(t, err)
	must(t, f.Truncate(70<<20))
	must(t, f.Close())
	reader, err := r.Open(context.Background(), "large", 0)
	must(t, err)
	must(t, reader.Close())
	reader, err = r.Open(context.Background(), "large", math.MaxInt64)
	must(t, err)
	must(t, reader.Close())
	synctest.Test(t, func(t *testing.T) {
		ctx, progress, cancel := progressContext(context.Background(), time.Second)
		defer cancel()
		progress()
		<-time.After(2 * time.Second)
		if !errors.Is(streamError(ctx), context.DeadlineExceeded) {
			t.Fatal(streamError(ctx))
		}
	})
}

func TestRemoveAllUnlinksSpecialEntries(t *testing.T) {
	r, dir := fixture(t, Config{})
	outside := filepath.Join(t.TempDir(), "outside")
	must(t, os.WriteFile(outside, []byte("outside"), 0600))
	must(t, os.MkdirAll(filepath.Join(dir, "node_modules", ".bin"), 0700))
	must(t, os.Symlink(outside, filepath.Join(dir, "node_modules", ".bin", "cli")))
	must(t, os.Link(outside, filepath.Join(dir, "node_modules", "link")))
	must(t, unix.Mkfifo(filepath.Join(dir, "node_modules", "fifo"), 0600))
	must(t, r.RemoveAll(context.Background(), "node_modules"))
	if got, err := readFixtureFile(outside); err != nil || string(got) != "outside" {
		t.Fatal(string(got), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestDirectoryCursorAndUnaddressableEntries(t *testing.T) {
	r, dir := fixture(t, Config{Limits: Limits{WalkEntries: 1}})
	for _, name := range []string{"a", "b", "c"} {
		must(t, r.Create(context.Background(), name, strings.NewReader("x"), 1, 0600))
	}
	anchor, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { must(t, anchor.Close()) }()
	must(t, anchor.WriteFile("bad\\name", nil, 0600))
	cursor, err := r.OpenDir(context.Background(), ".")
	must(t, err)
	defer func() { must(t, cursor.Close()) }()
	seen := make(map[string]bool)
	for {
		entries, err := cursor.Next(context.Background(), 1)
		if errors.Is(err, io.EOF) {
			break
		}
		must(t, err)
		for _, e := range entries {
			if seen[e.Name] {
				t.Fatal("repeated cursor entry", e.Name)
			}
			seen[e.Name] = true
			if e.Name == "bad\\name" && e.Addressable {
				t.Fatal("invalid path reported addressable")
			}
		}
	}
	if len(seen) != 4 {
		t.Fatal(seen)
	}
	_, err = cursor.Next(context.Background(), 0)
	wantError(t, err, ErrLimitExceeded)
	must(t, cursor.Close())
	_, err = cursor.Next(context.Background(), 1)
	wantError(t, err, ErrClosed)
}

func TestTypedMetadataErrors(t *testing.T) {
	r, _ := fixture(t, Config{})
	must(t, r.Mkdir(context.Background(), "dir", 0700))
	must(t, r.Create(context.Background(), "dir/file", strings.NewReader("x"), 1, 0600))
	wantError(t, r.Remove(context.Background(), "dir"), ErrNotEmpty)
	wantError(t, r.Rename(context.Background(), "dir", "dir/child"), ErrInvalidArgument)
	wantError(t, failure("stat", "file", unix.EACCES), ErrPermission)
	wantError(t, failure("stat", "file", unix.EPERM), ErrPermission)
	_, err := New(context.Background(), t.TempDir(), Config{QuotaBytes: -1})
	wantError(t, err, ErrInvalidConfig)
}

func TestOverwriteSubtractsOnlyReconciledCharges(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 10})
	_, block, err := space(int(r.dir.Fd()))
	must(t, err)
	r.cfg.QuotaBytes = 16 * block
	must(t, r.Create(context.Background(), "large", strings.NewReader(strings.Repeat("x", int(10*block))), 10*block, 0600))
	must(t, r.Create(context.Background(), "replace", strings.NewReader("x"), 1, 0600))
	anchor, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { must(t, anchor.Close()) }()
	f, err := anchor.OpenFile("replace", os.O_WRONLY, 0600)
	must(t, err)
	must(t, f.Truncate(1<<20))
	must(t, f.Close())
	// External growth was never charged to the cache. Removing that old inode
	// must not subtract the unrelated large file's already-accounted bytes.
	must(t, r.WriteFile(context.Background(), "replace", strings.NewReader("x"), 1, 0600))
	wantError(t, r.Create(context.Background(), "overcommit", strings.NewReader("x"), 10*block, 0600), ErrQuotaExceeded)
}
