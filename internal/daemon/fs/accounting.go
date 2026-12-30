//go:build linux || darwin

package fs

import (
	"context"
	"fmt"
	"math"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// These are transient admission/cache records, reconstructed from disk on first
// attach. No mutex in this registry is held across a scan or an upload read.
// The per-filesystem accounts live in a Ledger (ledger.go).
type inodeCharge struct{ each, names int64 }
type usageAccount struct {
	usage, reserved int64
	active, refs    int
	version         uint64
	known           map[string]inodeCharge
	temps           map[string]struct{}
	ready           chan struct{}
	gate            chan struct{}
	scanErr         error
	reconciledAt    time.Time // last successful scan; zero while unknown
	policy          *QuotaPolicy
	repair          *RepairGate
	project         uint32 // guarded by the device mutex; updated during repair
	// dir pins the directory while the account exists. A file system may give
	// the inode of a removed directory to a new one, and the account would then
	// be found for the directory of another server.
	dir *os.File
}
type filesystemAccount struct {
	*sync.Mutex
	reserved    int64
	roots       map[string]*usageAccount
	space       func(int) (int64, int64, error)
	ledger      *Ledger
	project     uint32
	device      uint64
	commitments func(context.Context) (int64, error)
	sample      *os.File
}

func identity(st unix.Stat_t) string { return fmt.Sprintf("%v:%v", st.Dev, st.Ino) }

// attach joins (or creates) the shared usage state of this root identity and
// reports whether this handle is the first one.
func (r *Root) attach(ctx context.Context) (bool, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(r.dir.Fd()), &st); err != nil {
		return false, err
	}
	r.key = identity(st)
	ledger := r.cfg.Ledger
	if ledger == nil {
		ledger = defaultLedger
	}
	project, err := r.ProjectID()
	if err != nil {
		return false, err
	}
	fs := ledger.account(uint64(st.Dev), project)     //nolint:gosec,unconvert,nolintlint // Dev is int32 on darwin, uint64 on linux; device numbers are non-negative
	r.hostAccounting = ledger.account(uint64(st.Dev)) //nolint:gosec,unconvert,nolintlint // platform device representation
	r.accounting = fs
	fs.Lock()
	state := fs.roots[r.key]
	first := state == nil
	if first {
		pin, err := unix.FcntlInt(r.dir.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			fs.Unlock()
			return false, err
		}
		state = &usageAccount{ready: make(chan struct{}), gate: make(chan struct{}, 1), temps: make(map[string]struct{}), policy: r.cfg.Policy, repair: r.cfg.Gate, project: project, dir: os.NewFile(uintptr(pin), ".")}
		if state.repair == nil {
			state.repair = NewRepairGate()
		}
		fs.roots[r.key] = state
	}
	if (r.cfg.Policy != nil && state.policy != r.cfg.Policy) || (r.cfg.Gate != nil && state.repair != r.cfg.Gate) {
		fs.Unlock()
		return false, ErrInvalidConfig
	}
	state.refs++
	r.usageState = state
	r.gate = state.gate
	fs.Unlock()
	if first {
		_, block, err := space(int(r.dir.Fd()))
		var usage int64
		var known map[string]inodeCharge
		if err == nil {
			usage, known, err = r.scan(ctx, block, nil)
		}
		if err != nil {
			usage = 0
			known = make(map[string]inodeCharge)
		}
		fs.Lock()
		state.usage, state.known, state.scanErr = usage, known, err
		if err == nil {
			state.reconciledAt = time.Now()
		}
		close(state.ready)
		fs.Unlock()
	} else {
		select {
		case <-state.ready:
		case <-ctx.Done():
			r.detach()
			return false, ctx.Err()
		}
	}
	// A damaged or oversized tree must still be readable/removable through the
	// sandbox. Only quota-consuming allocation is blocked by its scanErr.
	return first, nil
}

func (r *Root) detach() {
	fs := r.accounting
	fs.Lock()
	r.usageState.refs--
	r.dropAccountLocked()
	fs.Unlock()
}

// dropAccountLocked ends the account after its last handle and reservation.
func (r *Root) dropAccountLocked() {
	if s := r.usageState; s.refs == 0 && s.active == 0 {
		delete(r.accounting.roots, r.key)
		_ = s.dir.Close()
	}
}

// DiskUsage is the explicit reconciliation path. Scans run without accounting
// locks. The caller holds the root metadata gate, serializing publication and
// cleanup while private in-flight inode identities are excluded from the scan.
func (r *Root) refresh(ctx context.Context) (int64, error) {
	fs, s := r.accounting, r.usageState
	fs.Lock()
	version := s.version
	// The caller's root metadata gate pins this registry until the scan ends;
	// stream data writes change neither the inode identities nor this map.
	temps := s.temps
	fs.Unlock()
	_, block, err := space(int(r.dir.Fd()))
	var usage int64
	var known map[string]inodeCharge
	if err == nil {
		usage, known, err = r.scan(ctx, block, temps)
	}
	fs.Lock()
	defer fs.Unlock()
	if version != s.version {
		return s.usage, ErrBusy
	}
	if err != nil {
		s.scanErr = err
		s.version++
		return s.usage, err
	}
	s.usage, s.known, s.scanErr = usage, known, nil
	s.reconciledAt = time.Now()
	s.version++
	return add(usage, s.reserved)
}

type reservation struct {
	root                  *Root
	disk                  *filesystemAccount
	bytes, quota          int64
	content, materialized int64
	tempKey               string
	released              bool
	funding               *Reservation // owner-bound restore funding; nil for public writes
	restore               bool         // never fall back to a paused copy's funding
}

// reserve is a short per-filesystem critical section. statfs is sampled inside
// it so a concurrent commit cannot make an earlier free-space sample stale.
// No tree walk, tenant reader, fsync, or publication runs under this mutex.
func (r *Root) reserve(ctx context.Context, amount int64, quota bool) (*reservation, error) {
	var quotaAmount int64
	if quota {
		quotaAmount = amount
	}
	return r.reserveAmounts(ctx, amount, quotaAmount)
}

func (r *Root) reserveAmounts(ctx context.Context, diskAmount, quotaAmount int64) (*reservation, error) {
	return r.reserveAmountsFunded(ctx, diskAmount, quotaAmount, nil)
}

func (r *Root) reserveAmountsFunded(ctx context.Context, diskAmount, quotaAmount int64, funding *Reservation) (*reservation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fs, s := r.accounting, r.usageState
	fs.Lock()
	defer fs.Unlock()
	disk, err := r.admitAmountsLocked(ctx, diskAmount, quotaAmount, funding)
	if err != nil {
		return nil, err
	}
	disk.reserved += diskAmount
	token := &reservation{root: r, disk: disk, bytes: diskAmount, quota: quotaAmount, funding: funding}
	s.reserved += quotaAmount
	s.active++
	s.version++
	return token, nil
}

// compareAmounts applies the rule of reserveAmounts and reserves nothing: the
// account of the disk is shared with other servers, whose writes must not be
// refused because of a question.
func (r *Root) compareAmounts(ctx context.Context, diskAmount, quotaAmount int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.accounting.Lock()
	defer r.accounting.Unlock()
	_, err := r.admitAmountsLocked(ctx, diskAmount, quotaAmount, nil)
	return err
}

// admitAmountsLocked decides whether the amounts fit; without funding it
// changes nothing. The accounting mutex is held.
func (r *Root) admitAmountsLocked(ctx context.Context, diskAmount, quotaAmount int64, funding *Reservation) (*filesystemAccount, error) {
	s := r.usageState
	if diskAmount < 0 || quotaAmount < 0 {
		return nil, ErrInvalidArgument
	}
	limit, host := r.policy()
	if !validPolicy(limit, host) {
		return nil, ErrInvalidConfig
	}
	if quotaAmount > 0 {
		if s.scanErr != nil {
			return nil, degraded(s.scanErr)
		}
		if limit != NoQuota && (s.usage > limit || s.reserved > limit-s.usage || quotaAmount > limit-s.usage-s.reserved) {
			return nil, ErrQuotaExceeded
		}
	}
	disk, reserve := r.diskAccountLocked(host)
	if err := r.admitFundedLocked(ctx, disk, funding, reserve, diskAmount, !host); err != nil {
		return nil, err
	}
	return disk, nil
}

// admitFundedLocked is shared by copy content windows and owner-bound restore
// metadata/content. The account mutex is held. Y1: debit provisionally, then
// check the FULL amount at a fresh statfs sample with both reserve floors;
// restore the debit on every refusal. A different account is never credited.
func (r *Root) admitFundedLocked(ctx context.Context, disk *filesystemAccount, funding *Reservation, reserve, amount int64, provider bool) error {
	if funding == nil || funding.fs != disk || funding.unknown || funding.released {
		return disk.admitLocked(ctx, int(r.dir.Fd()), reserve, amount, provider)
	}
	take := min(amount, funding.bytes)
	funding.bytes -= take
	disk.reserved -= take
	if err := disk.admitLocked(ctx, int(r.dir.Fd()), max(reserve, funding.minFree), amount, provider); err != nil {
		funding.bytes += take
		disk.reserved += take
		return err
	}
	return nil
}

func (r *Root) diskAccountLocked(host bool) (*filesystemAccount, int64) {
	if host {
		return r.hostAccounting, r.cfg.HostReserveBytes
	}
	return r.accounting.ledger.account(r.accounting.device, r.usageState.project), r.cfg.Options.MinFreeBytes
}

// prepareContent admits the disk space of the content up to end, in windows of
// chunk, and returns how much of it end uses. A hold beyond end is the size the
// file will get: the space up to there is admitted in one piece.
func (t *reservation) prepareContent(ctx context.Context, _ int, end, hold, limit, chunk, block int64) (int64, error) {
	rounded, err := add(end, block-1)
	if err != nil {
		return 0, err
	}
	rounded = rounded / block * block
	needed := rounded - t.materialized
	if needed < 0 || rounded > limit {
		return 0, ErrQuotaExceeded
	}
	held, err := add(max(end, hold), block-1)
	if err != nil {
		return 0, err
	}
	held = held/block*block - t.materialized
	if held > limit-t.materialized {
		return 0, ErrQuotaExceeded
	}
	r := t.root
	fs := r.accounting
	fs.Lock()
	defer fs.Unlock()
	if err := streamError(ctx); err != nil {
		return 0, err
	}
	if r.usageState.scanErr != nil {
		return 0, degraded(r.usageState.scanErr)
	}
	quota, host := r.policy()
	if !validPolicy(quota, host) {
		return 0, ErrInvalidConfig
	}
	s := r.usageState
	if quota != NoQuota && (s.usage > quota || s.reserved > quota-s.usage) {
		return 0, ErrQuotaExceeded
	}
	account, reserve := r.diskAccountLocked(host)
	if account != t.disk {
		// Re-admit every outstanding byte when switching accounts, so a live
		// policy change cannot hide a previously reserved window.
		if err := account.admitLocked(ctx, int(r.dir.Fd()), reserve, t.bytes, !host); err != nil {
			return 0, err
		}
		t.disk.reserved -= t.bytes
		account.reserved += t.bytes
		t.disk = account
	}
	if held > t.content {
		window := min(max(chunk, held), limit-t.materialized)
		extra := window - t.content
		// TASK-0032 audit follow-up (final review X4): a funded copy moves
		// window bytes out of the caller's reservation on the same account
		// (atomically, under the shared mutex) instead of admitting them on
		// top of it, so the reservation shrinks while the data
		// materializes; only the unfunded rest is admitted.
		//
		// Re-review Y1: the funding is taken provisionally, then the FULL
		// window is checked against the current free space with the
		// effective reserve (the window's and the funding's); the funded
		// bytes count exactly once, and a fully funded window still passes
		// every statfs, provider and poison check. A failure restores the
		// funding.
		funding := t.funding
		if !t.restore {
			funding = r.copyFunding
		}
		if err := r.admitFundedLocked(ctx, t.disk, funding, reserve, extra, !host); err != nil {
			return 0, err
		}
		t.disk.reserved += extra
		t.bytes += extra
		t.content += extra
	}
	return needed, nil
}

func (t *reservation) consumeContent(amount int64) {
	fs := t.root.accounting
	fs.Lock()
	defer fs.Unlock()
	t.disk.reserved -= amount
	t.bytes -= amount
	t.content -= amount
	t.materialized += amount
}

func (t *reservation) release() {
	if t.released {
		return
	}
	t.released = true
	r := t.root
	fs, s := r.accounting, r.usageState
	fs.Lock()
	defer fs.Unlock()
	t.disk.reserved -= t.bytes
	delete(s.temps, t.tempKey)
	s.reserved -= t.quota
	s.active--
	s.version++
	r.dropAccountLocked()
}

func (t *reservation) trackTemp(st unix.Stat_t) {
	fs := t.root.accounting
	fs.Lock()
	defer fs.Unlock()
	t.tempKey = identity(st)
	t.root.usageState.temps[t.tempKey] = struct{}{}
}

func (t *reservation) publishTemp() {
	fs := t.root.accounting
	fs.Lock()
	defer fs.Unlock()
	delete(t.root.usageState.temps, t.tempKey)
	t.tempKey = ""
}

// Counter changes use cached inode charges, never subtract an unaccounted size
// from a file which a container might have grown behind the daemon's back.
func (r *Root) remember(st unix.Stat_t, block int64, newName bool) {
	fs := r.accounting
	fs.Lock()
	defer fs.Unlock()
	r.rememberLocked(st, block, newName)
}

// rememberLocked is remember with the accounting mutex held.
func (r *Root) rememberLocked(st unix.Stat_t, block int64, newName bool) {
	key := identity(st)
	if key == r.key {
		return
	} // the root directory itself is not charged
	s := r.usageState
	old := s.known[key]
	if old.names == 0 && !newName {
		return
	}
	charge := max(old.each, allocated(st, block))
	names := old.names
	if newName {
		names++
	}
	if names > math.MaxInt64/charge {
		s.usage = math.MaxInt64
		s.scanErr = ErrQuotaExceeded
		return
	}
	delta := names*charge - old.names*old.each
	usage, err := add(s.usage, delta)
	if err != nil {
		s.usage = math.MaxInt64
		s.scanErr = err
		return
	}
	s.usage = usage
	s.known[key] = inodeCharge{each: charge, names: names}
}

func (r *Root) forget(st unix.Stat_t) {
	fs := r.accounting
	fs.Lock()
	defer fs.Unlock()
	r.forgetLocked(st)
}

// forgetLocked is forget with the accounting mutex held.
func (r *Root) forgetLocked(st unix.Stat_t) {
	s := r.usageState
	key := identity(st)
	old := s.known[key]
	if old.names == 0 {
		return
	}
	s.usage -= old.each
	old.names--
	if old.names == 0 {
		delete(s.known, key)
	} else {
		s.known[key] = old
	}
}

func (r *Root) rememberDirectory(fd int, block int64) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err == nil {
		r.remember(st, block, false)
	} else {
		r.invalidate(err)
	}
}

func (r *Root) invalidate(err error) {
	r.accounting.Lock()
	r.usageState.scanErr = err
	r.usageState.version++
	r.accounting.Unlock()
}

// growQuota admits tenant quota for an unknown-size stream (SizeUnknown) so
// that the content up to end, rounded to blocks, plus two metadata blocks is
// covered. It grows in windows of at least chunk bytes, never beyond the
// remaining quota, and returns the content limit now covered.
func (t *reservation) growQuota(end, chunk, block int64) (int64, error) {
	rounded, err := add(end, block-1)
	if err != nil {
		return 0, ErrQuotaExceeded
	}
	rounded = rounded / block * block
	need, err := add(rounded, 2*block)
	if err != nil {
		return 0, ErrQuotaExceeded
	}
	r := t.root
	fs, s := r.accounting, r.usageState
	fs.Lock()
	defer fs.Unlock()
	if s.scanErr != nil {
		return 0, degraded(s.scanErr)
	}
	if need > t.quota {
		delta := need - t.quota
		var available int64
		quota, host := r.policy()
		if !validPolicy(quota, host) {
			return 0, ErrInvalidConfig
		}
		if quota == NoQuota {
			available = math.MaxInt64 - s.reserved - s.usage
		} else if s.usage <= quota && s.reserved <= quota-s.usage {
			available = quota - s.usage - s.reserved
		}
		if delta > available {
			return 0, ErrQuotaExceeded
		}
		grow := min(max(delta, chunk), available)
		s.reserved += grow
		t.quota += grow
		s.version++
	}
	return t.quota - 2*block, nil
}

// coverAllocated admits filesystem allocation above the declared-content
// estimate (e.g. APFS preallocation under I/O pressure). Content bytes remain
// bounded by the declaration. These blocks already exist in live statfs, so
// only tenant quota is adjusted, inside the mutex and before publication.
func (t *reservation) coverAllocated(charge int64) error {
	r := t.root
	fs, s := r.accounting, r.usageState
	fs.Lock()
	defer fs.Unlock()
	quota, host := r.policy()
	if !validPolicy(quota, host) {
		return ErrInvalidConfig
	}
	extra := max(int64(0), charge-t.quota)
	if quota != NoQuota && (s.usage > quota || s.reserved > quota-s.usage || extra > quota-s.usage-s.reserved) {
		return ErrQuotaExceeded
	}
	reserved, err := add(s.reserved, extra)
	if err != nil {
		return err
	}
	t.quota += extra
	s.reserved = reserved
	s.version++
	return nil
}

// publish moves a published file from the stream's quota reservation into
// committed usage in one critical section: the replaced file is forgotten,
// the new one remembered and the reservation's quota returned together, so
// a concurrent admission never sees the bytes counted twice.
func (t *reservation) publish(published unix.Stat_t, replaced *unix.Stat_t, block int64) {
	r := t.root
	fs, s := r.accounting, r.usageState
	fs.Lock()
	defer fs.Unlock()
	if replaced != nil {
		r.forgetLocked(*replaced)
	}
	r.rememberLocked(published, block, true)
	s.reserved -= t.quota
	t.quota = 0
	s.version++
}
