//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

const fakeBlock = 4096

func deviceOf(t testing.TB, dir string) uint64 {
	t.Helper()
	var st unix.Stat_t
	must(t, unix.Stat(dir, &st))
	return uint64(st.Dev) //nolint:gosec,unconvert,nolintlint // Dev differs per platform
}

// fakeFree replaces the statfs sample of dir's account in l.
func fakeFree(t testing.TB, l *Ledger, dir string, free *int64) {
	t.Helper()
	acct := l.account(deviceOf(t, dir))
	acct.Lock()
	acct.space = func(int) (int64, int64, error) {
		return *free, fakeBlock, nil
	}
	acct.Unlock()
}

// SPEC-0003 AC-08: parallel ledger reservations and root allocation windows
// on one filesystem admit exactly k of n.
// AC: SPEC-0003 AC-08
// AC: SPEC-0004 AC-07
func TestLedgerParallelAdmission(t *testing.T) {
	l := NewLedger()
	dir := t.TempDir()
	const minFree = 10 * fakeBlock
	free := int64(minFree + 5*2*fakeBlock) // room for exactly five 2-block admissions
	fakeFree(t, l, dir, &free)
	r, err := New(context.Background(), dir, Config{QuotaBytes: 1 << 30, Options: Options{MinFreeBytes: minFree, Owner: testOwner()}, Ledger: l})
	must(t, err)
	defer func() { must(t, r.Close(context.Background())) }()

	const n = 16
	// outcome is nil for an admitted operation, the error otherwise.
	outcomes := make(chan error, n)
	var resv []*Reservation
	var writers []*heldReader
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		if i%2 == 0 {
			go func() {
				res, err := l.Reserve(context.Background(), dir, minFree, 2*fakeBlock)
				if err == nil {
					mu.Lock()
					resv = append(resv, res)
					mu.Unlock()
				}
				outcomes <- err
			}()
			continue
		}
		// A root write holds its 2-block metadata reservation while its
		// source has not delivered a byte.
		source := held(t, "")
		writers = append(writers, source)
		done := make(chan error, 1)
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			done <- r.Create(context.Background(), name, source, 0, 0)
		}(strings.Repeat("f", i+1))
		go func() {
			select {
			case <-source.started:
				outcomes <- nil
			case err := <-done:
				outcomes <- err
			}
		}()
	}
	admitted := 0
	for i := 0; i < n; i++ {
		switch err := <-outcomes; {
		case err == nil:
			admitted++
		case !errors.Is(err, ErrNoSpace):
			t.Fatalf("unexpected refusal: %v", err)
		}
	}
	if admitted != 5 {
		t.Fatalf("admitted %d of %d, want exactly 5", admitted, n)
	}
	for _, s := range writers {
		s.release()
	}
	wg.Wait()
	for _, res := range resv {
		res.Release()
	}
	// Everything released: the full capacity is available again.
	all, err := l.Reserve(context.Background(), dir, minFree, 10*fakeBlock)
	must(t, err)
	all.Release()
}

// SPEC-0003 AC-08: Resize admits only the growth (8 → 9 needs one free byte
// above the reserve), shrinking always succeeds, Release is idempotent.
// AC: SPEC-0003 AC-08
func TestLedgerResizeDelta(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	const minFree = 1000
	for _, c := range []struct {
		headroom int64
		ok       bool
	}{{1, true}, {0, false}} {
		l := NewLedger()
		free := minFree + 8 + c.headroom
		fakeFree(t, l, dir, &free)
		res, err := l.Reserve(ctx, dir, minFree, 8)
		must(t, err)
		err = res.Resize(ctx, 9)
		if (err == nil) != c.ok {
			t.Fatalf("headroom %d: Resize 8 → 9 err = %v", c.headroom, err)
		}
		if !c.ok {
			wantError(t, err, ErrNoSpace)
			if res.Bytes() != 8 {
				t.Fatal("failed growth changed the reservation")
			}
		}
		// Shrinking always succeeds, even with no free space at all.
		free = 0
		must(t, res.Resize(ctx, 2))
		must(t, res.Resize(ctx, 0))
		res.Release()
		res.Release()
		if err := res.Resize(ctx, 1); !errors.Is(err, ErrClosed) {
			t.Fatalf("resize after release: %v", err)
		}
		if acct := l.account(deviceOf(t, dir)); acct.reserved != 0 {
			t.Fatalf("reserved %d after release", acct.reserved)
		}
	}
	l := NewLedger()
	if _, err := l.Reserve(ctx, dir, -1, 1); !errors.Is(err, ErrInvalidArgument) {
		t.Fatal(err)
	}
	if _, err := l.Reserve(ctx, dir+"/missing", 0, 1); err == nil {
		t.Fatal("reserve on a missing directory")
	}
}

// SPEC-0003 AC-08: Restore after a low-disk restart leaves negative headroom;
// every Reserve, growth and root window then fails with ErrNoSpace until
// releases bring it back.
// AC: SPEC-0003 AC-08
func TestLedgerRestoreNegativeHeadroom(t *testing.T) {
	ctx := context.Background()
	l := NewLedger()
	dir := t.TempDir()
	const minFree = 16 * fakeBlock
	free := int64(minFree + 64*fakeBlock)
	fakeFree(t, l, dir, &free)
	r, err := New(ctx, dir, Config{QuotaBytes: 1 << 30, Options: Options{MinFreeBytes: minFree, Owner: testOwner()}, Ledger: l})
	must(t, err)
	defer func() { must(t, r.Close(context.Background())) }()
	small, err := l.Reserve(ctx, dir, minFree, fakeBlock)
	must(t, err)
	// The disk filled while the daemon was down: the restored commitments
	// exceed the free space.
	free = minFree + 10*fakeBlock
	restored := l.Restore(dir, 40*fakeBlock)
	if _, err := l.Reserve(ctx, dir, minFree, 1); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("reserve with negative headroom: %v", err)
	}
	if _, err := l.Reserve(ctx, dir, 0, 1); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("reserve without own reserve, negative headroom: %v", err)
	}
	wantError(t, small.Resize(ctx, 2*fakeBlock), ErrNoSpace)
	wantError(t, r.Create(ctx, "f", strings.NewReader("x"), 1, 0), ErrNoSpace)
	wantError(t, r.Mkdir(ctx, "d", 0), ErrNoSpace)
	must(t, small.Resize(ctx, 0)) // shrinking still works
	// Releases bring the headroom back.
	must(t, restored.Resize(ctx, 5*fakeBlock))
	must(t, r.Create(ctx, "f", strings.NewReader("x"), 1, 0))
	restored.Release()
	small.Release()
	res, err := l.Reserve(ctx, dir, minFree, 9*fakeBlock)
	must(t, err)
	res.Release()
}

// A Restore whose filesystem cannot be identified holds every filesystem of
// the ledger closed until it is released.
func TestLedgerRestoreUnknownFailsClosed(t *testing.T) {
	ctx := context.Background()
	l := NewLedger()
	dir := t.TempDir()
	unknown := l.Restore(dir+"/gone", 1<<20)
	if _, err := l.Reserve(ctx, dir, 0, 1); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("reserve with an unidentified restore: %v", err)
	}
	unknown.Release()
	unknown.Release()
	res, err := l.Reserve(ctx, dir, 0, 1)
	must(t, err)
	res.Release()
}

// SPEC-0003 AC-08: different devices use different accounts.
// AC: SPEC-0003 AC-08
// AC: SPEC-0004 AC-07
func TestLedgerAccountsPerDevice(t *testing.T) {
	ctx := context.Background()
	l := NewLedger()
	dir := t.TempDir()
	other := ""
	for _, candidate := range []string{"/dev", "/proc", "/sys", "/"} {
		var st unix.Stat_t
		if unix.Stat(candidate, &st) == nil && uint64(st.Dev) != deviceOf(t, dir) { //nolint:gosec,unconvert,nolintlint // Dev differs per platform
			other = candidate
			break
		}
	}
	if other == "" {
		t.Fatal("no second filesystem found")
	}
	freeA, freeB := int64(10*fakeBlock), int64(10*fakeBlock)
	fakeFree(t, l, dir, &freeA)
	fakeFree(t, l, other, &freeB)
	a, err := l.Reserve(ctx, dir, 0, 10*fakeBlock)
	must(t, err)
	defer a.Release()
	if _, err := l.Reserve(ctx, dir, 0, 1); !errors.Is(err, ErrNoSpace) {
		t.Fatal("first filesystem not full")
	}
	b, err := l.Reserve(ctx, other, 0, 10*fakeBlock)
	must(t, err)
	b.Release()
	if len(l.byDevice) != 2 {
		t.Fatalf("%d accounts, want 2", len(l.byDevice))
	}
}
