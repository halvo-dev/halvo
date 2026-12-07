//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

const NoQuota int64 = -1

type quotaValue struct {
	bytes int64
	host  bool
}

// QuotaPolicy publishes the quota and account selection as one atomic value.
// Invalid values fail the next allocation closed; Set never waits for uploads.
type QuotaPolicy struct{ value atomic.Pointer[quotaValue] }

func NewQuotaPolicy(quotaBytes int64, hostAccount bool) *QuotaPolicy {
	p := new(QuotaPolicy)
	p.Set(quotaBytes, hostAccount)
	return p
}
func (p *QuotaPolicy) Set(quotaBytes int64, hostAccount bool) {
	p.value.Store(&quotaValue{quotaBytes, hostAccount})
}
func (p *QuotaPolicy) Get() (int64, bool) {
	v := p.value.Load()
	if v == nil {
		return 0, false
	}
	return v.bytes, v.host
}

type ScanBudget struct {
	MaxEntries  int64
	MaxDuration time.Duration
}

func (r *Root) scanEntries() int64 {
	if r.cfg.ScanBudget.MaxEntries > 0 {
		return r.cfg.ScanBudget.MaxEntries
	}
	return int64(r.cfg.Limits.WalkEntries)
}
func (r *Root) scanDuration() time.Duration {
	if r.cfg.ScanBudget.MaxDuration > 0 {
		return r.cfg.ScanBudget.MaxDuration
	}
	return r.cfg.Limits.Duration
}

func validPolicy(bytes int64, host bool) bool { return bytes > 0 || (bytes == NoQuota && host) }
func (r *Root) policy() (int64, bool) {
	if r.usageState != nil && r.usageState.policy != nil {
		return r.usageState.policy.Get()
	}
	return r.cfg.QuotaBytes, r.cfg.HostAccount
}

// RepairGate is a cancellation-aware, writer-preferring RW gate. Zero values
// are usable. Its exclusive side is for trusted repair only; reads omit it.
type RepairGate struct {
	mu               sync.Mutex
	changed          chan struct{}
	readers, waiting int
	exclusive        bool
	fenced           bool // pending or held restore fence; guarded by mu
	fence            *FenceOwner
}

func NewRepairGate() *RepairGate { return new(RepairGate) }
func (g *RepairGate) signal() {
	if g.changed != nil {
		close(g.changed)
	}
	g.changed = make(chan struct{})
}

func (g *RepairGate) Enter(ctx context.Context, wait time.Duration) (func(), error) {
	if wait < 0 {
		return nil, ErrInvalidArgument
	}
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	if wait > 0 {
		cancel()
		ctx, cancel = context.WithTimeout(parent, wait)
	}
	defer cancel()
	for {
		g.mu.Lock()
		if g.fenced {
			g.mu.Unlock()
			return nil, ErrFenced
		}
		if err := ctx.Err(); err != nil {
			g.mu.Unlock()
			if err == context.DeadlineExceeded {
				return nil, ErrBusy
			}
			return nil, err
		}
		if !g.exclusive && g.waiting == 0 {
			g.readers++
			g.mu.Unlock()
			return sync.OnceFunc(func() { g.mu.Lock(); g.readers--; g.signal(); g.mu.Unlock() }), nil
		}
		if wait == 0 {
			g.mu.Unlock()
			return nil, ErrBusy
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		ch := g.changed
		g.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				return nil, ErrBusy
			}
			return nil, ctx.Err()
		}
	}
}

func (g *RepairGate) Acquire(ctx context.Context) (func(), error) {
	g.mu.Lock()
	g.waiting++
	g.signal()
	g.mu.Unlock()
	defer func() { g.mu.Lock(); g.waiting--; g.signal(); g.mu.Unlock() }()
	for {
		g.mu.Lock()
		if err := ctx.Err(); err != nil {
			g.mu.Unlock()
			return nil, err
		}
		if !g.exclusive && !g.fenced && g.readers == 0 {
			g.exclusive = true
			g.mu.Unlock()
			return sync.OnceFunc(func() { g.mu.Lock(); g.exclusive = false; g.signal(); g.mu.Unlock() }), nil
		}
		ch := g.changed
		g.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (r *Root) enterRepair(ctx context.Context) (func(), error) {
	if r.usageState.repair == nil {
		return func() {}, nil
	}
	return r.usageState.repair.Enter(ctx, 10*time.Second)
}

func (r *Root) enterWrite(ctx context.Context) (context.Context, func(), error) {
	leave, err := r.enterRepair(ctx)
	if err != nil {
		return ctx, func() {}, err
	}
	ctx, done, err := r.enter(ctx)
	return ctx, sync.OnceFunc(func() { done(); leave() }), err
}

func (r *Root) writeFailure(op, name string, err error) error {
	return r.writeFailureSized(op, name, err, 0)
}

// writeFailureSized classifies ENOSPC of a write of attempt bytes (D86).
func (r *Root) writeFailureSized(op, name string, err error, attempt int64) error {
	if (errors.Is(err, unix.ENOSPC) || errors.Is(err, ErrNoSpace)) && r.projectQuotaHit(attempt) {
		err = ErrQuotaExceeded
	}
	return failure(op, name, err)
}

func (t *reservation) checkPolicy() error {
	r := t.root
	r.accounting.Lock()
	defer r.accounting.Unlock()
	q, host := r.policy()
	if !validPolicy(q, host) {
		return ErrInvalidConfig
	}
	if q != NoQuota && (r.usageState.usage > q || r.usageState.reserved > q-r.usageState.usage) {
		return ErrQuotaExceeded
	}
	return nil
}
