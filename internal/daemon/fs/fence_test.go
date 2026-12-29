//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func restoreFixture(t testing.TB, lim RestoreLimits) (*Root, string, *FenceOwner, *RestoreStaging) {
	t.Helper()
	dir := t.TempDir()
	g := NewRepairGate()
	r, _ := recoveryFixture(t, dir, newManifest(), Config{Gate: g, QuotaBytes: 128 << 20, ScanBudget: ScanBudget{MaxEntries: 10_000_000}})
	o, err := g.AcquireFence(context.Background(), "rst-test", r)
	must(t, err)
	t.Cleanup(o.Release)
	s, err := r.OpenRestoreStaging(context.Background(), o, lim)
	must(t, err)
	return r, dir, o, s
}

// AC: SPEC-0006 AC-45
func TestRestoreFenceDrainsAndRefusesPublicWriters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		g := NewRepairGate()
		r, dir := fixture(t, Config{Gate: g})
		must(t, r.Create(ctx, "file", strings.NewReader("old"), 3, 0))
		leave, err := g.Enter(ctx, time.Second)
		must(t, err)
		owners := make(chan *FenceOwner, 1)
		go func() {
			o, e := g.AcquireFence(ctx, "restore-a", r)
			if e != nil {
				panic(e)
			}
			owners <- o
		}()
		synctest.Wait()
		select {
		case <-owners:
			t.Fatal("fence did not drain writer")
		default:
		}
		if _, err = g.Enter(ctx, time.Hour); !errors.Is(err, ErrFenced) {
			t.Fatal(err)
		}
		if read(t, r, "file") != "old" {
			t.Fatal("fence blocked reads")
		}
		leave()
		o := <-owners
		for name, call := range map[string]func() error{
			"create":     func() error { return r.Create(ctx, "new", strings.NewReader("x"), 1, 0) },
			"write":      func() error { return r.WriteFile(ctx, "file", strings.NewReader("x"), 1, 0) },
			"mkdir":      func() error { return r.Mkdir(ctx, "dir", 0) },
			"mkdir-all":  func() error { return r.MkdirAll(ctx, "a/b", 0) },
			"rename":     func() error { return r.Rename(ctx, "file", "new") },
			"remove":     func() error { return r.Remove(ctx, "file") },
			"remove-all": func() error { return r.RemoveAll(ctx, "file") },
			"chmod":      func() error { return r.Chmod(ctx, "file", 0777) },
			"chtimes":    func() error { return r.Chtimes(ctx, "file", time.Unix(1, 0), time.Unix(1, 0)) },
			"symlink":    func() error { return r.Symlink(ctx, "file", "link") },
			"staging":    func() error { _, e := r.CreateStaging(ctx, "extract"); return e },
			"dup-data":   func() error { _, e := r.DupDataDir(ctx); return e },
		} {
			if err := call(); !errors.Is(err, ErrFenced) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if got := strings.Join(names(t, dir), " "); got != "file" {
			t.Fatal(got)
		}
		o.Release()
		o.Release()
		must(t, r.WriteFile(ctx, "file", strings.NewReader("new"), 3, 0))
	})
}

func TestRestoreFenceCanceledDrainAndRepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewRepairGate()
		r, _ := fixture(t, Config{Gate: g})
		leave, err := g.Enter(context.Background(), 0)
		must(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() { _, e := g.AcquireFence(ctx, "canceled", r); result <- e }()
		synctest.Wait()
		cancel()
		wantError(t, <-result, context.Canceled)
		leave()
		leave, err = g.Enter(context.Background(), 0)
		must(t, err)
		leave()
		o, err := g.AcquireFence(context.Background(), "held", r)
		must(t, err)
		ctx, cancel = context.WithCancel(context.Background())
		go func() { _, e := g.Acquire(ctx); result <- e }()
		synctest.Wait()
		cancel()
		wantError(t, <-result, context.Canceled)
		o.Release()
	})
}

// AC: SPEC-0006 AC-60
func TestAttackRestoreOwnerNoEffect(t *testing.T) {
	r, dir, o, s := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	must(t, s.CreateFile(ctx, "safe", strings.NewReader("data"), 4, 0600))
	_, _, foreign, _ := restoreFixture(t, RestoreLimits{})
	old, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{})
	must(t, err)
	for label, owner := range map[string]*FenceOwner{"nil": nil, "zero": {}, "foreign": foreign} {
		t.Run(label, func(t *testing.T) {
			_, err := r.OpenRestoreStaging(ctx, owner, RestoreLimits{})
			wantError(t, err, ErrFenceMismatch)
			_, _, err = r.PublishTree(ctx, owner, s.Record(), PublishOverwrite, PublishCursor{}, Budget{})
			wantError(t, err, ErrFenceMismatch)
			_, _, err = r.PurgeFenced(ctx, owner, PurgeCursor{}, Budget{})
			wantError(t, err, ErrFenceMismatch)
			s.owner = owner
			wantError(t, s.Discard(ctx), ErrFenceMismatch)
			s.owner = o
			if len(names(t, dir)) != 0 || len(names(t, recoveryPath(dir, s.Record().Name))) != 1 {
				t.Fatal("mismatched owner changed data")
			}
		})
	}
	o.Release()
	next, err := r.usageState.repair.AcquireFence(ctx, "other-fence", r)
	must(t, err)
	defer next.Release()
	_, err = r.OpenRestoreStaging(ctx, o, RestoreLimits{})
	wantError(t, err, ErrFenceMismatch)
	wantError(t, old.Discard(ctx), ErrFenceMismatch)
	_, _, err = r.PublishTree(ctx, o, s.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	wantError(t, err, ErrFenceMismatch)
	_, _, err = r.PurgeFenced(ctx, o, PurgeCursor{}, Budget{})
	wantError(t, err, ErrFenceMismatch)
}

// AC: SPEC-0006 AC-60
func TestRestoreOwnerRootReplacementAndReleaseWaits(t *testing.T) {
	r, dir, o, _ := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	must(t, os.Rename(dir, dir+"-original"))
	t.Cleanup(func() { _ = os.Rename(dir+"-original", dir) })
	must(t, os.Mkdir(dir, 0700))
	t.Cleanup(func() { _ = os.Remove(dir) })
	other, err := New(ctx, dir, Config{QuotaBytes: 1 << 20, Options: Options{Owner: testOwner(), MinFreeBytes: 1}, Gate: r.usageState.repair})
	must(t, err)
	defer func() { _ = other.Close(ctx) }()
	_, err = other.OpenRestoreStaging(ctx, o, RestoreLimits{})
	wantError(t, err, ErrFenceMismatch)
	// A held capability pins release across a parked source read; unlike the
	// metadata gate it is not shared across tenants or held by ordinary reads.
	synctest.Test(t, func(t *testing.T) {
		_, _, streamOwner, streamStage := restoreFixture(t, RestoreLimits{})
		started := make(chan struct{})
		resume := make(chan struct{})
		written := make(chan error, 1)
		go func() {
			written <- streamStage.CreateFile(ctx, "stream", &fenceSource{started: started, resume: resume}, 1, 0600)
		}()
		<-started
		if streamOwner.mu.TryLock() {
			streamOwner.mu.Unlock()
			t.Fatal("trusted write did not pin the owner")
		}
		released := make(chan struct{})
		go func() { streamOwner.Release(); close(released) }()
		close(resume)
		must(t, <-written)
		<-released
	})
}

type fenceSource struct {
	started, resume chan struct{}
	read            bool
}

func (r *fenceSource) Read(p []byte) (int, error) {
	if r.read {
		return 0, io.EOF
	}
	r.read = true
	close(r.started)
	<-r.resume
	p[0] = 'x'
	return 1, nil
}
