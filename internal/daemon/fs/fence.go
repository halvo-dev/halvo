//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"sync"

	"golang.org/x/sys/unix"
)

// ErrFenceMismatch refuses an absent, stale, copied or foreign owner without
// any filesystem effect. The daemon persists the fence ID before acquiring it.
var ErrFenceMismatch = errors.New("restore fence owner mismatch")

// FenceOwner is an opaque capability bound to one gate, fence ID, server and
// pinned root identity. Only AcquireFence creates a usable owner. Its read
// lock pins the capability for each trusted call; Release waits for those
// calls, so release cannot admit a public writer during a trusted write.
type FenceOwner struct {
	mu                  sync.RWMutex
	gate                *RepairGate
	id, rootKey, rootID string
	released            bool
	funding             *restoreFunding // bound once while mu is held exclusively
}

func (o *FenceOwner) FenceID() string {
	if o == nil {
		return ""
	}
	return o.id
}

// Release is the only release of a restore fence, and is idempotent. The
// caller must first durably complete quota restoration or server deletion.
func (o *FenceOwner) Release() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.released || o.gate == nil {
		return
	}
	g := o.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fence == o {
		g.exclusive, g.fenced, g.fence = false, false, nil
		g.signal()
	}
	o.released = true
}

// AcquireFence marks a pending fence before draining shared writers. New
// writers fail immediately, including while an earlier writer drains. On
// cancellation only this acquisition's pending fence is removed.
func (g *RepairGate) AcquireFence(ctx context.Context, fenceID string, root *Root) (*FenceOwner, error) {
	if root == nil || root.usageState == nil || !validPurgeName(fenceID) || len(fenceID) > 200 || root.usageState.repair != g {
		return nil, ErrFenceMismatch
	}
	_, done, err := root.enter(ctx)
	if err != nil {
		return nil, failure("fence", ".", err)
	}
	done()
	o := &FenceOwner{gate: g, id: fenceID, rootKey: root.key, rootID: root.cfg.RootID}
	g.mu.Lock()
	if g.fenced {
		g.mu.Unlock()
		return nil, ErrFenced
	}
	g.fenced, g.fence = true, o
	g.signal()
	for {
		if err = ctx.Err(); err != nil {
			g.fenced, g.fence = false, nil
			g.signal()
			g.mu.Unlock()
			return nil, err
		}
		if !g.exclusive && g.readers == 0 {
			g.exclusive = true
			g.mu.Unlock()
			// Close can race the drain. Never hand out a capability for a
			// closed anchor, even if its old descriptor number was reused.
			_, done, err = root.enter(ctx)
			if err != nil {
				o.Release()
				return nil, failure("fence", ".", err)
			}
			done()
			return o, nil
		}
		ch := g.changed
		g.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
		}
		g.mu.Lock()
	}
}

// holdOwner deliberately never calls RepairGate.Enter. Pointer equality with
// the current holder makes a copied/zero-value handle unusable as well.
func (r *Root) holdOwner(o *FenceOwner) (func(), error) {
	if r == nil || r.usageState == nil || o == nil {
		return func() {}, ErrFenceMismatch
	}
	o.mu.RLock()
	refuse := func() (func(), error) { o.mu.RUnlock(); return func() {}, ErrFenceMismatch }
	if !r.ownerMatches(o) {
		return refuse()
	}
	return o.mu.RUnlock, nil
}

// ownerMatches requires the caller to hold o.mu (shared or exclusive).
func (r *Root) ownerMatches(o *FenceOwner) bool {
	if o.released || o.gate == nil || o.rootKey != r.key || o.rootID != r.cfg.RootID || r.usageState.repair != o.gate {
		return false
	}
	g := o.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.fenced && g.exclusive && g.fence == o && g.fence.id == o.id
}

// ownerEnter additionally pins the metadata gate while inspecting the anchor.
func (r *Root) ownerEnter(ctx context.Context, o *FenceOwner) (context.Context, func(), error) {
	leave, err := r.holdOwner(o)
	if err != nil {
		return ctx, func() {}, err
	}
	ctx, done, err := r.enter(ctx)
	if err == nil {
		var st unix.Stat_t
		err = unix.Fstat(int(r.dir.Fd()), &st)
		if err == nil && identity(st) != o.rootKey {
			err = ErrFenceMismatch
		}
	}
	if err != nil {
		done()
		leave()
		return ctx, func() {}, err
	}
	return ctx, func() { done(); leave() }, nil
}
