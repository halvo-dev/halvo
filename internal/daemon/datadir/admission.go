package datadir

import (
	"context"
	"errors"
	"math"

	"github.com/halvo/halvo/internal/daemon/quota"
	"golang.org/x/sys/unix"
)

// statfs returns capacity and free (available to unprivileged users) bytes.
func statfs(dir string) (int64, int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	if st.Bsize <= 0 || st.Bsize > 1<<20 {
		return 0, 0, errors.New("datadir: invalid block size")
	}
	bs := uint64(st.Bsize)
	if st.Blocks > math.MaxInt64/bs || st.Bavail > st.Blocks {
		return 0, 0, errors.New("datadir: invalid statfs")
	}
	return int64(st.Blocks * bs), int64(st.Bavail * bs), nil //nolint:gosec // bounded above
}

// snapshot copies the tracked limits.
func (m *Manager) snapshot() map[string]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]int64, len(m.limits))
	for k, v := range m.limits {
		out[k] = v
	}
	return out
}

// headroom is H of § 2: the unused headroom of every limited server; from
// quotactl in the project modes, from the last scan in measured mode (no
// scan yet → used 0). Unlimited servers count 0 (D40).
func (m *Manager) headroom(ctx context.Context, limits map[string]int64) (int64, error) {
	if m.cfg.Quota.Mode() != quota.ModeMeasured {
		var total int64
		for id, limit := range limits {
			if limit == Unlimited {
				continue
			}
			used, _, err := m.cfg.Quota.Usage(ctx, id)
			switch {
			case errors.Is(err, quota.ErrNoProject):
				// No project yet: a legacy volume being migrated is real,
				// fully allocated space (D58), counted as used; any other
				// server counts its full limit until it is provisioned.
				used = 0
				if m.Blocked(id) != "" {
					used = limit
				}
			case err != nil:
				return 0, err
			}
			total += max(0, limit-used)
		}
		return total, nil
	}
	var total int64
	for id, limit := range limits {
		if limit == Unlimited {
			continue
		}
		used := int64(0)
		m.mu.Lock()
		if s := m.measured[id]; s != nil && s.known {
			used = s.used
		}
		m.mu.Unlock()
		total += max(0, limit-used)
	}
	return total, nil
}

// overcommit is C × p/100.
func overcommit(capacity, p int64) int64 {
	if capacity > math.MaxInt64/1001 {
		return math.MaxInt64 / 1001 * p / 100
	}
	return capacity * p / 100
}

// Provider is the (device, 0) commitments provider of the shared ledger
// (D7): max(0, H − C × p/100), so every other reservation on the data
// filesystem sees the committed space. An error fails the admission.
func (m *Manager) Provider(ctx context.Context) (int64, error) {
	capacity, _, err := m.cfg.Statfs(m.cfg.ServersDir)
	if err != nil {
		return 0, err
	}
	h, err := m.headroom(ctx, m.snapshot())
	if err != nil {
		return 0, err
	}
	return max(0, h-overcommit(capacity, m.overallocation(ctx))), nil
}

// Admit runs the admission of § 2 for id at newLimit under the admission
// lock (UpdateResources growth, migration target).
func (m *Manager) Admit(ctx context.Context, id string, newLimit int64) error {
	m.admission.Lock()
	defer m.admission.Unlock()
	return m.admitLocked(ctx, id, newLimit)
}

// admitLocked is § 2 with Δ = the growth of id's limit to newLimit:
//  1. allocation: A + Δ ≤ C × (1 + p/100) − R, else disk_allocation_exceeded;
//  2. physical: F − max(0, H + Δ − C × p/100) − O ≥ R, else
//     disk_reserve_exceeded, where O are the other ledger reservations on
//     (dev, 0); the ledger evaluates it inside its account mutex.
//
// Unlimited limits count 0. Both checks run before anything is touched.
func (m *Manager) admitLocked(ctx context.Context, id string, newLimit int64) error {
	limits := m.snapshot()
	old := limits[id]
	if newLimit == Unlimited {
		return nil
	}
	delta := newLimit
	if old > 0 {
		delta = max(0, newLimit-old)
	}
	capacity, _, err := m.cfg.Statfs(m.cfg.ServersDir)
	if err != nil {
		return ErrStorageFailed
	}
	p := m.overallocation(ctx)
	var allocated int64
	for other, limit := range limits {
		if other != id && limit != Unlimited {
			allocated += limit
		}
	}
	allowed := capacity + overcommit(capacity, p) - m.cfg.Reserve
	if allocated+newLimit > allowed {
		return ErrAllocationExceeded
	}
	if delta == 0 {
		return nil
	}
	h, err := m.headroom(ctx, limits)
	if err != nil {
		return ErrReserveExceeded // a failing quotactl fails the admission closed
	}
	oc := overcommit(capacity, p)
	extra := max(0, h+delta-oc) - max(0, h-oc)
	if m.cfg.Ledger == nil {
		_, free, err := m.cfg.Statfs(m.cfg.ServersDir)
		if err != nil || free-max(0, h+delta-oc) < m.cfg.Reserve {
			return ErrReserveExceeded
		}
		return nil
	}
	// A one-byte probe reservation (the ledger admits nothing for zero
	// bytes): 1 ≤ F − (R + extra − 1) − O − provider ⟺ the physical check.
	r, err := m.cfg.Ledger.Reserve(ctx, m.cfg.ServersDir, max(0, m.cfg.Reserve+extra-1), 1)
	if err != nil {
		return ErrReserveExceeded
	}
	r.Release()
	return nil
}

// SetLimit applies a live disk change (UpdateResources, D55, D56): a grow is
// admitted, then the kernel limit is raised and the policy follows; a shrink
// sets the policy first, then the kernel limit, which refuses (and restores)
// when usage is above it. In measured mode only the policy and the tracked
// limit change. On any failure the previous limit and policy are restored.
func (m *Manager) SetLimit(ctx context.Context, id string, newLimit int64) error {
	if !validLimit(newLimit) {
		return ErrStorageFailed
	}
	m.admission.Lock()
	defer m.admission.Unlock()
	old := m.snapshot()[id]
	if old == 0 {
		return ErrNotReady
	}
	grow := newLimit == Unlimited || (old != Unlimited && newLimit > old)
	// Audit follow-up of TASK-0032 (F03): unlimited → finite tightens the
	// kernel limit but adds a new positive allocation and headroom (an
	// unlimited limit counts 0), so it passes the full admission too.
	if grow || old == Unlimited {
		if err := m.admitLocked(ctx, id, newLimit); err != nil {
			return err
		}
	}
	if !grow {
		if used, ok := m.Used(ctx, id); ok && used > newLimit {
			return ErrUsageAboveLimit
		}
	}
	if !grow {
		m.setPolicy(id, newLimit)
	}
	if m.Hard() {
		if err := m.cfg.Quota.SetLimit(ctx, id, newLimit); err != nil {
			m.setPolicy(id, old)
			return m.storageError(ctx, id, err)
		}
	}
	m.setPolicy(id, newLimit)
	m.Track(id, newLimit)
	return nil
}

// Used returns the current usage of id: the kernel's in the project modes,
// the last scan in measured mode.
func (m *Manager) Used(ctx context.Context, id string) (int64, bool) {
	if m.Hard() {
		used, _, err := m.cfg.Quota.Usage(ctx, id)
		return used, err == nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.measured[id]; s != nil && s.known {
		return s.used, true
	}
	return 0, false
}

// Applied returns the limit in force for id (0 when unknown).
func (m *Manager) Applied(id string) int64 { return m.snapshot()[id] }

// Allocation is the § 18 node view: allocated bytes of limited servers and
// the count of unlimited ones.
func (m *Manager) Allocation() (allocated int64, unlimited int) {
	for _, limit := range m.snapshot() {
		if limit == Unlimited {
			unlimited++
		} else {
			allocated += limit
		}
	}
	return allocated, unlimited
}

// Capacity returns the data filesystem's capacity, free bytes and the
// committed headroom (NodeResources).
func (m *Manager) Capacity(ctx context.Context) (capacity, free, committed int64, err error) {
	capacity, free, err = m.cfg.Statfs(m.cfg.ServersDir)
	if err != nil {
		return 0, 0, 0, err
	}
	committed, err = m.headroom(ctx, m.snapshot())
	return capacity, free, committed, err
}
