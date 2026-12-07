package roots

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
)

// AC-30 (D47 (2)): Retire refuses new acquisitions with server_deleting,
// closes the sessions, waits for every holder (also of an entry retired
// by a generation change) and closes the root; held past the drain wait,
// the sessions are closed again and the roots force-closed.
// AC: SPEC-0005 AC-30
func TestRetireDrainsHolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		id := ids.New(ids.Server)
		f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: 1}
		var mu sync.Mutex
		closes := 0
		f.reg.cfg.CloseSessions = func(got string) {
			if got != id {
				t.Error("closed the sessions of another server")
			}
			mu.Lock()
			closes++
			mu.Unlock()
		}
		_, releaseOld, err := f.reg.Acquire(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		// A generation change retires the first entry; its holder stays.
		f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: 2}
		_, release, err := f.reg.Acquire(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- f.reg.Retire(ctx, id) }()
		synctest.Wait()
		if !f.reg.Retired(id) {
			t.Fatal("not retired")
		}
		if _, _, err = f.reg.Acquire(ctx, id); !errors.Is(err, ErrDeleting) {
			t.Fatal("acquisition after Retire", err)
		}
		select {
		case err = <-done:
			t.Fatal("Retire returned with holders", err)
		case <-time.After(50 * time.Millisecond):
		}
		release()
		select {
		case err = <-done:
			t.Fatal("Retire returned while the retired entry is held", err)
		case <-time.After(50 * time.Millisecond):
		}
		releaseOld()
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		if f.reg.Open(id) {
			t.Fatal("root still open")
		}
		mu.Lock()
		if closes != 1 {
			t.Fatal("sessions closed", closes)
		}
		mu.Unlock()
		// Idempotent; later acquisitions keep failing.
		if err = f.reg.Retire(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, _, err = f.reg.Acquire(ctx, id); !errors.Is(err, ErrDeleting) {
			t.Fatal(err)
		}
	})
}

func TestRetireForceClosesAfterDrainWait(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	id := ids.New(ids.Server)
	f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: 1}
	var mu sync.Mutex
	closes := 0
	f.reg.cfg.CloseSessions = func(string) { mu.Lock(); closes++; mu.Unlock() }
	f.reg.cfg.DrainWait = 20 * time.Millisecond
	root, release, err := f.reg.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err = f.reg.Retire(ctx, id); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if closes != 2 {
		t.Fatal("sessions not force-closed again", closes)
	}
	mu.Unlock()
	if _, err = root.Stat(ctx, "."); err == nil {
		t.Fatal("the held root was not force-closed")
	}
	release() // a late release after the forced close is harmless
}

// Codex review R2 (regression): an opener paused after fs.New when Retire
// runs never hands out a usable root; Retire acknowledges only after the
// opener finished, or fails and is retried.
func TestRetireWhileOpenPendingNeverPublishesARoot(t *testing.T) {
	f := newFixture(t)
	id := ids.New(ids.Server)
	f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: 1}
	f.reg.cfg.DrainWait = time.Millisecond
	opened, unblock := make(chan struct{}), make(chan struct{})
	f.reg.cfg.Open = func(ctx context.Context, path string, cfg fs.Config) (*fs.Root, error) {
		r, err := fs.New(ctx, path, cfg)
		close(opened)
		<-unblock
		return r, err
	}
	result := make(chan error, 1)
	go func() {
		r, release, err := f.reg.Acquire(context.Background(), id)
		if err == nil {
			_, err = r.Stat(context.Background(), ".")
			release()
			if err == nil {
				result <- errors.New("Acquire published a usable root AFTER Retire returned success")
				return
			}
		}
		result <- nil
	}()
	<-opened
	err := f.reg.Retire(context.Background(), id)
	close(unblock)
	probe := <-result
	if err == nil && probe != nil {
		t.Fatal(probe)
	}
}

// pausedLayout blocks Ensure (the D50 layout step of an opener) until
// released.
type pausedLayout struct {
	Layout
	entered, release chan struct{}
}

func (p pausedLayout) Ensure(ctx context.Context, id string) error {
	close(p.entered)
	<-p.release
	return p.Layout.Ensure(ctx, id)
}

// R2: an opener paused in layout preparation when Retire runs: Retire does
// not acknowledge while it is pending, and the opener never hands out a
// root.
func TestRetireWhileOpenerInLayout(t *testing.T) {
	f := newFixture(t)
	id := ids.New(ids.Server)
	f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: 1}
	f.reg.cfg.DrainWait = 10 * time.Millisecond
	p := pausedLayout{Layout: f.reg.cfg.Layout, entered: make(chan struct{}), release: make(chan struct{})}
	f.reg.cfg.Layout = p
	acquired := make(chan error, 1)
	go func() {
		_, release, err := f.reg.Acquire(context.Background(), id)
		if err == nil {
			release()
		}
		acquired <- err
	}()
	<-p.entered
	if err := f.reg.Retire(context.Background(), id); err == nil {
		t.Fatal("Retire acknowledged while an opener is pending")
	}
	close(p.release)
	if err := <-acquired; !errors.Is(err, ErrDeleting) {
		t.Fatal("the pending opener handed out a root", err)
	}
	if err := f.reg.Retire(context.Background(), id); err != nil {
		t.Fatal("Retire after the opener finished", err)
	}
	if f.reg.Open(id) {
		t.Fatal("root open after Retire")
	}
}
