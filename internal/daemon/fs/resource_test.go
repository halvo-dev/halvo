//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

func TestCommitmentsAdmissionAndHostWindows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	l := NewLedger()
	free := int64(100 * fakeBlock)
	fakeFree(t, l, dir, &free)
	var calls int
	l.SetCommitments(dir, func(context.Context) (int64, error) { calls++; return 70 * fakeBlock, nil })
	var wg sync.WaitGroup
	var mu sync.Mutex
	var admitted []*Reservation
	for range 16 {
		wg.Go(func() {
			r, err := l.Reserve(ctx, dir, 10*fakeBlock, 5*fakeBlock)
			if err == nil {
				mu.Lock()
				admitted = append(admitted, r)
				mu.Unlock()
			} else if !errors.Is(err, ErrNoSpace) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(admitted) != 4 || calls != 16 {
		t.Fatalf("admitted=%d calls=%d", len(admitted), calls)
	}
	for _, r := range admitted {
		r.Release()
	}
	l.SetCommitments(dir, func(context.Context) (int64, error) { return 0, errors.New("kernel read failed") })
	_, err := l.Reserve(ctx, dir, 1, 1)
	wantError(t, err, ErrNoSpace)
	for _, quota := range []int64{1 << 20, NoQuota} {
		p := NewQuotaPolicy(quota, true)
		r, err := New(ctx, dir, Config{Policy: p, HostReserveBytes: 90 * fakeBlock, Options: Options{Owner: testOwner(), MinFreeBytes: 1}, Ledger: l})
		must(t, err)
		must(t, r.Create(ctx, "fits", strings.NewReader("x"), 1, 0))
		must(t, r.Remove(ctx, "fits"))
		free = 91 * fakeBlock
		wantError(t, r.Create(ctx, "fails", strings.NewReader("x"), 1, 0), ErrNoSpace)
		free = 100 * fakeBlock
		must(t, r.Close(ctx))
	}
	a, b := l.account(deviceOf(t, dir), 11), l.account(deviceOf(t, dir), 12)
	if a == b || a == l.account(deviceOf(t, dir)) {
		t.Fatal("projects share an account")
	}
}

type windowSource struct {
	asks   chan struct{}
	chunks chan []byte
}

func (s *windowSource) Read(p []byte) (int, error) {
	s.asks <- struct{}{}
	b := <-s.chunks
	if b == nil {
		return 0, io.EOF
	}
	return copy(p, b), nil
}

func TestLivePolicyThreeWritersWithoutDrain(t *testing.T) {
	ctx := context.Background()
	p := NewQuotaPolicy(NoQuota, true)
	r, dir := fixture(t, Config{Policy: p, ReservationChunkBytes: 4096})
	other, err := New(ctx, dir, r.cfg)
	must(t, err)
	defer func() { must(t, other.Close(ctx)) }()
	var sources []*windowSource
	results := make(chan error, 3)
	for i := range 3 {
		s := &windowSource{make(chan struct{}), make(chan []byte)}
		sources = append(sources, s)
		root := r
		if i == 1 {
			root = other
		}
		go func() { results <- root.Create(ctx, strings.Repeat("f", i+1), s, SizeUnknown, 0) }()
		<-s.asks
		s.chunks <- make([]byte, 4096)
		<-s.asks
	}
	p.Set(4096, true)
	if other.QuotaBytes() != 4096 {
		t.Fatal("second handle missed policy")
	}
	for _, s := range sources {
		s.chunks <- []byte("x")
	}
	for range 3 {
		wantError(t, <-results, ErrQuotaExceeded)
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("failed streams published", entries)
	}
	p.Set(NoQuota, false)
	wantError(t, r.Create(ctx, "invalid", strings.NewReader("x"), 1, 0), ErrInvalidConfig)
}

func TestRepairGateWaitsForWritersAndLeavesReadsAvailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		gate := NewRepairGate()
		r, _ := fixture(t, Config{Gate: gate})
		must(t, r.Create(ctx, "read", strings.NewReader("ok"), 2, 0))
		leave, err := gate.Enter(ctx, time.Second)
		must(t, err)
		acquired := make(chan func(), 1)
		go func() {
			release, e := gate.Acquire(ctx)
			if e != nil {
				t.Error(e)
			}
			acquired <- release
		}()
		synctest.Wait()
		select {
		case <-acquired:
			t.Fatal("repair passed active writer")
		default:
		}
		leave()
		release := <-acquired
		if read(t, r, "read") != "ok" {
			t.Fatal("read blocked")
		}
		writes := make(chan error, 1)
		go func() { writes <- r.Mkdir(ctx, "blocked", 0755) }()
		synctest.Wait()
		select {
		case err := <-writes:
			_ = err
			t.Fatal("write passed repair")
		default:
		}
		synctest.Sleep(10 * time.Second)
		wantError(t, <-writes, ErrBusy)
		release()
		must(t, r.Mkdir(ctx, "after", 0755))
	})
}

func TestRepairGateZeroWait(t *testing.T) {
	g := NewRepairGate()
	leave, err := g.Enter(context.Background(), 0)
	must(t, err)
	leave()
	release, err := g.Acquire(context.Background())
	must(t, err)
	_, err = g.Enter(context.Background(), 0)
	wantError(t, err, ErrBusy)
	release()
}

func TestPolicyShrinkWhileAwaitingEOF(t *testing.T) {
	p := NewQuotaPolicy(NoQuota, true)
	r, dir := fixture(t, Config{Policy: p, ReservationChunkBytes: 4096})
	s := &windowSource{make(chan struct{}), make(chan []byte)}
	done := make(chan error, 1)
	go func() { done <- r.Create(context.Background(), "file", s, SizeUnknown, 0) }()
	<-s.asks
	s.chunks <- []byte("content")
	<-s.asks
	p.Set(4096, true)
	s.chunks <- nil
	wantError(t, <-done, ErrQuotaExceeded)
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("shrink published a temporary file")
	}
}

func TestEDQUOTPreservesDestinationAndRemovesTemp(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Create(ctx, "old", strings.NewReader("old"), 3, 0))
	before := writeContent
	writeContent = func(*os.File, []byte) (int, error) { return 0, unix.EDQUOT }
	defer func() { writeContent = before }()
	wantError(t, r.WriteFile(ctx, "old", strings.NewReader("new"), 3, 0), ErrQuotaExceeded)
	if read(t, r, "old") != "old" {
		t.Fatal("old destination changed")
	}
	es, e := os.ReadDir(dir)
	must(t, e)
	if len(es) != 1 || es[0].Name() != "old" {
		t.Fatal(es)
	}
}

func TestCopyTreeMetadataLinksAndBudget(t *testing.T) {
	ctx := context.Background()
	src, srcDir := fixture(t, Config{})
	dst, dstDir := copyFixture(t, Config{})
	must(t, os.Mkdir(filepath.Join(srcDir, "dir"), 0750))
	must(t, os.WriteFile(filepath.Join(srcDir, "dir/file"), []byte("payload"), 0600))
	must(t, os.Link(filepath.Join(srcDir, "dir/file"), filepath.Join(srcDir, "hard")))
	targets := []string{"/outside/host-file", "dir/file", "../outside", "missing", "dir"}
	for i, target := range targets {
		must(t, os.Symlink(target, filepath.Join(srcDir, strings.Repeat("l", i+1))))
	}
	must(t, unix.Mkfifo(filepath.Join(srcDir, "fifo"), 0600))
	must(t, os.Chmod(filepath.Join(srcDir, "dir/file"), os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0640))
	stamp := time.Unix(1700000000, 123456789)
	must(t, os.Chtimes(filepath.Join(srcDir, "dir/file"), stamp, stamp))
	stats, err := CopyTree(ctx, src, dst, CopyOptions{})
	must(t, err)
	if stats.Files != 1 || stats.Hardlinks != 1 || stats.Dirs != 1 || stats.Symlinks != 5 || stats.Skipped != 1 || stats.Bytes != 7 {
		t.Fatal(stats)
	}
	for i, target := range targets {
		actual, e := os.Readlink(filepath.Join(dstDir, strings.Repeat("l", i+1)))
		must(t, e)
		if actual != target {
			t.Fatal(actual)
		}
	}
	_, err = dst.Open(ctx, "lllll/file", 0)
	wantError(t, err, ErrSymlinkRefused)
	var a, b, original unix.Stat_t
	must(t, unix.Lstat(filepath.Join(dstDir, "dir/file"), &a))
	must(t, unix.Lstat(filepath.Join(dstDir, "hard"), &b))
	must(t, unix.Lstat(filepath.Join(srcDir, "dir/file"), &original))
	// Numeric owners are kept, except that root (as when this runs under
	// halvo_root) becomes the destination's container owner.
	wantUID, wantGID := int(original.Uid), int(original.Gid)
	if wantUID == 0 {
		wantUID = testOwner().UID
	}
	if wantGID == 0 {
		wantGID = testOwner().GID
	}
	if a.Ino != b.Ino || a.Mode&07777 != 0640 || int(a.Uid) != wantUID || int(a.Gid) != wantGID || !modificationTime(a).Equal(stamp) {
		t.Fatalf("metadata %+v %+v", a, original)
	}
	_, err = CopyTree(ctx, src, dst, CopyOptions{})
	wantError(t, err, ErrNotEmpty)
	limited, _ := copyFixture(t, Config{})
	_, err = CopyTree(ctx, src, limited, CopyOptions{Budget: ScanBudget{MaxEntries: 1}})
	wantError(t, err, ErrLimitExceeded)
}

func TestCopyTree25000EntriesAndScanBudget(t *testing.T) {
	ctx := context.Background()
	src, _ := fixture(t, Config{Limits: Limits{WalkEntries: 10}, ScanBudget: ScanBudget{MaxEntries: 26000}})
	for i := range 25000 {
		f, e := src.root.Create(fmtEntry(i))
		must(t, e)
		must(t, f.Close())
	}
	_, err := src.DiskUsage(ctx)
	must(t, err)
	dst, _ := copyFixture(t, Config{QuotaBytes: 256 << 20})
	stats, err := CopyTree(ctx, src, dst, CopyOptions{Budget: ScanBudget{MaxEntries: 26000, MaxDuration: 30 * time.Minute}})
	must(t, err)
	if stats.Files != 25000 {
		t.Fatal(stats)
	}
}

func fmtEntry(i int) string { return "entry-" + strconv.Itoa(i) }

func TestPhysicalAllocationBeyondDeclaredContent(t *testing.T) {
	for _, quota := range []int64{16 * fakeBlock, 64 * fakeBlock} {
		t.Run(strconv.FormatInt(quota, 10), func(t *testing.T) {
			r, dir := fixture(t, Config{QuotaBytes: quota})
			ctx := context.Background()
			must(t, r.Create(ctx, "file", strings.NewReader("old"), 3, 0))
			old := statContent
			statContent = func(fd int, st *unix.Stat_t) error {
				err := unix.Fstat(fd, st)
				if err == nil {
					st.Blocks = 32 * fakeBlock / 512
				}
				return err
			}
			defer func() { statContent = old }()
			err := r.WriteFile(ctx, "file", strings.NewReader("new"), 3, 0)
			if quota == 16*fakeBlock {
				wantError(t, err, ErrQuotaExceeded)
				if read(t, r, "file") != "old" {
					t.Fatal("allocation failure replaced destination")
				}
			} else {
				must(t, err)
				_, used, _ := r.UsageState()
				if used != 32*fakeBlock || read(t, r, "file") != "new" {
					t.Fatal("physical blocks not charged", used)
				}
			}
			entries, e := os.ReadDir(dir)
			must(t, e)
			if len(entries) != 1 {
				t.Fatal("temporary file survived", entries)
			}
		})
	}
}

func TestCopyTreeTimeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src, _ := fixture(t, Config{})
		dst, _ := copyFixture(t, Config{})
		must(t, src.root.WriteFile("one", []byte("one"), 0600))
		must(t, src.root.WriteFile("two", []byte("two"), 0600))
		previous := statContent
		statContent = func(fd int, st *unix.Stat_t) error { synctest.Sleep(2 * time.Second); return unix.Fstat(fd, st) }
		defer func() { statContent = previous }()
		_, err := CopyTree(context.Background(), src, dst, CopyOptions{Budget: ScanBudget{MaxDuration: time.Second}})
		wantError(t, err, context.DeadlineExceeded)
	})
}

func copyFixture(t testing.TB, cfg Config) (*Root, string) {
	t.Helper()
	root, dir := fixture(t, cfg)
	must(t, root.root.Chmod(".", 0700))
	return root, dir
}

func TestCopyTreeRequiresPrivateDestination(t *testing.T) {
	src, _ := fixture(t, Config{})
	dst, _ := fixture(t, Config{})
	must(t, dst.root.Chmod(".", 0755))
	_, err := CopyTree(context.Background(), src, dst, CopyOptions{})
	wantError(t, err, ErrInvalidConfig)
}

func TestCopyTimeBeyondNanosecondEpochRange(t *testing.T) {
	var st unix.Stat_t
	st.Mtim.Sec = time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	st.Mtim.Nsec = 123456789
	for _, stamp := range copyTimes(st) {
		if stamp.Sec != st.Mtim.Sec || stamp.Nsec != st.Mtim.Nsec {
			t.Fatal("mtime overflow", stamp)
		}
	}
}

// Minor 7 of the TASK-0031 review: the hardlink map has its own bound (S-07),
// and single-link files never enter it.
func TestCopyTreeHardlinkMapBounded(t *testing.T) {
	ctx := context.Background()
	src, srcDir := fixture(t, Config{})
	for _, name := range []string{"a", "b"} {
		must(t, os.WriteFile(filepath.Join(srcDir, name), []byte(name), 0600))
		must(t, os.Link(filepath.Join(srcDir, name), filepath.Join(srcDir, name+"-link")))
	}
	for i := range 5 {
		must(t, os.WriteFile(filepath.Join(srcDir, "single"+strconv.Itoa(i)), []byte("s"), 0600))
	}
	previous := copyLinkEntries
	copyLinkEntries = 2
	defer func() { copyLinkEntries = previous }()
	dst, _ := copyFixture(t, Config{})
	stats, err := CopyTree(ctx, src, dst, CopyOptions{})
	must(t, err)
	if stats.Hardlinks != 2 {
		t.Fatal(stats)
	}
	copyLinkEntries = 1
	limited, _ := copyFixture(t, Config{})
	_, err = CopyTree(ctx, src, limited, CopyOptions{})
	wantError(t, err, ErrLimitExceeded)
}

type failingReader struct{ release chan struct{} }

func (f failingReader) Read([]byte) (int, error) {
	<-f.release
	return 0, errors.New("client went away")
}

// Minor 8 of the TASK-0031 review: a failed write removes its own temporary
// file while a repair holds the RepairGate, instead of waiting 10 s, giving up
// with ErrBusy and invalidating the root's usage.
func TestWriteCleanupDuringRepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		gate := NewRepairGate()
		r, dir := fixture(t, Config{Gate: gate})
		source := failingReader{make(chan struct{})}
		writes := make(chan error, 1)
		go func() { writes <- r.Create(ctx, "upload", source, 4, 0) }()
		synctest.Wait()
		release, err := gate.Acquire(ctx)
		must(t, err)
		close(source.release)
		synctest.Wait()
		select {
		case err = <-writes:
		default:
			t.Fatal("cleanup waited for the repair")
		}
		if err == nil || errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		must(t, err)
		if len(entries) != 0 {
			t.Fatal("temporary file left behind", entries[0].Name())
		}
		release()
		must(t, r.Create(ctx, "after", strings.NewReader("ok"), 2, 0))
	})
}
