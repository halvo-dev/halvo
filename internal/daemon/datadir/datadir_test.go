package datadir

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/shared/ids"
)

// fakeQuota is a kernel-free project quota manager.
type fakeQuota struct {
	mu        sync.Mutex
	mode      quota.Mode
	limits    map[string]int64
	used      map[string]int64
	verify    map[string][]string
	calls     []string
	repairErr error
	failUsage bool
}

func newFakeQuota(mode quota.Mode) *fakeQuota {
	return &fakeQuota{mode: mode, limits: map[string]int64{}, used: map[string]int64{}, verify: map[string][]string{}}
}

func (f *fakeQuota) Mode() quota.Mode     { return f.mode }
func (f *fakeQuota) Dir(id string) string { return "/servers/" + id }
func (f *fakeQuota) record(c string)      { f.mu.Lock(); f.calls = append(f.calls, c); f.mu.Unlock() }
func (f *fakeQuota) Provision(_ context.Context, id string, limit int64) error {
	f.record("provision:" + id)
	f.mu.Lock()
	f.limits[id] = limit
	f.mu.Unlock()
	return nil
}
func (f *fakeQuota) Verify(_ context.Context, id string, _ int64) (quota.Status, error) {
	f.record("verify:" + id)
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.verify[id]
	return quota.Status{OK: len(d) == 0, Deviations: slices.Clone(d)}, nil
}
func (f *fakeQuota) Repair(_ context.Context, id string, _ int64, gate *fs.RepairGate, _ fs.ScanBudget) error {
	f.record("repair:" + id)
	if gate == nil {
		return errors.New("no gate")
	}
	if f.repairErr != nil {
		return f.repairErr
	}
	f.mu.Lock()
	delete(f.verify, id)
	f.mu.Unlock()
	return nil
}
func (f *fakeQuota) SetLimit(_ context.Context, id string, limit int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit != Unlimited && f.used[id] > limit {
		return quota.ErrUsageAboveLimit
	}
	f.limits[id] = limit
	return nil
}
func (f *fakeQuota) Usage(_ context.Context, id string) (int64, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failUsage {
		return 0, 0, errors.New("quotactl")
	}
	return f.used[id], f.limits[id], nil
}
func (f *fakeQuota) Committed(ctx context.Context, quotas map[string]int64, exclude string) (int64, error) {
	var total int64
	for id, limit := range quotas {
		if id == exclude || limit == Unlimited {
			continue
		}
		used, _, err := f.Usage(ctx, id)
		if err != nil {
			return 0, err
		}
		total += max(0, limit-used)
	}
	return total, nil
}
func (f *fakeQuota) Stage(context.Context, string, int64) (string, error) { return "", nil }

type memStore struct {
	mu       sync.Mutex
	repairs  map[string]string
	settings *daemonv1.NodeSettings
}

func (s *memStore) SetQuotaRepair(_ context.Context, id, d string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d == "" {
		delete(s.repairs, id)
	} else {
		s.repairs[id] = d
	}
	return nil
}
func (s *memStore) QuotaRepairs(context.Context) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for k, v := range s.repairs {
		out[k] = v
	}
	return out, nil
}
func (s *memStore) NodeSettings(context.Context) (*daemonv1.NodeSettings, error) {
	return s.settings, nil
}

const gib = int64(1) << 30

// fixture: capacity C, free F, reserve R = 1 GiB, no ledger (the ledger's
// part of the physical check is tested with a real ledger below).
func fixture(mode quota.Mode, capacity, free int64, p uint32) (*Manager, *fakeQuota, *memStore) {
	q := newFakeQuota(mode)
	st := &memStore{repairs: map[string]string{}, settings: &daemonv1.NodeSettings{DiskOverallocationPercent: p}}
	m := New(Config{Quota: q, ServersDir: "/servers", Reserve: gib, Store: st, Statfs: func(string) (int64, int64, error) { return capacity, free, nil }})
	return m, q, st
}

func ready() error { return nil }

// AC-10, § 2, D6, D42: the allocation check at its boundary with p = 0 and
// p = 50, the physical check with existing usage, unlimited counting 0.
// AC: SPEC-0004 AC-10
func TestAdmissionBoundaries(t *testing.T) {
	ctx := context.Background()
	// p = 0: C = 10 GiB, R = 1 GiB → allowed 9 GiB, exactly D6.
	m, q, _ := fixture(quota.ModeProjectQuota, 10*gib, 10*gib, 0)
	a, b := ids.New(ids.Server), ids.New(ids.Server)
	if err := m.Create(ctx, a, 5*gib, ready); err != nil {
		t.Fatal(err)
	}
	if err := m.Create(ctx, b, 4*gib+1, ready); !errors.Is(err, ErrAllocationExceeded) {
		t.Fatal("one byte over the allocation", err)
	}
	if err := m.Create(ctx, b, 4*gib, ready); err != nil {
		t.Fatal("exactly at the limit", err)
	}
	// Unlimited disk counts 0 toward A and H (D40).
	if err := m.Create(ctx, ids.New(ids.Server), Unlimited, ready); err != nil {
		t.Fatal(err)
	}
	if alloc, unlimited := m.Allocation(); alloc != 9*gib || unlimited != 1 {
		t.Fatal(alloc, unlimited)
	}
	_ = q

	// p = 50: allowed C × 1.5 − R = 14 GiB; the physical check still holds
	// the reserve: F − max(0, H + Δ − C × p/100) ≥ R.
	m, q, _ = fixture(quota.ModeProjectQuota, 10*gib, 10*gib, 50)
	c := ids.New(ids.Server)
	if err := m.Create(ctx, c, 14*gib+(1<<20), ready); !errors.Is(err, ErrAllocationExceeded) {
		t.Fatal("one MiB over C × 1.5 − R", err)
	}
	if err := m.Create(ctx, c, 14*gib, ready); err != nil {
		t.Fatal("exactly C × 1.5 − R", err)
	}
	// Physical: free 3 GiB, H = 14 GiB headroom − 5 GiB overcommit = 9 GiB
	// committed → a new 1 GiB server fails the reserve.
	m.cfg.Statfs = func(string) (int64, int64, error) { return 10 * gib, 3 * gib, nil }
	m.cfg.Reserve = gib
	if err := m.Admit(ctx, ids.New(ids.Server), 1); !errors.Is(err, ErrAllocationExceeded) {
		t.Fatal("allocation full", err)
	}
	q.used[c] = 13 * gib // usage counts: H = 1 GiB, below the overcommit
	m2, q2, _ := fixture(quota.ModeProjectQuota, 10*gib, 2*gib, 0)
	d := ids.New(ids.Server)
	if err := m2.Create(ctx, d, 1*gib, ready); err != nil {
		t.Fatal(err)
	}
	q2.used[d] = 0
	if err := m2.Admit(ctx, ids.New(ids.Server), 1<<20); !errors.Is(err, ErrReserveExceeded) {
		t.Fatal("free 2 GiB − 1 GiB headroom − 1 MiB < reserve", err)
	}
	q2.used[d] = 1 * gib // full: no headroom left
	if err := m2.Admit(ctx, ids.New(ids.Server), 1<<20); err != nil {
		t.Fatal("existing usage is not headroom", err)
	}
	// A failing quotactl fails the admission closed.
	q2.failUsage = true
	if err := m2.Admit(ctx, ids.New(ids.Server), 1<<20); !errors.Is(err, ErrReserveExceeded) {
		t.Fatal("quotactl failure admitted", err)
	}
}

// AC-10: parallel admissions against a budget that fits exactly k quotas
// admit exactly k (the admission lock plus the ledger).
// AC: SPEC-0004 AC-10
func TestAdmissionKOfN(t *testing.T) {
	ctx := context.Background()
	m, _, _ := fixture(quota.ModeProjectQuota, 11*gib, 11*gib, 0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted := 0
	for range 20 {
		wg.Go(func() {
			if m.Create(ctx, ids.New(ids.Server), gib, ready) == nil {
				mu.Lock()
				admitted++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if admitted != 10 {
		t.Fatalf("admitted %d of 20, want 10", admitted)
	}
}

// D7: the provider returns max(0, H − C × p/100).
func TestProvider(t *testing.T) {
	ctx := context.Background()
	m, q, _ := fixture(quota.ModeProjectQuota, 10*gib, 10*gib, 0)
	a := ids.New(ids.Server)
	if err := m.Create(ctx, a, 4*gib, ready); err != nil {
		t.Fatal(err)
	}
	q.used[a] = gib
	if got, err := m.Provider(ctx); err != nil || got != 3*gib {
		t.Fatal(got, err)
	}
	m.cfg.Store.(*memStore).settings.DiskOverallocationPercent = 50
	if got, _ := m.Provider(ctx); got != 0 {
		t.Fatal("overcommit not applied", got)
	}
}

// § 1.1, D61: a deviation at daemon start becomes quota_repair_pending
// without a repair; the next start repairs and clears it; a foreign project
// fails closed and is never repaired.
func TestRemountAndPrepare(t *testing.T) {
	ctx := context.Background()
	m, q, st := fixture(quota.ModeProjectQuota, 10*gib, 10*gib, 0)
	id := ids.New(ids.Server)
	q.verify[id] = []string{"limit_differs"}
	if err := m.Remount(ctx, id, gib); err != nil {
		t.Fatal(err)
	}
	if !m.RepairPending(id) || st.repairs[id] != "limit_differs" || slices.Contains(q.calls, "repair:"+id) {
		t.Fatal("pending not recorded, or repaired at daemon start", q.calls)
	}
	if err := m.Prepare(ctx, id, gib); err != nil {
		t.Fatal(err)
	}
	if m.RepairPending(id) || st.repairs[id] != "" || !slices.Contains(q.calls, "repair:"+id) {
		t.Fatal("not repaired at start", q.calls)
	}
	foreign := ids.New(ids.Server)
	q.verify[foreign] = []string{"foreign_project"}
	if err := m.Remount(ctx, foreign, gib); !errors.Is(err, ErrStorageFailed) {
		t.Fatal(err)
	}
	if err := m.Prepare(ctx, foreign, gib); !errors.Is(err, ErrStorageFailed) || slices.Contains(q.calls, "repair:"+foreign) {
		t.Fatal("foreign project repaired", err)
	}
	if err := m.Check(ctx, foreign, gib); !errors.Is(err, ErrStorageFailed) {
		t.Fatal(err)
	}
	missing := ids.New(ids.Server)
	q.verify[missing] = []string{"missing"}
	if err := m.Check(ctx, missing, gib); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	m.Block(missing, ErrMigrationRequired)
	if err := m.Check(ctx, missing, gib); !errors.Is(err, ErrMigrationRequired) {
		t.Fatal(err)
	}
	if err := m.Prepare(ctx, missing, gib); !errors.Is(err, ErrMigrationRequired) {
		t.Fatal(err)
	}
	// D76: without userns every start repairs the whole tree; a bound
	// exceeded fails the start with quota_repair_limit_exceeded.
	m, q, _ = fixture(quota.ModeProjectQuotaWithoutUserns, 10*gib, 10*gib, 0)
	if err := m.Prepare(ctx, id, gib); err != nil || !slices.Contains(q.calls, "repair:"+id) {
		t.Fatal("no unconditional repair", err, q.calls)
	}
	q.repairErr = quota.ErrRepairLimit
	if err := m.Prepare(ctx, id, gib); !errors.Is(err, ErrRepairLimit) {
		t.Fatal(err)
	}
}

// § 3: every cell of the measurement table, D68 thresholds, 3 × unknown.
// AC: SPEC-0004 AC-11
func TestMeasurementTable(t *testing.T) {
	type cell struct {
		state  DiskState
		r      Result
		next   DiskState
		stop   bool
		counts bool
	}
	for _, c := range []cell{
		{DiskOK, BelowWarning, DiskOK, false, false}, {DiskOK, Warning, DiskWarning, false, false}, {DiskOK, Over, DiskExceeded, true, false}, {DiskOK, Unknown, DiskOK, false, true},
		{DiskWarning, BelowWarning, DiskOK, false, false}, {DiskWarning, Warning, DiskWarning, false, false}, {DiskWarning, Over, DiskExceeded, true, false}, {DiskWarning, Unknown, DiskWarning, false, true},
		{DiskExceeded, BelowWarning, DiskOK, false, false}, {DiskExceeded, Warning, DiskWarning, false, false}, {DiskExceeded, Over, DiskExceeded, false, false}, {DiskExceeded, Unknown, DiskExceeded, false, false},
	} {
		next, unknown, stop := Transition(c.state, 0, c.r)
		if next != c.next || stop != c.stop || (unknown == 1) != c.counts {
			t.Errorf("%v × %v = %v,%d,%v", c.state, c.r, next, unknown, stop)
		}
	}
	// The third consecutive unknown acts like > 100 %; a known result resets.
	s, n, stop := Transition(DiskOK, 2, Unknown)
	if s != DiskExceeded || !stop || n != 0 {
		t.Fatal("third unknown", s, n, stop)
	}
	if _, n, _ = Transition(DiskOK, 2, BelowWarning); n != 0 {
		t.Fatal("known result kept the count")
	}
	if Classify(95, 100, nil) != Warning || Classify(94, 100, nil) != BelowWarning || Classify(100, 100, nil) != Warning || Classify(101, 100, nil) != Over || Classify(0, 100, errors.New("x")) != Unknown {
		t.Fatal("thresholds")
	}
	// The real path: exceeded refuses starts with quota_exceeded until a
	// scan shows ≤ 100 %; unlimited servers are never stopped (D40).
	m, _, _ := fixture(quota.ModeMeasured, 10*gib, 10*gib, 0)
	id := ids.New(ids.Server)
	now := time.Now()
	if m.Observe(id, gib, gib*95/100, nil, now) || m.Disk(context.Background(), id).State != DiskOK && m.Applied(id) != 0 {
		t.Fatal("warning stopped")
	}
	if !m.Observe(id, gib, gib+1, nil, now) {
		t.Fatal("over not stopped")
	}
	if err := m.StartAllowed(id, gib); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatal(err)
	}
	m.Observe(id, gib, gib/2, nil, now)
	if err := m.StartAllowed(id, gib); err != nil {
		t.Fatal(err)
	}
	if m.Observe(ids.New(ids.Server), Unlimited, 100*gib, nil, now) {
		t.Fatal("unlimited server stopped by the measurement")
	}
}

// § 2 reserve monitor, D40: tripped below the reserve; unlimited starts are
// refused until it clears; limited servers are not affected.
func TestReserveMonitor(t *testing.T) {
	m, _, _ := fixture(quota.ModeProjectQuota, 10*gib, gib-1, 0)
	tripped, err := m.CheckReserve()
	if err != nil || !tripped {
		t.Fatal(tripped, err)
	}
	if err = m.StartAllowed("x", Unlimited); !errors.Is(err, ErrReserveExceeded) {
		t.Fatal(err)
	}
	if err = m.StartAllowed("x", gib); err != nil {
		t.Fatal("limited start refused", err)
	}
	m.cfg.Statfs = func(string) (int64, int64, error) { return 10 * gib, 2 * gib, nil }
	if tripped, _ = m.CheckReserve(); tripped || m.StartAllowed("x", Unlimited) != nil {
		t.Fatal("not cleared")
	}
}

// D55, D56, AC-49: live grow and shrink; a shrink below usage fails with
// disk_usage_above_limit and leaves the old limit and policy; the policy is
// lowered before the kernel limit on a shrink.
// AC: SPEC-0004 AC-49
func TestSetLimit(t *testing.T) {
	ctx := context.Background()
	m, q, _ := fixture(quota.ModeProjectQuota, 10*gib, 10*gib, 0)
	id := ids.New(ids.Server)
	if err := m.Create(ctx, id, 2*gib, ready); err != nil {
		t.Fatal(err)
	}
	policy := m.Identity(id, 2*gib).Policy
	q.used[id] = gib + 1
	if err := m.SetLimit(ctx, id, gib); !errors.Is(err, ErrUsageAboveLimit) {
		t.Fatal(err)
	}
	if b, _ := policy.Get(); b != 2*gib || q.limits[id] != 2*gib || m.Applied(id) != 2*gib {
		t.Fatal("shrink below usage changed something", b, q.limits[id])
	}
	if err := m.SetLimit(ctx, id, 9*gib+1); !errors.Is(err, ErrAllocationExceeded) {
		t.Fatal("growth over the allocation", err)
	}
	if err := m.SetLimit(ctx, id, 3*gib); err != nil {
		t.Fatal(err)
	}
	if b, host := policy.Get(); b != 3*gib || host || q.limits[id] != 3*gib {
		t.Fatal("grow", b, host)
	}
	if err := m.SetLimit(ctx, id, Unlimited); err != nil {
		t.Fatal(err)
	}
	if b, host := policy.Get(); b != fs.NoQuota || !host {
		t.Fatal("unlimited policy", b, host)
	}
}

// D7 with a real ledger: the physical check sees the other reservations on
// (dev, 0) and the provider inside the ledger's mutex. The amounts follow from
// the size of the filesystem, because the tests of other packages write and
// delete on it: what is free changes meanwhile, but is never more than that.
func TestAdmissionWithLedger(t *testing.T) {
	const reserve, limit = 1 << 20, 2 << 20
	ctx := context.Background()
	dir := t.TempDir()
	ledger := fs.NewLedger()
	q := newFakeQuota(quota.ModeProjectQuota)
	st := &memStore{repairs: map[string]string{}, settings: &daemonv1.NodeSettings{}}
	capacity, free, err := statfs(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := New(Config{Quota: q, Ledger: ledger, ServersDir: dir, Reserve: reserve, Store: st})
	ledger.SetCommitments(dir, m.Provider)
	a, b := ids.New(ids.Server), ids.New(ids.Server)
	admit := func(what string, want error) {
		t.Helper()
		if err := m.Admit(ctx, b, limit); !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", what, err, want)
		}
	}
	admit("nothing reserved", nil)
	r := ledger.Restore(dir, capacity)
	admit("another reservation of the whole disk", ErrReserveExceeded)
	r.Release()
	admit("the reservation released", nil)
	// A limit counts once, while it is set and after that: two thirds and one
	// sixth of the free space fit, two thirds twice do not.
	if err = m.Create(ctx, a, free/3*2, ready); err != nil {
		t.Fatal(err)
	}
	if r, err = ledger.Reserve(ctx, dir, reserve, free/6); err != nil {
		t.Fatal(err)
	}
	r.Release()
	// The unused limit of another server is reserved too. It is as large as the
	// allocation allows, so only the physical check can refuse here.
	r = ledger.Restore(dir, 1)
	defer r.Release()
	m.Track(a, capacity-reserve-limit)
	admit("the limit of another server", ErrReserveExceeded)
	m.Forget(a)
	admit("the other server is gone", nil)
}
