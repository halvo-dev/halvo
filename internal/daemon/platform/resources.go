package platform

import (
	"context"
	"log/slog"
	"math"
	"os"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Measurement budget of D66 and the scan concurrency of § 3.
var measureBudget = fs.ScanBudget{MaxEntries: 2000000, MaxDuration: 60 * time.Second}

const maxScans = 2

// scanner measures a data directory through fs (never following symlinks)
// with the measurement budget; at most two scans run at once per node.
func scanner(dirs *datadir.Manager, owner idmap.IDs, ledger *fs.Ledger) func(context.Context, string) (int64, error) {
	slots := make(chan struct{}, maxScans)
	return func(ctx context.Context, id string) (int64, error) {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		defer func() { <-slots }()
		root, err := fs.New(ctx, dirs.Mountpoint(id), fs.Config{QuotaBytes: math.MaxInt64, Options: fs.Options{Owner: fs.Owner{UID: owner.UID, GID: owner.GID}, MinFreeBytes: 1}, Ledger: ledger, ScanBudget: measureBudget})
		if err != nil {
			return 0, err
		}
		defer func() { _ = root.Close(context.WithoutCancel(ctx)) }()
		// Audit follow-up of TASK-0032 (F15): fs.New already reconciled
		// the usage with the measurement budget; a second full scan would
		// double the time per server.
		if known, used, _ := root.UsageState(); known {
			return used, nil
		}
		return root.DiskUsage(ctx)
	}
}

// measureRound measures every running server concurrently within one round
// deadline that includes the wait for a scan slot (F15): a slow tree delays
// no other server beyond the round, and a server that cannot be sampled in
// time is observed as unknown (fail closed, § 3). stop is called for every
// server the table says to stop.
func measureRound(ctx context.Context, ids []string, budget time.Duration, measure func(context.Context, string) bool, stop func(string)) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			if measure(ctx, id) {
				stop(id)
			}
		})
	}
	wg.Wait()
}

// diskFields are the disk figures of a resource report (§ 12).
func diskFields(dirs *datadir.Manager) server.DiskFields {
	return func(ctx context.Context, id string) (*uint64, uint64, daemonv1.DiskState, daemonv1.DiskSource, time.Time) {
		d := dirs.Disk(ctx, id)
		var used *uint64
		if d.Known {
			u := uint64(max(d.Used, 0))
			used = &u
		}
		quota := uint64(0)
		if d.Quota > 0 {
			quota = uint64(d.Quota)
		}
		state := map[datadir.DiskState]daemonv1.DiskState{datadir.DiskOK: daemonv1.DiskState_DISK_STATE_OK, datadir.DiskWarning: daemonv1.DiskState_DISK_STATE_WARNING, datadir.DiskExceeded: daemonv1.DiskState_DISK_STATE_EXCEEDED}[d.State]
		if state == daemonv1.DiskState_DISK_STATE_UNSPECIFIED {
			state = daemonv1.DiskState_DISK_STATE_UNKNOWN
		}
		source := daemonv1.DiskSource_DISK_SOURCE_UNSPECIFIED
		if state != daemonv1.DiskState_DISK_STATE_UNKNOWN {
			source = daemonv1.DiskSource_DISK_SOURCE_SCAN
			if d.FromQuota {
				source = daemonv1.DiskSource_DISK_SOURCE_QUOTA
			}
		}
		return used, quota, state, source, d.MeasuredAt
	}
}

func quotaModeProto(m quota.Mode) daemonv1.DiskQuotaMode {
	switch m {
	case quota.ModeProjectQuota:
		return daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA
	case quota.ModeProjectQuotaWithoutUserns:
		return daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA_WITHOUT_USERNS
	}
	return daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_MEASURED
}

var migrationPhases = map[string]daemonv1.MigrationPhase{
	"detected": daemonv1.MigrationPhase_MIGRATION_PHASE_DETECTED, "stopping": daemonv1.MigrationPhase_MIGRATION_PHASE_STOPPING, "source_mounted": daemonv1.MigrationPhase_MIGRATION_PHASE_SOURCE_MOUNTED,
	"sized": daemonv1.MigrationPhase_MIGRATION_PHASE_SIZED, "staged": daemonv1.MigrationPhase_MIGRATION_PHASE_STAGED, "copying": daemonv1.MigrationPhase_MIGRATION_PHASE_COPYING,
	"verifying": daemonv1.MigrationPhase_MIGRATION_PHASE_VERIFYING, "quiescing": daemonv1.MigrationPhase_MIGRATION_PHASE_QUIESCING, "exchanging": daemonv1.MigrationPhase_MIGRATION_PHASE_EXCHANGING,
	"finalizing": daemonv1.MigrationPhase_MIGRATION_PHASE_FINALIZING, "switched": daemonv1.MigrationPhase_MIGRATION_PHASE_SWITCHED, "awaiting_start": daemonv1.MigrationPhase_MIGRATION_PHASE_AWAITING_START,
	"removing_image": daemonv1.MigrationPhase_MIGRATION_PHASE_REMOVING_IMAGE, "done": daemonv1.MigrationPhase_MIGRATION_PHASE_DONE, "failed": daemonv1.MigrationPhase_MIGRATION_PHASE_FAILED,
}

// migrationStatus is the bounded MigrationStatus of D60 (only not-done ones).
func migrationStatus(ctx context.Context, db *store.Store) []*daemonv1.MigrationStatus {
	rows, err := db.Migrations(ctx)
	if err != nil {
		return nil
	}
	var out []*daemonv1.MigrationStatus
	for id, m := range rows {
		if m.Phase == "done" || len(out) >= server.MaxApplied {
			continue
		}
		s := &daemonv1.MigrationStatus{ServerId: id, Phase: migrationPhases[m.Phase], BytesDone: uint64(max(m.BytesDone, 0)), UpdatedAt: timestamppb.New(m.UpdatedAt)}
		if m.BytesTotal > 0 {
			total := uint64(m.BytesTotal)
			s.BytesTotal = &total
			s.ProgressPermille = uint32(min(uint64(max(m.BytesDone, 0))*1000/total, 1000))
		}
		if m.Phase == "failed" {
			s.ErrorCode = m.ErrorCode
		}
		out = append(out, s)
	}
	return out
}

// nodeResources is the node part of a resource report (§ 12).
func nodeResources(dirs *datadir.Manager, db *store.Store) func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
	return func(ctx context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
		n := &daemonv1.NodeResources{ReserveMonitorTripped: dirs.ReserveTripped()}
		proc := os.DirFS("/proc")
		if b, err := resources.ReadBounded(proc, "pressure/cpu"); err == nil {
			if p, err := resources.ParsePSI(b); err == nil {
				n.CpuPressureAvg10Permille, n.CpuPressureAvg60Permille = p.Avg10, p.Avg60
			}
		}
		if b, err := resources.ReadBounded(proc, "meminfo"); err == nil {
			if total, avail, err := resources.ParseMeminfo(b); err == nil {
				// SPEC-0014 D57: the total for the node charts.
				n.MemoryAvailableBytes, n.MemoryTotalBytes = avail, total
			}
		}
		if capacity, free, committed, err := dirs.Capacity(ctx); err == nil {
			n.DataCapacityBytes, n.DataFreeBytes, n.DataCommittedBytes = uint64(max(capacity, 0)), uint64(max(free, 0)), uint64(max(committed, 0))
		}
		return n, migrationStatus(ctx, db)
	}
}

// sampleRoundTimeout bounds one sampler round (DAEMON-05): a Docker
// inventory that stalls is canceled at the deadline, and the next round
// starts on time.
const sampleRoundTimeout = server.SampleInterval

// monitors runs the 10 s sampler (cgroups, OOM, reconciler, pool), the
// reserve monitor (§ 2) and the measurement (§ 3, every
// --disk-check-interval) until ctx ends. The reserve monitor has its own
// loop, so a stalled sampler never delays the reserve stop (DAEMON-05).
func monitors(ctx context.Context, wg *sync.WaitGroup, monitor *server.Monitor, manager *server.Manager, dirs *datadir.Manager, interval time.Duration, logger *slog.Logger) {
	wg.Go(func() { sampleLoop(ctx, server.SampleInterval, sampleRoundTimeout, monitor.Tick) })
	wg.Go(func() {
		reserveLoop(ctx, server.SampleInterval, reserveMonitor{
			check:     dirs.CheckReserve,
			running:   manager.Running,
			unlimited: dirs.Unlimited,
			stop: func(ctx context.Context, id string) {
				logger.Warn("data filesystem below the reserve; stopping an unlimited-disk server", "server_id", id)
				_ = manager.InternalStop(ctx, id, "internal-stop:reserve:")
			},
		})
	})
	if !dirs.Measured() {
		return
	}
	wg.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			measureRound(ctx, manager.Running(), measureBudget.MaxDuration, dirs.MeasureOnce, func(id string) {
				logger.Warn("data directory above its quota; stopping the server", "server_id", id)
				_ = manager.InternalStop(ctx, id, "internal-stop:disk:")
			})
		}
	})
}

// sampleLoop runs tick every interval, each round under its own deadline.
func sampleLoop(ctx context.Context, interval, timeout time.Duration, tick func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		round, cancel := context.WithTimeout(ctx, timeout)
		tick(round)
		cancel()
	}
}

// reserveMonitor is what the reserve loop needs from the data directories
// and the server manager.
type reserveMonitor struct {
	check     func() (bool, error)
	running   func() []string
	unlimited func() []string
	stop      func(ctx context.Context, id string)
}

// reserveLoop checks the reserve every interval and stops the running
// unlimited-disk servers while it is tripped (§ 2).
func reserveLoop(ctx context.Context, interval time.Duration, m reserveMonitor) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		tripped, err := m.check()
		if err != nil || !tripped {
			continue
		}
		running := map[string]bool{}
		for _, id := range m.running() {
			running[id] = true
		}
		for _, id := range m.unlimited() {
			if running[id] {
				m.stop(ctx, id)
			}
		}
	}
}

// updateStorage is the disk side of UpdateResources on the data-directory
// manager (§ 17) and the migration retry of D66.
type updateStorage struct {
	dirs  *datadir.Manager
	db    *store.Store
	retry func()
}

func (u updateStorage) SetLimit(ctx context.Context, id string, limit int64) error {
	return u.dirs.SetLimit(ctx, id, limit)
}
func (u updateStorage) Applied(id string) int64 { return u.dirs.Applied(id) }
func (u updateStorage) Identity(id string, limit int64) (int64, bool) {
	return u.dirs.Identity(id, limit).Policy.Get()
}
func (u updateStorage) SetPolicy(id string, quota int64, host bool) {
	u.dirs.Identity(id, quota).Policy.Set(quota, host)
}
func (u updateStorage) Blocked(id string) string { return string(u.dirs.Blocked(id)) }

// RetryMigration stores the new limit for an unfinished migration and
// schedules its retry (a raised quota fixes disk_usage_above_limit, D47).
func (u updateStorage) RetryMigration(id string, limit int64) {
	ctx := context.Background()
	m, err := u.db.Migration(ctx, id)
	if err != nil || m == nil {
		return
	}
	m.DiskBytes = limit
	if m.Phase == "failed" {
		m.Phase, m.ErrorCode = "detected", ""
	}
	if u.db.SetMigration(ctx, id, m) == nil {
		u.dirs.Track(id, limit)
		if u.retry != nil {
			u.retry()
		}
	}
}
