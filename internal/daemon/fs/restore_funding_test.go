//go:build linux || darwin

package fs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func restoreFundingFixture(t *testing.T, baseFree, reserve, funded int64) (*Root, string, *FenceOwner, *Reservation) {
	t.Helper()
	parent := t.TempDir()
	dir := filepath.Join(parent, "data")
	must(t, os.Mkdir(dir, 0700))
	l := NewLedger()
	g := NewRepairGate()
	r, _ := recoveryFixture(t, dir, newManifest(), Config{Ledger: l, Gate: g, HostAccount: true, HostReserveBytes: reserve, QuotaBytes: 128 << 20, ReservationChunkBytes: 8 << 20})
	materializingFree(t, l, parent, baseFree)
	f, err := l.Reserve(context.Background(), parent, reserve, funded)
	must(t, err)
	t.Cleanup(f.Release)
	o, err := g.AcquireFence(context.Background(), "funded-restore", r)
	must(t, err)
	t.Cleanup(o.Release)
	return r, dir, o, f
}

func TestRestoreFundingNearReserveIncludesMetadataAndPublication(t *testing.T) {
	const size = 16 << 20
	const reserve = 4 << 20
	const slack = 256 << 10
	for _, funded := range []bool{false, true} {
		t.Run(map[bool]string{false: "unfunded", true: "funded"}[funded], func(t *testing.T) {
			r, dir, o, f := restoreFundingFixture(t, reserve+size+slack, reserve, size+slack)
			ctx := context.Background()
			initial := f.Bytes()
			last := initial
			var journal RestoreFundingProgress
			if funded {
				must(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f, Progress: func(p RestoreFundingProgress) error {
					if p.HeldBytes > last {
						t.Error("volatile funding grew", last, p)
					}
					last = p.HeldBytes
					// This is the value the daemon writes durably before any shrink;
					// it deliberately never journals min(durable, held).
					journal = p
					return nil
				}}))
			}
			s, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{MaxTotalBytes: size})
			if !funded {
				wantError(t, err, ErrNoSpace)
				if f.Bytes() != initial {
					t.Fatal("public admission consumed private funding")
				}
				return
			}
			must(t, err)
			if f.Bytes() >= initial {
				t.Fatal("staging metadata did not draw from funding")
			}
			must(t, s.CreateFile(ctx, "file", bytes.NewReader(make([]byte, size)), size, 0600))
			_, err = r.VerifyTree(ctx, s.Record(), VerifyLimits{MaxTotalBytes: size})
			must(t, err)
			var c PublishCursor
			for {
				var done bool
				c, done, err = r.PublishTree(ctx, o, s.Record(), PublishReplace, c, Budget{Entries: 1})
				must(t, err)
				if done {
					break
				}
			}
			must(t, s.Discard(ctx))
			state, err := o.FundingProgress()
			must(t, err)
			if state.PayloadBytes != size || state.MetadataBytes == 0 || state.DurableRemainingBytes != initial-size-state.MetadataBytes || state.HeldBytes > state.DurableRemainingBytes || journal.DurableRemainingBytes != state.DurableRemainingBytes {
				t.Fatal(state, journal)
			}
			if got := len(readRestoreFixture(t, dir, "file")); got != size {
				t.Fatal(got)
			}
			f.Release()
			a := r.accounting
			a.Lock()
			left := a.reserved
			a.Unlock()
			if left != 0 {
				t.Fatal("ledger reservation leaked", left)
			}
		})
	}
}

func TestRestoreFundingPartialWindowsAndRollback(t *testing.T) {
	const mib = 1 << 20
	for _, test := range []struct {
		name                string
		free, size, funding int64
		want                error
	}{
		{"insufficient-full-window", 18 * mib, 16 * mib, 12 * mib, ErrNoSpace},
		{"non-aligned-partial", 4*mib + 6*mib + 256<<10, 6 * mib, 5*mib + 3, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, _, o, f := restoreFundingFixture(t, test.free, 4*mib, test.funding)
			ctx := context.Background()
			must(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f}))
			s, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{MaxTotalBytes: test.size})
			must(t, err)
			err = s.CreateFile(ctx, "file", bytes.NewReader(make([]byte, test.size)), test.size, 0600)
			if test.want != nil {
				wantError(t, err, test.want)
			} else {
				must(t, err)
				if f.Bytes() != 0 {
					t.Fatal("non-aligned funding left", f.Bytes())
				}
			}
			must(t, s.Discard(ctx))
			f.Release()
			a := r.accounting
			a.Lock()
			left := a.reserved
			a.Unlock()
			if left != 0 {
				t.Fatal("reserved after cleanup", left)
			}
		})
	}
	// Host free space falls after metadata admission. A fully funded content
	// window must still check the full amount, then refund its provisional debit.
	r, _, o, f := restoreFundingFixture(t, 32*mib, 4*mib, 16*mib+256<<10)
	ctx := context.Background()
	must(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f}))
	s, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{MaxTotalBytes: 16 * mib})
	must(t, err)
	a := r.accounting
	a.Lock()
	calls := 0
	a.space = func(int) (int64, int64, error) {
		calls++
		if calls == 1 {
			return 1 << 40, fakeBlock, nil
		}
		return 5 * mib, fakeBlock, nil
	}
	a.Unlock()
	beforeWindow := int64(-1)
	src := restoreReaderFunc(func(p []byte) (int, error) { beforeWindow = f.Bytes(); p[0] = 'x'; return 1, nil })
	wantError(t, s.CreateFile(ctx, "file", src, 16*mib, 0600), ErrNoSpace)
	if beforeWindow < 0 || f.Bytes() != beforeWindow {
		t.Fatal("refused funded window kept its debit", beforeWindow, f.Bytes())
	}
	must(t, s.Discard(ctx))
}

func TestRestoreFundingChecksMetadataReserveAndRefunds(t *testing.T) {
	const mib = 1 << 20
	r, _, o, f := restoreFundingFixture(t, 8*mib, 1*mib, 2*mib)
	// The funding's floor can be stricter than the root's floor.
	f.fs.Lock()
	f.minFree = 4 * mib
	f.fs.space = func(int) (int64, int64, error) { return 3 * mib, fakeBlock, nil }
	f.fs.Unlock()
	ctx := context.Background()
	must(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f}))
	before := f.Bytes()
	_, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{MaxTotalBytes: 1 * mib})
	wantError(t, err, ErrNoSpace)
	if f.Bytes() != before {
		t.Fatal("refused metadata debit was not refunded")
	}
	if len(names(t, r.cfg.RecoveryDir)) != 0 {
		t.Fatal("metadata refusal created a staging anchor")
	}
}

func TestAttackRestoreFundingRequiresCurrentOwner(t *testing.T) {
	const mib = 1 << 20
	r, _, o, f := restoreFundingFixture(t, 8*mib, 4*mib, 4*mib)
	_, _, foreign, _ := restoreFundingFixture(t, 8*mib, 4*mib, 4*mib)
	ctx := context.Background()
	initial := f.Bytes()
	cloned := &FenceOwner{gate: o.gate, id: o.id, rootKey: o.rootKey, rootID: o.rootID}
	for _, bad := range []*FenceOwner{nil, {}, foreign, cloned} {
		wantError(t, r.BindRestoreFunding(ctx, bad, RestoreFundingOptions{Reservation: f}), ErrFenceMismatch)
		_, err := bad.FundingProgress()
		if bad == foreign {
			wantError(t, err, ErrInvalidArgument)
		} else {
			wantError(t, err, ErrFenceMismatch)
		}
		if f.Bytes() != initial {
			t.Fatal("invalid owner changed funding")
		}
	}
	wantError(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f, DurableRemainingBytes: initial - 1}), ErrInvalidArgument)
	if f.Bytes() != initial {
		t.Fatal("invalid durable budget changed funding")
	}
	must(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f}))
	wantError(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f}), ErrBusy)
	o.Release()
	wantError(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f}), ErrFenceMismatch)
	_, err := o.FundingProgress()
	wantError(t, err, ErrFenceMismatch)
	readSource := false
	err = r.Create(ctx, "public", restoreReaderFunc(func([]byte) (int, error) { readSource = true; return 0, io.EOF }), 1, 0600)
	wantError(t, err, ErrNoSpace)
	if readSource || f.Bytes() != initial {
		t.Fatal("public writer inherited old owner's funding")
	}
	next, err := r.usageState.repair.AcquireFence(ctx, "next", r)
	must(t, err)
	defer next.Release()
	_, err = next.FundingProgress()
	wantError(t, err, ErrInvalidArgument)
	f.Release()
	wantError(t, r.BindRestoreFunding(ctx, next, RestoreFundingOptions{Reservation: f}), ErrClosed)
}

func TestRestoreFundingJournalKeepsUnwrittenWindows(t *testing.T) {
	const size = 16 << 20
	const checkpoint = 2 << 20
	const slack = 256 << 10
	r, _, o, f := restoreFundingFixture(t, 4<<20+size+slack, 4<<20, size+slack)
	ctx := context.Background()
	initial := f.Bytes()
	var journal RestoreFundingProgress
	must(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f, Progress: func(p RestoreFundingProgress) error {
		journal = p
		if p.PayloadBytes >= checkpoint {
			return context.Canceled
		}
		return nil
	}}))
	s, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{MaxTotalBytes: size})
	must(t, err)
	anchorProgress, err := o.FundingProgress()
	must(t, err)
	err = s.CreateFile(ctx, "file", bytes.NewReader(make([]byte, size)), size, 0600)
	wantError(t, err, context.Canceled)
	if journal.PayloadBytes != checkpoint || journal.DurableRemainingBytes != initial-checkpoint-anchorProgress.MetadataBytes || journal.DurableRemainingBytes <= journal.HeldBytes {
		t.Fatal("journal lost the unwritten portion of a window", journal)
	}
	if f.Bytes() != journal.HeldBytes {
		t.Fatal("live funding grew back to the journal remainder")
	}
	// Replaying the journal restores the durable amount, not the smaller
	// live balance whose unconsumed window disappeared with the old writer.
	restarted := NewLedger().Restore(r.cfg.RecoveryDir, journal.DurableRemainingBytes)
	if restarted.Bytes() != journal.DurableRemainingBytes {
		t.Fatal("restored the volatile amount")
	}
	restarted.Release()
	must(t, s.Discard(ctx))
}

func TestRestoreFundingCallbackRunsOutsideAccountLock(t *testing.T) {
	const mib = 1 << 20
	r, _, o, f := restoreFundingFixture(t, 8*mib, 4*mib, 2*mib)
	called := false
	must(t, r.BindRestoreFunding(context.Background(), o, RestoreFundingOptions{Reservation: f, Progress: func(RestoreFundingProgress) error {
		if !r.accounting.TryLock() {
			return errors.New("account lock held across journal callback")
		}
		r.accounting.Unlock()
		called = true
		return nil
	}}))
	s, err := r.OpenRestoreStaging(context.Background(), o, RestoreLimits{MaxTotalBytes: mib})
	must(t, err)
	must(t, s.CreateFile(context.Background(), "file", bytes.NewReader([]byte("x")), 1, 0600))
	if !called {
		t.Fatal("no checkpoint callback")
	}
	must(t, s.Discard(context.Background()))
}

func TestRestoreFundingPartialBalanceDoesNotDefineJournalBudget(t *testing.T) {
	const mib = 1 << 20
	const durable = 6*mib + 256<<10
	r, _, o, f := restoreFundingFixture(t, 4*mib+durable, 4*mib, 5*mib+3)
	ctx := context.Background()
	must(t, r.BindRestoreFunding(ctx, o, RestoreFundingOptions{Reservation: f, DurableRemainingBytes: durable}))
	s, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{MaxTotalBytes: 6 * mib})
	must(t, err)
	must(t, s.CreateFile(ctx, "file", bytes.NewReader(make([]byte, 6*mib)), 6*mib, 0600))
	state, err := o.FundingProgress()
	must(t, err)
	if state.HeldBytes != 0 || state.DurableRemainingBytes != durable-state.PayloadBytes-state.MetadataBytes || state.DurableRemainingBytes == 0 {
		t.Fatal("journal budget followed partial volatile funding", state)
	}
	must(t, s.Discard(ctx))
}

func TestRestoreFundingStaleCheckpointCannotGrowVolatileBalance(t *testing.T) {
	const mib = 1 << 20
	_, _, _, f := restoreFundingFixture(t, 8*mib, 4*mib, 2*mib)
	// A checkpoint computed a 1-MiB remainder, then another window took
	// most of the held balance before the shrink reaches the ledger mutex.
	stale := int64(mib)
	must(t, f.Resize(context.Background(), mib/2))
	must(t, shrinkRestoreFunding(context.Background(), f, stale))
	if f.Bytes() != mib/2 {
		t.Fatal("stale checkpoint grew volatile funding", f.Bytes())
	}
}

func TestAttackRestoreCannotInheritPausedCopyFunding(t *testing.T) {
	const mib = 1 << 20
	r, _, o, f := restoreFundingFixture(t, 4*mib+8*mib+256<<10, 4*mib, 8*mib)
	ctx := context.Background()
	s, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{MaxTotalBytes: 8 * mib})
	must(t, err)
	// Model a copy parked between its writer sections while the gate drains.
	r.accounting.Lock()
	r.copyFunding = f
	r.accounting.Unlock()
	t.Cleanup(func() { r.accounting.Lock(); r.copyFunding = nil; r.accounting.Unlock() })
	wantError(t, s.CreateFile(ctx, "file", bytes.NewReader(make([]byte, 8*mib)), 8*mib, 0600), ErrNoSpace)
	if f.Bytes() != 8*mib {
		t.Fatal("unbound restore stole the copy reservation")
	}
	must(t, s.Discard(ctx))
}
