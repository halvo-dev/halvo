//go:build linux || darwin

package fs

import (
	"context"
	"sync"
)

// RestoreFundingOptions attaches the daemon's existing admission reservation.
// Progress receives materialized payload/metadata after successful writes. It
// must journal DurableRemainingBytes, NEVER HeldBytes (Z1). It must not re-enter
// fs or funding APIs. Callbacks are serialized, outside accounting locks and
// the root metadata gate. A RestoreCheckpointError reports callback failure
// separately from completed filesystem effects.
type RestoreFundingOptions struct {
	Reservation *Reservation
	// DurableRemainingBytes is the remainder from the admission journal,
	// including any window no longer present in volatile funding. Zero uses
	// Reservation.Bytes and is appropriate only for a fresh full reservation.
	DurableRemainingBytes int64
	Progress              func(RestoreFundingProgress) error
}

// RestoreFundingProgress separates the durable journal remainder, which still
// includes unwritten windows, from the already-debited volatile funding. The
// metadata counter is the completed operations' bounded ledger allowance.
type RestoreFundingProgress struct {
	PayloadBytes, MetadataBytes      int64
	DurableRemainingBytes, HeldBytes int64
}

type restoreFunding struct {
	mu                        sync.Mutex
	checkpointMu              sync.Mutex // serializes callbacks, never acquired under the root gate
	reservation               *Reservation
	budget, payload, metadata int64
	progress                  func(RestoreFundingProgress) error
	dirty                     bool
}

// BindRestoreFunding is optional and requires the exact current FenceOwner.
// Call it once after durable admission and before OpenRestoreStaging; after a
// restart bind the reservation restored from the journal's durable remainder.
// Ownership of the reservation stays with the daemon. Rebinding is refused.
// Credits apply only on the same ledger account, exactly as CopyOptions.Funding.
func (r *Root) BindRestoreFunding(ctx context.Context, owner *FenceOwner, opts RestoreFundingOptions) error {
	if r == nil || r.usageState == nil || owner == nil {
		return ErrFenceMismatch
	}
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if !r.ownerMatches(owner) {
		return ErrFenceMismatch
	}
	_, done, err := r.enter(ctx)
	if err != nil {
		return failure("restore-funding", ".", err)
	}
	defer done()
	if owner.funding != nil {
		return ErrBusy
	}
	f := opts.Reservation
	if f == nil || f.unknown || f.fs == nil || f.ledger != r.accounting.ledger || f.fs.device != r.accounting.device {
		return ErrInvalidArgument
	}
	f.fs.Lock()
	defer f.fs.Unlock()
	if f.released {
		return ErrClosed
	}
	budget := opts.DurableRemainingBytes
	if budget == 0 {
		budget = f.bytes
	}
	if budget < 0 || budget < f.bytes {
		return ErrInvalidArgument
	}
	owner.funding = &restoreFunding{reservation: f, budget: budget, progress: opts.Progress}
	return nil
}

// FundingProgress snapshots the current owner's progress outside a callback.
// A stale/zero/copied capability is refused; an unbound owner is invalid input.
func (o *FenceOwner) FundingProgress() (RestoreFundingProgress, error) {
	if o == nil || o.gate == nil {
		return RestoreFundingProgress{}, ErrFenceMismatch
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	g := o.gate
	g.mu.Lock()
	valid := g.fenced && g.exclusive && g.fence == o
	g.mu.Unlock()
	if !valid {
		return RestoreFundingProgress{}, ErrFenceMismatch
	}
	if o.funding == nil {
		return RestoreFundingProgress{}, ErrInvalidArgument
	}
	f := o.funding
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshot(), nil
}

// snapshot requires f.mu. The ledger's volatile balance is never used to
// compute the durable remainder, including during a partially written window.
func (f *restoreFunding) snapshot() RestoreFundingProgress {
	remaining := f.budget - min(f.budget, f.payload)
	remaining -= min(remaining, f.metadata)
	return RestoreFundingProgress{PayloadBytes: f.payload, MetadataBytes: f.metadata, DurableRemainingBytes: remaining, HeldBytes: f.reservation.Bytes()}
}

// reserveRestore requires the caller's existing owner pin. No public write
// consults this binding; it cannot be smuggled in through a context value.
func (r *Root) reserveRestore(ctx context.Context, o *FenceOwner, disk, quota int64) (*reservation, error) {
	var funding *Reservation
	if o.funding != nil {
		funding = o.funding.reservation
	}
	token, err := r.reserveAmountsFunded(ctx, disk, quota, funding)
	if err == nil {
		token.restore = true
	}
	return token, err
}

func (o *FenceOwner) restoreMaterialized(payload, metadata int64) error {
	if o.funding == nil {
		return nil
	}
	f := o.funding
	f.mu.Lock()
	defer f.mu.Unlock()
	var err error
	f.payload, err = add(f.payload, payload)
	if err != nil {
		return err
	}
	f.metadata, err = add(f.metadata, metadata)
	if err != nil {
		return err
	}
	f.dirty = true
	return nil
}

// restoreCheckpoint requires an owner pin, but no metadata/accounting gate.
func (o *FenceOwner) restoreCheckpoint(ctx context.Context) error {
	if o.funding == nil {
		return nil
	}
	f := o.funding
	f.checkpointMu.Lock()
	defer f.checkpointMu.Unlock()
	f.mu.Lock()
	if !f.dirty {
		f.mu.Unlock()
		return nil
	}
	state := f.snapshot()
	f.dirty = false
	f.mu.Unlock()
	failed := func(err error) error {
		f.mu.Lock()
		f.dirty = true
		f.mu.Unlock()
		return &RestoreCheckpointError{cause: publicCause(err)}
	}
	if f.progress != nil {
		if err := f.progress(state); err != nil {
			return failed(err)
		}
	}
	// Z1: the journal callback runs first; the volatile reservation may only
	// shrink. It can already be below the durable value by an unwritten
	// window, and must never be grown back to that value.
	if err := shrinkRestoreFunding(ctx, f.reservation, state.DurableRemainingBytes); err != nil {
		return failed(err)
	}
	return nil
}

// Compare and shrink under the ledger mutex: a concurrent debit between a
// Bytes read and Resize must never turn this operation into a growth (Z1).
func shrinkRestoreFunding(ctx context.Context, f *Reservation, remaining int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.fs.Lock()
	defer f.fs.Unlock()
	if f.released {
		return ErrClosed
	}
	if remaining < f.bytes {
		f.fs.reserved -= f.bytes - remaining
		f.bytes = remaining
	}
	return nil
}
