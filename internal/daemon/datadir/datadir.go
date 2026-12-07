// Package datadir provides every server's data directory on the data
// filesystem (SPEC-0004 § Behavior 1–3, D1–D8, D40, D42, D56, D61, D64, D76):
// a plain directory <servers-dir>/<id> with a nosuid,nodev self bind mount and
// a kernel project quota (internal/daemon/quota), or the measured fallback.
// It replaces SPEC-0002's loop volumes (internal/daemon/volume is gone).
//
// The package owns the node's disk admission with overallocation (§ 2), the
// (device, 0) commitments provider of the shared fs.Ledger (D7), the live
// fs.QuotaPolicy and fs.RepairGate of each root identity (D56, D76), the
// pending quota repairs (D61), the measurement (§ 3) and the reserve monitor
// (§ 2). It never writes server files itself: repairs go through quota and
// fs, scans through fs.
package datadir

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Failure is a catalog code (contracts/errors.yaml).
type Failure string

func (f Failure) Error() string { return string(f) }
func (f Failure) Code() string  { return string(f) }

// Catalog codes of this package.
const (
	ErrStorageFailed      Failure = "storage_failed"
	ErrMigrationRequired  Failure = "storage_migration_required"
	ErrAllocationExceeded Failure = "disk_allocation_exceeded"
	ErrReserveExceeded    Failure = "disk_reserve_exceeded"
	ErrUsageAboveLimit    Failure = "disk_usage_above_limit"
	ErrRepairLimit        Failure = "quota_repair_limit_exceeded"
	ErrQuotaExceeded      Failure = "quota_exceeded"
	ErrNotReady           Failure = "server_not_ready"
	ErrProvisionTimeout   Failure = "provision_timeout"
)

// Unlimited is the limit of an unlimited-disk server (D40).
const Unlimited = quota.Unlimited

// Quota is the project-quota manager (*quota.Manager).
type Quota interface {
	Mode() quota.Mode
	Dir(id string) string
	Provision(ctx context.Context, id string, limit int64) error
	Verify(ctx context.Context, id string, limit int64) (quota.Status, error)
	Repair(ctx context.Context, id string, limit int64, gate *fs.RepairGate, budget fs.ScanBudget) error
	SetLimit(ctx context.Context, id string, limit int64) error
	Usage(ctx context.Context, id string) (used, limit int64, err error)
	Committed(ctx context.Context, quotas map[string]int64, exclude string) (int64, error)
	Stage(ctx context.Context, id string, limit int64) (string, error)
}

// Store persists pending repairs and reads the node settings (D48, D61).
type Store interface {
	SetQuotaRepair(ctx context.Context, serverID, deviations string) error
	QuotaRepairs(ctx context.Context) (map[string]string, error)
	NodeSettings(ctx context.Context) (*daemonv1.NodeSettings, error)
}

// Config configures a Manager.
type Config struct {
	Quota      Quota
	Ledger     *fs.Ledger
	ServersDir string
	// Reserve is --disk-reserve (R of § 2).
	Reserve int64
	Store   Store
	// Statfs returns capacity and free bytes of a directory's filesystem;
	// nil uses statfs(2).
	Statfs func(dir string) (capacity, free int64, err error)
	// RepairBudget bounds whole-tree repairs (--repair-max-entries,
	// --repair-max-duration; D76).
	RepairBudget fs.ScanBudget
	// Scan measures a data directory through fs with the measurement budget
	// (§ 3); nil skips the pre-start scan (tests).
	Scan func(ctx context.Context, id string) (int64, error)
	// Geometry returns the statfs magic and block size of a directory; nil
	// uses statfs(2) (the hard-mode slack of D78).
	Geometry func(dir string) (magic, blockSize int64)
	// Folio returns the page cache's largest folio in bytes (0 = unknown);
	// nil reads the PMD size from sysfs (the ext4 slack).
	Folio func() int64
	// GateWait is the writers' wait for a held repair gate (10 s, D61).
	GateWait time.Duration
	Logger   *slog.Logger
}

// Identity is the live state shared by every handle of one root identity.
type Identity struct {
	Policy *fs.QuotaPolicy
	Gate   *fs.RepairGate
}

// Manager is the data-directory manager of one node.
type Manager struct {
	cfg Config

	// admission is the daemon-wide disk admission lock: admissions, limit
	// changes and migrations' staging run under it (§ State machines).
	admission sync.Mutex

	mu         sync.Mutex
	limits     map[string]int64 // every known server's limit (Unlimited allowed)
	identities map[string]*Identity
	pending    map[string]string // quota_repair_pending deviations (D61)
	measured   map[string]*measurement
	tripped    map[string]bool // reserve monitor per data filesystem (one here)
	edquot     map[string]bool // EDQUOT latched by the daemon (D78)
	blocked    map[string]Failure
}

// New returns a Manager; Restore loads the pending repairs.
func New(cfg Config) *Manager {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.GateWait == 0 {
		cfg.GateWait = 10 * time.Second
	}
	if cfg.Statfs == nil {
		cfg.Statfs = statfs
	}
	return &Manager{cfg: cfg, limits: map[string]int64{}, identities: map[string]*Identity{}, pending: map[string]string{}, measured: map[string]*measurement{}, tripped: map[string]bool{}, edquot: map[string]bool{}, blocked: map[string]Failure{}}
}

// Limit is a spec's disk limit: Unlimited for unlimited disk (D40), else
// disk_bytes; 0 for an out-of-range value (the policy has refused it).
func Limit(s *daemonv1.ServerSpec) int64 { return resources.DiskLimit(s) }

func validLimit(limit int64) bool { return limit == Unlimited || limit > 0 }

// Mode is the node's quota mode.
func (m *Manager) Mode() quota.Mode { return m.cfg.Quota.Mode() }

// Hard reports a hard (kernel-enforced, project_quota*) mode.
func (m *Manager) Hard() bool { return m.cfg.Quota.Mode() != quota.ModeMeasured }

// Mountpoint is <servers-dir>/<id>; the D50 layout lives below it.
func (m *Manager) Mountpoint(id string) string { return m.cfg.Quota.Dir(id) }

// Restore loads the pending repairs (daemon start, before any root opens).
func (m *Manager) Restore(ctx context.Context) error {
	repairs, err := m.cfg.Store.QuotaRepairs(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	maps.Copy(m.pending, repairs)
	m.mu.Unlock()
	return nil
}

// Track records a known server's limit for admission and the provider
// (startup from the journal, and every applied change).
func (m *Manager) Track(id string, limit int64) {
	if !ids.Valid(ids.Server, id) || !validLimit(limit) {
		return
	}
	m.mu.Lock()
	m.limits[id] = limit
	m.mu.Unlock()
}

// RestoreLimit is the limit to restore at start (final review X3): in the
// project modes the kernel's enforced hard limit wins over the journaled one
// when they differ beyond the kernel's 1 KiB rounding (a crash between a
// kernel SetLimit and the next journal commit), so admission, the live
// policy and reporting never undercount a larger limit in force; without a
// readable kernel value, and in measured mode, the journaled one stays.
func (m *Manager) RestoreLimit(ctx context.Context, id string, journaled int64) int64 {
	if !m.Hard() || !validLimit(journaled) {
		return journaled
	}
	_, k, err := m.cfg.Quota.Usage(ctx, id)
	if err != nil {
		return journaled
	}
	kernel := k
	if k <= 0 {
		kernel = Unlimited
	}
	switch {
	case kernel == Unlimited && journaled == Unlimited:
		return journaled
	case kernel != Unlimited && journaled != Unlimited && (journaled+1023)/1024*1024 == kernel:
		return journaled
	}
	m.cfg.Logger.Warn("journaled disk limit differs from the kernel's; restoring the limit in force", "server_id", id, "journaled", journaled, "kernel", kernel)
	return kernel
}

// Forget drops a server (deleted).
func (m *Manager) Forget(id string) {
	m.mu.Lock()
	delete(m.limits, id)
	delete(m.measured, id)
	m.mu.Unlock()
}

// Block fails every storage path of id with code until Unblock (a loop
// volume migration that is not past switched, D47).
func (m *Manager) Block(id string, code Failure) {
	m.mu.Lock()
	m.blocked[id] = code
	m.mu.Unlock()
}

// Unblock lifts a Block.
func (m *Manager) Unblock(id string) {
	m.mu.Lock()
	delete(m.blocked, id)
	m.mu.Unlock()
}

func (m *Manager) isBlocked(id string) bool { return m.Blocked(id) != "" }

// Blocked returns the block code of id, or "".
func (m *Manager) Blocked(id string) Failure {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.blocked[id]
}

// policyValue is the fs policy of a limit (D40, D64): unlimited roots and
// every measured-mode root use the host account with the node reserve.
func (m *Manager) policyValue(limit int64) (int64, bool) {
	if limit == Unlimited {
		return fs.NoQuota, true
	}
	return limit, m.cfg.Quota.Mode() == quota.ModeMeasured
}

// Identity returns the shared policy and gate of id's root identity,
// creating them with limit; an existing policy is never changed here (live
// changes go through SetLimit, D56).
func (m *Manager) Identity(id string, limit int64) Identity {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.identities[id]; i != nil {
		return *i
	}
	bytes, host := m.policyValue(limit)
	i := &Identity{Policy: fs.NewQuotaPolicy(bytes, host), Gate: fs.NewRepairGate()}
	m.identities[id] = i
	return *i
}

func (m *Manager) setPolicy(id string, limit int64) {
	i := m.Identity(id, limit)
	bytes, host := m.policyValue(limit)
	i.Policy.Set(bytes, host)
}

// RepairPending reports D61's quota_repair_pending of id.
func (m *Manager) RepairPending(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pending[id] != ""
}

func (m *Manager) setPending(ctx context.Context, id string, deviations []string) error {
	text := strings.Join(deviations, ",")
	m.mu.Lock()
	old := m.pending[id]
	if text == "" {
		delete(m.pending, id)
	} else {
		m.pending[id] = text
	}
	m.mu.Unlock()
	if old == text {
		return nil
	}
	return m.cfg.Store.SetQuotaRepair(ctx, id, text)
}

// Create is the applying_volume phase of CreateServer (§ 1.3): admission
// (§ 2) and quota.Provision under the admission lock, then ready journals
// the record. It is idempotent: a resumed create admits only the growth over
// the limit already tracked for id.
func (m *Manager) Create(ctx context.Context, id string, limit int64, ready func() error) error {
	if !ids.Valid(ids.Server, id) || !validLimit(limit) {
		return ErrStorageFailed
	}
	if code := m.Blocked(id); code != "" {
		return code
	}
	m.admission.Lock()
	err := m.admitLocked(ctx, id, limit)
	if err == nil {
		err = m.cfg.Quota.Provision(ctx, id, limit)
		if err != nil {
			err = m.storageError(ctx, id, err)
		}
	}
	if err == nil {
		m.Track(id, limit)
	}
	m.admission.Unlock()
	if err != nil {
		return err
	}
	m.setPolicy(id, limit)
	return ready()
}

// Remount is the daemon-start Verify of a provisioned server (§ 1.1, D61):
// it never mutates; a deviation becomes quota_repair_pending (repaired at
// the next start). Only a foreign project fails the server.
func (m *Manager) Remount(ctx context.Context, id string, limit int64) error {
	if !validLimit(limit) {
		return ErrStorageFailed
	}
	limit = m.RestoreLimit(ctx, id, limit)
	m.Track(id, limit)
	m.setPolicy(id, limit)
	if m.isBlocked(id) {
		return nil // the migration owns the directory until switched
	}
	st, err := m.cfg.Quota.Verify(ctx, id, limit)
	if err != nil {
		m.cfg.Logger.Error("data directory verification failed", "server_id", id, "error", err.Error())
		return ErrStorageFailed
	}
	if hasDeviation(st, "foreign_project") {
		m.cfg.Logger.Error("data directory carries a foreign project; nothing is changed", "server_id", id)
		return ErrStorageFailed
	}
	if err = m.setPending(ctx, id, st.Deviations); err != nil {
		return err
	}
	if !st.OK {
		m.cfg.Logger.Warn("data directory deviates; repaired at the next start", "server_id", id, "deviations", strings.Join(st.Deviations, ","))
	}
	return nil
}

func hasDeviation(st quota.Status, d string) bool {
	for _, x := range st.Deviations {
		if x == d {
			return true
		}
	}
	return false
}

// Prepare is the storage step of a start (`configuring`, § 1.5, D61, D76):
// the server is stopped. Verify, then Repair when anything deviates — and
// unconditionally over the whole tree in project_quota_without_userns —
// holding the identity's repair gate; then the live policy is set.
func (m *Manager) Prepare(ctx context.Context, id string, limit int64) error {
	if !validLimit(limit) {
		return ErrStorageFailed
	}
	if code := m.Blocked(id); code != "" {
		return code
	}
	m.Track(id, limit)
	st, err := m.cfg.Quota.Verify(ctx, id, limit)
	if err != nil {
		return m.storageError(ctx, id, err)
	}
	if hasDeviation(st, "foreign_project") {
		return ErrStorageFailed
	}
	if !st.OK || m.cfg.Quota.Mode() == quota.ModeProjectQuotaWithoutUserns {
		i := m.Identity(id, limit)
		if err = m.cfg.Quota.Repair(ctx, id, limit, i.Gate, m.cfg.RepairBudget); err != nil {
			return m.storageError(ctx, id, err)
		}
	}
	if err = m.setPending(ctx, id, nil); err != nil {
		return err
	}
	m.setPolicy(id, limit)
	// § 3: before every start a scan runs in the measured modes; exceeded
	// refuses the start before any container effect.
	if scan := m.scanner(); m.Measured() && scan != nil {
		used, err := scan(ctx, id)
		if m.Observe(id, limit, used, err, time.Now().UTC()) {
			return ErrQuotaExceeded
		}
	}
	return m.StartAllowed(id, limit)
}

// Check is the root registry's non-mutating check (§ 1.9): an unfinished
// migration answers storage_migration_required, a missing directory
// server_not_ready, a foreign project storage_failed.
func (m *Manager) Check(ctx context.Context, id string, limit int64) error {
	if code := m.Blocked(id); code != "" {
		return code
	}
	if !validLimit(limit) {
		return ErrNotReady
	}
	st, err := m.cfg.Quota.Verify(ctx, id, limit)
	if err != nil {
		return ErrStorageFailed
	}
	switch {
	case hasDeviation(st, "missing"):
		return ErrNotReady
	case hasDeviation(st, "foreign_project"):
		return ErrStorageFailed
	}
	return nil
}

// storageError maps quota errors to catalog codes; details stay in the log.
func (m *Manager) storageError(ctx context.Context, id string, err error) error {
	var f Failure
	switch {
	case errors.As(err, &f):
		return f
	case errors.Is(err, quota.ErrRepairLimit):
		return ErrRepairLimit
	case errors.Is(err, quota.ErrUsageAboveLimit):
		return ErrUsageAboveLimit
	case ctx.Err() != nil:
		return ErrProvisionTimeout
	}
	m.cfg.Logger.Error("data directory operation failed", "server_id", id, "error", err.Error())
	return ErrStorageFailed
}

// settings returns the last received node settings (zero values without).
func (m *Manager) overallocation(ctx context.Context) int64 {
	s, err := m.cfg.Store.NodeSettings(ctx)
	if err != nil || s == nil {
		return 0
	}
	return int64(min(s.GetDiskOverallocationPercent(), 1000))
}

// SetScan installs the measurement scanner after the layout exists
// (platform wiring order).
func (m *Manager) SetScan(scan func(ctx context.Context, id string) (int64, error)) {
	m.mu.Lock()
	m.cfg.Scan = scan
	m.mu.Unlock()
}

// scanner returns the installed scanner.
func (m *Manager) scanner() func(ctx context.Context, id string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg.Scan
}

// Stage creates the migration staging directory with the server's project
// and limit (quota.Stage, D57), under the admission lock.
func (m *Manager) Stage(ctx context.Context, id string, limit int64) (string, error) {
	m.admission.Lock()
	defer m.admission.Unlock()
	return m.cfg.Quota.Stage(ctx, id, limit)
}
