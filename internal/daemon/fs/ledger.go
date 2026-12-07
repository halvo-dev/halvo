//go:build linux || darwin

package fs

import (
	"context"
	"fmt"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// Ledger is the node-wide disk reservation account (SPEC-0003 D5, S1). It
// keeps accounts per (device, project), sharing one mutex per device: in-flight
// reservations of every root and every Reservation on that filesystem, and the
// statfs sample taken inside that mutex. Every host-filesystem reservation of
// the daemon (container headroom, volume images, installer scratch, server
// roots) uses the same Ledger, so concurrent writers on one filesystem cannot
// together pass the free reserve.
//
// A Ledger holds only transient admission state; after a restart the daemon
// re-registers its durable commitments with Restore before any root opens or
// any write happens (§ Setup order).
type Ledger struct {
	mu        sync.Mutex
	byDevice  map[uint64]*filesystemAccount
	byProject map[projectKey]*filesystemAccount
	// unknown counts Restore calls whose filesystem could not be identified.
	// While it is positive every admission on every filesystem fails closed.
	unknown int
}

// NewLedger returns an empty ledger.
func NewLedger() *Ledger { return &Ledger{byDevice: make(map[uint64]*filesystemAccount)} }

// defaultLedger serves roots whose Config has no Ledger (tests, development
// callers). A daemon passes its one shared Ledger to every root.
var defaultLedger = NewLedger()

type projectKey struct {
	device  uint64
	project uint32
}

func (l *Ledger) account(device uint64, project ...uint32) *filesystemAccount {
	l.mu.Lock()
	defer l.mu.Unlock()
	fs := l.byDevice[device]
	if fs == nil {
		fs = &filesystemAccount{Mutex: new(sync.Mutex), roots: make(map[string]*usageAccount), space: space, ledger: l, device: device}
		l.byDevice[device] = fs
	}
	if len(project) > 0 && project[0] != 0 {
		if l.byProject == nil {
			l.byProject = make(map[projectKey]*filesystemAccount)
		}
		key := projectKey{device, project[0]}
		if account := l.byProject[key]; account != nil {
			return account
		}
		account := &filesystemAccount{Mutex: fs.Mutex, roots: fs.roots, space: space, ledger: l, project: project[0], device: device}
		l.byProject[key] = account
		return account
	}
	return fs
}

// SetCommitments replaces the host account's provider. The pinned trusted
// directory supplies the host statfs view even for windows in a project root.
// The provider runs under the account mutex and must not call this ledger.
func (l *Ledger) SetCommitments(trustedDir string, fn func(context.Context) (int64, error)) {
	dir, dev, err := openTrusted(trustedDir)
	if err != nil {
		// An unidentifiable registration poisons admissions, like Restore.
		l.mu.Lock()
		l.unknown++
		l.mu.Unlock()
		return
	}
	a := l.account(dev)
	a.Lock()
	defer a.Unlock()
	if a.sample != nil {
		_ = a.sample.Close()
	}
	a.sample = dir
	a.commitments = fn
}

func (l *Ledger) poisoned() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.unknown > 0
}

// Reservation is a commitment of bytes on one filesystem of a Ledger.
type Reservation struct {
	fs       *filesystemAccount
	dir      *os.File // pins the trusted directory for statfs; nil after Release
	minFree  int64
	bytes    int64
	released bool
	unknown  bool // a Restore whose filesystem could not be identified
	ledger   *Ledger
}

func openTrusted(trustedDir string) (*os.File, uint64, error) {
	f, err := os.Open(trustedDir) //nolint:gosec // operator-selected host path, never tenant input
	if err != nil {
		return nil, 0, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, uint64(st.Dev), nil //nolint:gosec,unconvert,nolintlint // Dev is int32 on darwin, uint64 on linux; device numbers are non-negative
}

// Reserve admits bytes on the filesystem of trustedDir (an operator-selected
// host directory, never tenant input). It succeeds only if
// free − reserved − bytes ≥ minFree, with free sampled inside the account's
// mutex; otherwise ErrNoSpace. bytes and minFree must be ≥ 0.
func (l *Ledger) Reserve(ctx context.Context, trustedDir string, minFree, bytes int64) (*Reservation, error) {
	if err := ctx.Err(); err != nil {
		return nil, failure("reserve", ".", err)
	}
	if minFree < 0 || bytes < 0 {
		return nil, failure("reserve", ".", ErrInvalidArgument)
	}
	dir, device, err := openTrusted(trustedDir)
	if err != nil {
		return nil, failure("reserve", ".", err)
	}
	fs := l.account(device)
	fs.Lock()
	defer fs.Unlock()
	if err := fs.admitLocked(ctx, int(dir.Fd()), minFree, bytes, true); err != nil {
		_ = dir.Close()
		return nil, failure("reserve", ".", err)
	}
	fs.reserved += bytes
	return &Reservation{fs: fs, dir: dir, minFree: minFree, bytes: bytes, ledger: l}, nil
}

// Restore re-registers an existing commitment after a restart without an
// admission check. It may leave the account's headroom negative; while it is,
// every Reserve, every growth and every root allocation window on that
// filesystem fails with ErrNoSpace until releases bring it back. If the
// filesystem of trustedDir cannot be identified, the commitment is held
// against every filesystem of the Ledger instead (fail closed) until it is
// released. bytes < 0 counts as 0.
func (l *Ledger) Restore(trustedDir string, bytes int64) *Reservation {
	bytes = max(bytes, 0)
	dir, device, err := openTrusted(trustedDir)
	if err != nil {
		l.mu.Lock()
		l.unknown++
		l.mu.Unlock()
		return &Reservation{unknown: true, bytes: bytes, ledger: l}
	}
	fs := l.account(device)
	fs.Lock()
	defer fs.Unlock()
	fs.reserved += bytes
	return &Reservation{fs: fs, dir: dir, bytes: bytes, ledger: l}
}

// Bytes returns the current size of the reservation.
func (r *Reservation) Bytes() int64 {
	if r.fs == nil {
		return r.bytes
	}
	r.fs.Lock()
	defer r.fs.Unlock()
	return r.bytes
}

// Resize changes the reservation to bytes. Shrinking always succeeds. Growth
// is admitted only for the delta: free − reserved − delta ≥ minFree, where
// reserved already contains the current size (8 → 9 needs one free byte above
// the reserve, not nine).
func (r *Reservation) Resize(ctx context.Context, bytes int64) error {
	if err := ctx.Err(); err != nil {
		return failure("reserve", ".", err)
	}
	if bytes < 0 {
		return failure("reserve", ".", ErrInvalidArgument)
	}
	if r.unknown {
		if bytes > r.bytes {
			return failure("reserve", ".", ErrNoSpace)
		}
		r.bytes = bytes
		return nil
	}
	fs := r.fs
	fs.Lock()
	defer fs.Unlock()
	if r.released {
		return failure("reserve", ".", ErrClosed)
	}
	if delta := bytes - r.bytes; delta > 0 {
		if err := fs.admitLocked(ctx, int(r.dir.Fd()), r.minFree, delta, true); err != nil {
			return failure("reserve", ".", err)
		}
	}
	fs.reserved += bytes - r.bytes
	r.bytes = bytes
	return nil
}

// Release returns the reservation to the account. It is idempotent.
func (r *Reservation) Release() {
	if r.unknown {
		r.ledger.mu.Lock()
		if !r.released {
			r.released = true
			r.ledger.unknown--
		}
		r.ledger.mu.Unlock()
		return
	}
	fs := r.fs
	fs.Lock()
	if r.released {
		fs.Unlock()
		return
	}
	r.released = true
	fs.reserved -= r.bytes
	r.bytes = 0
	dir := r.dir
	r.dir = nil
	fs.Unlock()
	_ = dir.Close()
}

// admitLocked admits amount new bytes on the account: free − reserved −
// amount ≥ minFree. The caller holds the account mutex; free is sampled here,
// inside it. A negative headroom (after Restore) refuses every amount > 0.
func (fs *filesystemAccount) admitLocked(ctx context.Context, fd int, minFree, amount int64, provider bool) error {
	if amount == 0 {
		return nil
	}
	if fs.ledger != nil && fs.ledger.poisoned() {
		return ErrNoSpace
	}
	if fs.sample != nil {
		fd = int(fs.sample.Fd())
	}
	free, _, err := fs.space(fd)
	if err != nil {
		return err
	}
	committed := int64(0)
	if provider && fs.project == 0 && fs.commitments != nil {
		committed, err = fs.commitments(ctx)
		if err != nil || committed < 0 {
			return ErrNoSpace
		}
	}
	if free < minFree || fs.reserved > free-minFree || committed > free-minFree-fs.reserved || amount > free-minFree-fs.reserved-committed {
		return ErrNoSpace
	}
	return nil
}

// String never renders a host path.
func (r *Reservation) String() string { return fmt.Sprintf("fs.Reservation(%d bytes)", r.Bytes()) }
