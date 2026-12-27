package infra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/infra/store"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Node resource facts and settings (SPEC-0004 D42, D46, D48, D50, D60, D69).

// Limits of the SPEC-0004 node facts (§ Limits, S-07).
const (
	MaxChecks         = 32
	MaxCores          = 256
	MaxLogicalPerCore = 8
	MaxMigrations     = 100
	// MinNodeMemoryMiB is the minimum supported node RAM (D69).
	MinNodeMemoryMiB = 2048
	// ReportInterval: more than one resource report per node within it is
	// dropped (S-07, § Behavior 12).
	ReportInterval = 10 * time.Second
	// DefaultDiskReserveBytes is the daemon's default --disk-reserve. The
	// contract does not report a node's reserve, so the panel's disk
	// pre-check and Node.allocation use the default (TASK-0033 decision).
	DefaultDiskReserveBytes = 1 << 30
)

// Node setting defaults and bounds (§ Limits).
const (
	DefaultMemoryReserveMiB    = 1024
	MinMemoryReserveMiB        = 512
	MaxMemoryReserveMiB        = 1048576
	MaxOverallocationPercent   = 1000
	DefaultReservedSharedCores = 1
)

// ErrHostRequirement refuses an enrollment of a node below the host
// requirements (node RAM < 2048 MiB, D69).
var ErrHostRequirement = errors.New("infra: host requirement failed")

// Check is one doctor check of a node (NodeCheck). FirewallManager and
// FirewallBlockedPorts are set only on the firewall check with status
// warning (TASK-0240); the stored JSON omits them otherwise.
type Check struct {
	ID                   string `json:"id"`
	Status               string `json:"status"`
	FirewallManager      string `json:"firewall_manager,omitempty"`
	FirewallBlockedPorts []int  `json:"firewall_blocked_ports,omitempty"`
}

// Equal reports whether c and o are the same check result.
func (c Check) Equal(o Check) bool {
	return c.ID == o.ID && c.Status == o.Status && c.FirewallManager == o.FirewallManager && slices.Equal(c.FirewallBlockedPorts, o.FirewallBlockedPorts)
}

// Core is one physical core of the node's topology (CpuCore).
type Core struct {
	Index       int   `json:"index"`
	LogicalCPUs []int `json:"logical_cpus"`
}

// Migration is one MigrationStatus (D60); ErrorCode is a catalog code.
type Migration struct {
	ServerID         string    `json:"server_id"`
	Phase            string    `json:"phase"`
	ProgressPermille int       `json:"progress_permille"`
	BytesDone        uint64    `json:"bytes_done"`
	BytesTotal       *uint64   `json:"bytes_total"`
	ErrorCode        *string   `json:"error_code"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// Facts are the SystemInfo facts of a v1.3 Hello. The caller has validated
// them (enums known, at most 32 checks with unique IDs, at most 256 cores
// numbered 0…n−1 without gaps with 1–8 logical CPUs each).
type Facts struct {
	DiskQuotaMode          string
	UserlandProxy          string
	TransparentHugePages   string
	CPUBurstSupported      bool
	DockerDataRootSeparate *bool
	ServersDirSeparate     *bool
	LegacyVolumeCount      int32
	Checks                 []Check
	Cores                  []Core
	Migrations             []Migration
}

// Settings are a node's settings (NodeSettings).
type Settings struct {
	BackupUploadLimitKiB        int64
	BackupDownloadLimitKiB      int64
	BackupLocalMaxBytes         int64
	DiskOverallocationPercent   int32
	MemoryOverallocationPercent int32
	ReservedSharedCores         int32
	MemoryReserveMiB            int32
}

// Resources are a node's capacity, facts and settings as admission and the
// API need them.
type Resources struct {
	BackupsDir json.RawMessage
	NodeID     string
	// CPUCount and MemoryBytes are the last reported SystemInfo values; nil
	// when unknown.
	CPUCount    *int64
	MemoryBytes *int64
	// The SPEC-0004 facts; all nil (and the slices nil) before the first
	// Hello of a v1.3 daemon.
	DiskQuotaMode          *string
	UserlandProxy          *string
	TransparentHugePages   *string
	CPUBurstSupported      *bool
	DockerDataRootSeparate *bool
	ServersDirSeparate     *bool
	LegacyVolumeCount      *int32
	Checks                 []Check
	Cores                  []Core
	Migrations             []Migration
	Settings               Settings
	// SPEC-0005: SystemInfo 17–18 and the SFTP port of the last Hello (nil
	// before it) and the client auto-allocation range (nil until set).
	BridgeIPv6 *bool
	APIPort    *int32
	SftpPort   *int32
	// ListenerPorts are the ports of listeners the node may still use or
	// start to use after a change of its daemon settings.
	ListenerPorts  []int32
	AutoAllocation *AutoAllocation
}

// IPv6 reports whether the node's last Hello reported an IPv6 subnet on
// the Halvo network (D40).
func (r Resources) IPv6() bool { return r.BridgeIPv6 != nil && *r.BridgeIPv6 }

// MemoryMiB is the node RAM in MiB; 0 when unknown.
func (r Resources) MemoryMiB() int64 {
	if r.MemoryBytes == nil || *r.MemoryBytes <= 0 {
		return 0
	}
	return *r.MemoryBytes >> 20
}

// LogicalCPUs is the number of logical CPUs: from the topology, else the
// reported CPU count; 0 when unknown.
func (r Resources) LogicalCPUs() int {
	if len(r.Cores) > 0 {
		n := 0
		for _, c := range r.Cores {
			n += len(c.LogicalCPUs)
		}
		return n
	}
	if r.CPUCount != nil && *r.CPUCount > 0 && *r.CPUCount < 1<<16 {
		return int(*r.CPUCount)
	}
	return 0
}

// ThreadsPerCore is the largest number of logical CPUs of one core; 1
// without a topology.
func (r Resources) ThreadsPerCore() int {
	n := 1
	for _, c := range r.Cores {
		n = max(n, len(c.LogicalCPUs))
	}
	return n
}

// Core returns the topology entry of index.
func (r Resources) Core(index int) (Core, bool) {
	for _, c := range r.Cores {
		if c.Index == index {
			return c, true
		}
	}
	return Core{}, false
}

func decodeJSON[T any](b []byte) []T {
	if b == nil {
		return nil
	}
	var out []T
	if json.Unmarshal(b, &out) != nil || out == nil {
		return []T{}
	}
	return out
}

func encodeJSON(v any) []byte {
	b, _ := json.Marshal(v) //nolint:errchkjson // plain structs
	return b
}

// NodeResources reads a node's capacity, facts and settings through dbtx
// (the caller's transaction when it holds the node row).
func (s *Service) NodeResources(ctx context.Context, dbtx db.DBTX, nodeID string) (Resources, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	if !ids.Valid(ids.Node, nodeID) {
		return Resources{}, ErrNodeNotFound
	}
	r, err := store.New(dbtx).NodeResources(ctx, nodeID)
	if db.IsNoRows(err) {
		return Resources{}, ErrNodeNotFound
	}
	if err != nil {
		return Resources{}, fmt.Errorf("infra: node resources: %w", err)
	}
	res := Resources{
		NodeID: r.ID, CPUCount: r.CpuCount, MemoryBytes: r.MemoryBytes,
		DiskQuotaMode: r.DiskQuotaMode, UserlandProxy: r.UserlandProxy, TransparentHugePages: r.TransparentHugePages,
		CPUBurstSupported: r.CpuBurstSupported, DockerDataRootSeparate: r.DockerDataRootSeparate,
		ServersDirSeparate: r.ServersDirSeparate, LegacyVolumeCount: r.LegacyVolumeCount,
		Checks: decodeJSON[Check](r.Checks), Cores: decodeJSON[Core](r.CpuCores), Migrations: decodeJSON[Migration](r.Migrations),
		Settings: Settings{
			DiskOverallocationPercent: r.DiskOverallocationPercent, MemoryOverallocationPercent: r.MemoryOverallocationPercent,
			ReservedSharedCores: r.ReservedSharedCores, MemoryReserveMiB: r.MemoryReserveMib,
		},
		BridgeIPv6: r.BridgeIpv6, APIPort: r.ApiPort, SftpPort: r.SftpPort,
	}
	if r.AutoAllocationPortStart != nil && r.AutoAllocationPortEnd != nil {
		res.AutoAllocation = &AutoAllocation{Enabled: r.AutoAllocationEnabled, PortStart: *r.AutoAllocationPortStart, PortEnd: *r.AutoAllocationPortEnd}
	}
	var listeners, open []byte
	if err := dbtx.QueryRow(ctx, `SELECT backup_upload_limit_kib,backup_download_limit_kib,backup_local_max_bytes,backups_dir,coalesce(d.listeners,'{}'),coalesce(d.open_listeners,'[]')
FROM infra.nodes n LEFT JOIN infra.node_daemon_settings d ON d.node_id=n.id WHERE n.id=$1`, nodeID).Scan(&res.Settings.BackupUploadLimitKiB, &res.Settings.BackupDownloadLimitKiB, &res.Settings.BackupLocalMaxBytes, &res.BackupsDir, &listeners, &open); err != nil {
		return Resources{}, err
	}
	if res.ListenerPorts, err = nodesettings.DaemonPorts(listeners, open, s.Now()); err != nil {
		return Resources{}, err
	}
	return res, nil
}

// recordFacts stores the facts of a v1.3 Hello inside the Hello
// transaction. Node RAM below MinNodeMemoryMiB marks the memory check
// failed (D69).
func (s *Service) recordFacts(ctx context.Context, tx pgx.Tx, nodeID string, memoryBytes uint64, f Facts) error {
	checks := make([]Check, 0, len(f.Checks)+1)
	memSeen := false
	low := memoryBytes>>20 < MinNodeMemoryMiB
	for _, c := range f.Checks {
		if c.ID == "memory" {
			memSeen = true
			if low {
				c.Status = "failed"
			}
		}
		checks = append(checks, c)
	}
	if low && !memSeen {
		checks = append(checks, Check{ID: "memory", Status: "failed"})
	}
	cores := f.Cores
	if cores == nil {
		cores = []Core{}
	}
	migrations := f.Migrations
	if migrations == nil {
		migrations = []Migration{}
	}
	return store.New(tx).RecordFacts(ctx, store.RecordFactsParams{
		ID: nodeID, DiskQuotaMode: &f.DiskQuotaMode, UserlandProxy: &f.UserlandProxy,
		TransparentHugePages: &f.TransparentHugePages, CpuBurstSupported: &f.CPUBurstSupported,
		DockerDataRootSeparate: f.DockerDataRootSeparate, ServersDirSeparate: f.ServersDirSeparate,
		LegacyVolumeCount: &f.LegacyVolumeCount, Checks: encodeJSON(checks), CpuCores: encodeJSON(cores),
		Migrations: encodeJSON(migrations),
	})
}

// SetMigrations stores the running migrations of a resource report.
func (s *Service) SetMigrations(ctx context.Context, tx pgx.Tx, nodeID string, m []Migration) error {
	if m == nil {
		m = []Migration{}
	}
	return store.New(tx).SetNodeMigrations(ctx, store.SetNodeMigrationsParams{ID: nodeID, Migrations: encodeJSON(m)})
}

// SetSettings stores a node's settings; the caller holds the node row and
// has validated them.
func (s *Service) SetSettings(ctx context.Context, tx pgx.Tx, nodeID string, st Settings) error {
	if err := store.New(tx).SetNodeSettings(ctx, store.SetNodeSettingsParams{
		ID: nodeID, DiskOverallocationPercent: st.DiskOverallocationPercent,
		MemoryOverallocationPercent: st.MemoryOverallocationPercent, ReservedSharedCores: st.ReservedSharedCores,
		MemoryReserveMib: st.MemoryReserveMiB,
	}); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE infra.nodes SET backup_upload_limit_kib=$2,backup_download_limit_kib=$3,backup_local_max_bytes=$4 WHERE id=$1`, nodeID, st.BackupUploadLimitKiB, st.BackupDownloadLimitKiB, st.BackupLocalMaxBytes)
	return err
}

// ValidateSettings checks node settings against the node (§ Behavior 18,
// D50): overallocations 0–1000; reserved_shared_cores 1 – physical cores
// (unknown topology: only 1); memory_reserve_mib 512 – node RAM − 1024
// (unknown RAM: only 1024). Field errors point into NodeSettingsUpdate.
func ValidateSettings(st Settings, r Resources) error {
	var f []problem.FieldError
	bad := func(p string) { f = append(f, problem.Field(p, apierrors.ValidationFailed)) }
	if st.DiskOverallocationPercent < 0 || st.DiskOverallocationPercent > MaxOverallocationPercent {
		bad("/disk_overallocation_percent")
	}
	if st.MemoryOverallocationPercent < 0 || st.MemoryOverallocationPercent > MaxOverallocationPercent {
		bad("/memory_overallocation_percent")
	}
	maxCores := int32(1)
	if n := len(r.Cores); n > 0 {
		maxCores = int32(n) //nolint:gosec // ≤ 256
	}
	if st.ReservedSharedCores < 1 || st.ReservedSharedCores > maxCores {
		bad("/reserved_shared_cores")
	}
	if ram := r.MemoryMiB(); ram == 0 {
		if st.MemoryReserveMiB != DefaultMemoryReserveMiB {
			bad("/memory_reserve_mib")
		}
	} else if st.MemoryReserveMiB < MinMemoryReserveMiB || int64(st.MemoryReserveMiB) > ram-1024 {
		bad("/memory_reserve_mib")
	}
	if st.BackupUploadLimitKiB < 0 || st.BackupUploadLimitKiB > 10000000 {
		bad("/backup_upload_limit_kib")
	}
	if st.BackupDownloadLimitKiB < 0 || st.BackupDownloadLimitKiB > 10000000 {
		bad("/backup_download_limit_kib")
	}
	if st.BackupLocalMaxBytes != 0 && st.BackupLocalMaxBytes < 1<<30 {
		bad("/backup_local_max_bytes")
	}
	if len(f) > 0 {
		return problem.Validation(f...)
	}
	return nil
}

// Usage is the latest NodeResources sample of a node (NodeUsage).
type Usage struct {
	SampledAt             time.Time
	CPUPressureAvg10      int32 // permille
	CPUPressureAvg60      int32 // permille
	MemoryAvailableBytes  int64
	DataCapacityBytes     int64
	DataFreeBytes         int64
	DataCommittedBytes    int64
	ReserveMonitorTripped bool
}

// RecordUsage stores the node part of a resource report inside the
// caller's transaction (which holds the node row). It reports false, and
// changes nothing, when the node's last accepted report is younger than
// ReportInterval (S-07) or the sample is not newer than the stored one.
func (s *Service) RecordUsage(ctx context.Context, tx pgx.Tx, nodeID string, u Usage) (bool, error) {
	q := store.New(tx)
	now := s.clock.Now()
	last, err := q.LockUsage(ctx, nodeID)
	switch {
	case db.IsNoRows(err):
	case err != nil:
		return false, fmt.Errorf("infra: lock usage: %w", err)
	case now.Sub(last.ReceivedAt) < ReportInterval, !u.SampledAt.After(last.SampledAt):
		return false, nil
	}
	if err := q.UpsertUsage(ctx, store.UpsertUsageParams{
		NodeID: nodeID, SampledAt: u.SampledAt, ReceivedAt: now, CpuPressureAvg10: u.CPUPressureAvg10,
		CpuPressureAvg60: u.CPUPressureAvg60, MemoryAvailableBytes: u.MemoryAvailableBytes,
		DataCapacityBytes: u.DataCapacityBytes, DataFreeBytes: u.DataFreeBytes, DataCommittedBytes: u.DataCommittedBytes,
		ReserveMonitorTripped: u.ReserveMonitorTripped,
	}); err != nil {
		return false, fmt.Errorf("infra: upsert usage: %w", err)
	}
	return true, nil
}

// GetUsage returns the latest usage sample of a node, nil if none.
func (s *Service) GetUsage(ctx context.Context, dbtx db.DBTX, nodeID string) (*Usage, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	r, err := store.New(dbtx).GetUsage(ctx, nodeID)
	if db.IsNoRows(err) {
		return nil, nil //nolint:nilnil // no sample yet
	}
	if err != nil {
		return nil, fmt.Errorf("infra: usage: %w", err)
	}
	return &Usage{
		SampledAt: r.SampledAt, CPUPressureAvg10: r.CpuPressureAvg10, CPUPressureAvg60: r.CpuPressureAvg60,
		MemoryAvailableBytes: r.MemoryAvailableBytes, DataCapacityBytes: r.DataCapacityBytes, DataFreeBytes: r.DataFreeBytes,
		DataCommittedBytes: r.DataCommittedBytes, ReserveMonitorTripped: r.ReserveMonitorTripped,
	}, nil
}
