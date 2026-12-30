package servers

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Applied resources, start outcomes, exit reasons and resource reports
// (SPEC-0004 D15, D19, D24, D54, D60, D74). Every function runs in the
// caller's NodeLink transaction, bound to the authenticated node and its
// epoch; entries about another node's servers change nothing (S-04).

// Limits of the reported data (§ Limits, S-07).
const (
	MaxReportBytes     = 64 << 10
	MaxReportServers   = 100
	MaxAppliedPerHello = 100
	MaxStartArgv       = 128
	MaxStartArgvBytes  = 16 << 10
	MaxCpuset          = 512
	// MaxOutcomeFields bounds each field set of a ResourceUpdateOutcome
	// (node_link.proto).
	MaxOutcomeFields = 5
)

var hexHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

var cpuModes = map[daemonv1.CpuMode]string{
	daemonv1.CpuMode_CPU_MODE_SHARED:    CPUShared,
	daemonv1.CpuMode_CPU_MODE_DEDICATED: CPUDedicated,
}

// QuotaModes maps DiskQuotaMode.
var QuotaModes = map[daemonv1.DiskQuotaMode]string{
	daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA:                "project_quota",
	daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA_WITHOUT_USERNS: "project_quota_without_userns",
	daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_MEASURED:                     "measured",
}

// MigrationPhases maps MigrationPhase (UNSPECIFIED: none).
var MigrationPhases = map[daemonv1.MigrationPhase]string{
	daemonv1.MigrationPhase_MIGRATION_PHASE_DETECTED: "detected", daemonv1.MigrationPhase_MIGRATION_PHASE_STOPPING: "stopping",
	daemonv1.MigrationPhase_MIGRATION_PHASE_SOURCE_MOUNTED: "source_mounted", daemonv1.MigrationPhase_MIGRATION_PHASE_SIZED: "sized",
	daemonv1.MigrationPhase_MIGRATION_PHASE_STAGED: "staged", daemonv1.MigrationPhase_MIGRATION_PHASE_COPYING: "copying",
	daemonv1.MigrationPhase_MIGRATION_PHASE_VERIFYING: "verifying", daemonv1.MigrationPhase_MIGRATION_PHASE_QUIESCING: "quiescing",
	daemonv1.MigrationPhase_MIGRATION_PHASE_EXCHANGING: "exchanging", daemonv1.MigrationPhase_MIGRATION_PHASE_FINALIZING: "finalizing",
	daemonv1.MigrationPhase_MIGRATION_PHASE_SWITCHED: "switched", daemonv1.MigrationPhase_MIGRATION_PHASE_AWAITING_START: "awaiting_start",
	daemonv1.MigrationPhase_MIGRATION_PHASE_REMOVING_IMAGE: "removing_image", daemonv1.MigrationPhase_MIGRATION_PHASE_DONE: "done",
	daemonv1.MigrationPhase_MIGRATION_PHASE_FAILED: "failed",
}

// exitReasons maps the ExitReason values that servers.last_exit_reason can
// store.
var exitReasons = map[daemonv1.ExitReason]string{
	daemonv1.ExitReason_EXIT_REASON_EXITED:               "exited",
	daemonv1.ExitReason_EXIT_REASON_OOM_KILLED:           "out_of_memory",
	daemonv1.ExitReason_EXIT_REASON_STOPPED:              "stopped",
	daemonv1.ExitReason_EXIT_REASON_KILLED:               "killed",
	daemonv1.ExitReason_EXIT_REASON_DISK_QUOTA_EXCEEDED:  "disk_quota_exceeded",
	daemonv1.ExitReason_EXIT_REASON_DISK_RESERVE_REACHED: "disk_reserve_reached",
	// SPEC-0013 D6, D32(1): a macvlan server stopped by the guard quarantine.
	daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED: "network_guard_failed",
	// SPEC-0017 D3: a host server that held a port of the daemon itself.
	daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT: "port_conflict",
}

func validTS(ts interface{ IsValid() bool }, set bool) bool { return !set || ts.IsValid() }

// ValidateApplied checks one AppliedResources without state.
func ValidateApplied(a *daemonv1.AppliedResources) error {
	_, mode := cpuModes[a.GetCpuMode()]
	_, quota := QuotaModes[a.GetDiskQuotaMode()]
	_, phase := MigrationPhases[a.GetMigrationPhase()]
	switch {
	case !mode, !quota, !phase && a.GetMigrationPhase() != daemonv1.MigrationPhase_MIGRATION_PHASE_UNSPECIFIED,
		len(a.GetCpuset()) > MaxCpuset, a.GetCpuPercent() > MaxCPU, len(a.GetContainerId()) > 64,
		a.GetConfigHash() != "" && !hexHash.MatchString(a.GetConfigHash()),
		!validTS(a.GetContainerStartedAt(), a.GetContainerStartedAt() != nil):
		return ErrInvalidMessage
	}
	return nil
}

// ValidateMigration checks one MigrationStatus without state.
func ValidateMigration(m *daemonv1.MigrationStatus) error {
	_, phase := MigrationPhases[m.GetPhase()]
	if !phase || m.GetProgressPermille() > 1000 || !validTS(m.GetUpdatedAt(), m.GetUpdatedAt() != nil) {
		return ErrInvalidMessage
	}
	if c := m.GetErrorCode(); c != "" {
		if _, known := apierrors.Describe(apierrors.Code(c)); !known {
			return ErrInvalidMessage
		}
	}
	return nil
}

// ValidateStartOutcome checks a StartOutcome (D24 bounds).
func ValidateStartOutcome(o *daemonv1.StartOutcome) error {
	total := 0
	for _, a := range o.GetEffectiveArgv() {
		total += len(a)
	}
	if len(o.GetEffectiveArgv()) > MaxStartArgv || total > MaxStartArgvBytes || len(o.GetCpuset()) > MaxCpuset {
		return ErrInvalidMessage
	}
	if p := o.GetJvm(); p != nil {
		switch p.GetProfile() {
		case "", "g1-aikar", "g1-aikar-large", "zgc":
		default:
			return ErrInvalidMessage
		}
		if p.GetJavaMajor() < 8 || p.GetJavaMajor() > 99 || p.GetActiveProcessorCount() < 1 || p.GetProfilesVersion() < 1 {
			return ErrInvalidMessage
		}
	}
	if a := o.GetApplied(); a != nil {
		return ValidateApplied(a)
	}
	return nil
}

// ValidateUpdateOutcome checks a ResourceUpdateOutcome.
func ValidateUpdateOutcome(o *daemonv1.ResourceUpdateOutcome) error {
	// The contract bounds each field set: at most five entries, no
	// duplicates (S-07; audit follow-up of TASK-0033, F13).
	for _, set := range [][]daemonv1.ResourceField{o.GetAppliedLive(), o.GetOnRestart()} {
		if len(set) > MaxOutcomeFields {
			return ErrInvalidMessage
		}
		seen := map[daemonv1.ResourceField]bool{}
		for _, f := range set {
			if f == daemonv1.ResourceField_RESOURCE_FIELD_UNSPECIFIED || daemonv1.ResourceField_name[int32(f)] == "" || seen[f] {
				return ErrInvalidMessage
			}
			seen[f] = true
		}
	}
	if a := o.GetApplied(); a != nil {
		return ValidateApplied(a)
	}
	return nil
}

func appliedFrom(a *daemonv1.AppliedResources, now time.Time) Applied {
	out := Applied{
		Generation: a.GetGeneration(), MemoryBytes: a.GetMemoryBytes(), CPUPercent: a.GetCpuPercent(),
		UnlimitedCPU: a.GetUnlimitedCpu(), Cpuset: append([]uint32{}, a.GetCpuset()...), DiskBytes: a.GetDiskBytes(),
		UnlimitedDisk: a.GetUnlimitedDisk(), ContainerRunning: a.GetContainerRunning(), UpdateOpen: a.GetUpdateOpen(),
		CPUMode: cpuModes[a.GetCpuMode()], ContainerID: a.GetContainerId(), QuotaGeneration: a.GetQuotaGeneration(),
		CPUGeneration: a.GetCpuGeneration(), MemoryGeneration: a.GetMemoryGeneration(), ConfigHash: a.GetConfigHash(),
		DiskQuotaMode: QuotaModes[a.GetDiskQuotaMode()], MigrationPhase: MigrationPhases[a.GetMigrationPhase()],
		ReportedAt: now,
	}
	if ts := a.GetContainerStartedAt(); ts != nil {
		t := ts.AsTime()
		out.ContainerStartedAt = &t
	}
	if !out.ContainerRunning {
		out.ContainerID, out.ContainerStartedAt, out.MemoryBytes, out.CPUPercent, out.Cpuset = "", nil, 0, 0, []uint32{}
	}
	return out
}

func marshal(v any) []byte {
	b, _ := json.Marshal(v) //nolint:errchkjson // plain structs
	return b
}

// storeApplied stores one AppliedResources of a server of nodeID and
// derives the running flag of its dedicated core rows from it (D54, D74).
// repair, if set, is the server's quota_repair_pending.
func (s *Service) storeApplied(ctx context.Context, tx pgx.Tx, nodeID string, a *daemonv1.AppliedResources, repair *bool) error {
	if !ids.Valid(ids.Server, a.GetServerId()) {
		s.Logger.WarnContext(ctx, "AppliedResources with a malformed server ID dropped", "node_id", nodeID)
		return nil
	}
	ap := appliedFrom(a, s.Clock.Now())
	n, err := store.New(tx).SetApplied(ctx, store.SetAppliedParams{ID: a.GetServerId(), NodeID: nodeID, AppliedResources: marshal(ap), QuotaRepairPending: repair})
	if err != nil {
		return dbErr("set applied", err)
	}
	if n == 0 {
		s.Logger.WarnContext(ctx, "AppliedResources for a server of another node dropped", "node_id", nodeID, "server_id", a.GetServerId())
		return nil
	}
	return s.syncRunning(ctx, tx, nodeID, a.GetServerId(), &ap)
}

// syncRunning sets the running flag of a server's core rows: true for a
// core whose logical CPUs all run in the server's dedicated container,
// false otherwise; rows neither desired nor running are deleted. A core that
// the container uses without a row (after an update that counted as lost and
// ran after all) gets one that is only running, so no other server gets the
// core until the container stops or leaves it. If another server has it by
// then, it stays with that one.
func (s *Service) syncRunning(ctx context.Context, tx pgx.Tx, nodeID, serverID string, ap *Applied) error {
	rows, err := serverCoresOn(ctx, tx, nodeID, serverID)
	if err != nil {
		return err
	}
	used, err := s.usedCores(ctx, tx, nodeID, ap)
	if err != nil {
		return err
	}
	snap := snapshot(rows)
	for _, c := range rows {
		c.running = used[c.index]
		delete(used, c.index)
	}
	if err := writeCores(ctx, tx, nodeID, rows, snap); err != nil {
		return err
	}
	for _, i := range slices.Sorted(maps.Keys(used)) {
		if _, err := store.New(tx).InsertRunningCore(ctx, store.InsertRunningCoreParams{NodeID: nodeID, CoreIndex: int32(i), ServerID: serverID}); err != nil { //nolint:gosec // ≤ 255
			return dbErr("keep a running core", err)
		}
	}
	return nil
}

// usedCores are the cores of the node whose logical CPUs all run in the
// dedicated container of ap.
func (s *Service) usedCores(ctx context.Context, tx pgx.Tx, nodeID string, ap *Applied) (map[int]bool, error) {
	used := map[int]bool{}
	if !ap.running() || ap.CPUMode != CPUDedicated {
		return used, nil
	}
	r, err := s.Infra.NodeResources(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	for _, c := range r.Cores {
		if !slices.ContainsFunc(c.LogicalCPUs, func(l int) bool { return !slices.Contains(ap.Cpuset, uint32(l)) }) { //nolint:gosec // ≥ 0
			used[c.Index] = true
		}
	}
	return used, nil
}

// usesCoreOfAnother reports whether the container of srv runs on a core that
// belongs to another server. The caller holds the node row.
func (s *Service) usesCoreOfAnother(ctx context.Context, tx pgx.Tx, srv Server) (bool, error) {
	used, err := s.usedCores(ctx, tx, srv.NodeID, srv.Applied)
	if err != nil || len(used) == 0 {
		return false, err
	}
	rows, err := store.New(tx).NodeCores(ctx, srv.NodeID)
	return slices.ContainsFunc(rows, func(c store.NodeCoresRow) bool { return c.ServerID != srv.ID && used[int(c.CoreIndex)] }),
		dbErr2("cores of node", err)
}

// ApplyApplied stores the AppliedResources and MigrationStatus lists of a
// Hello (D74, AC-60): one entry per server (duplicates and other nodes'
// servers are dropped, S-04); servers without a reported migration lose
// their storage_migration.
func (s *Service) ApplyApplied(ctx context.Context, tx pgx.Tx, nodeID string, applied []*daemonv1.AppliedResources, migs []*daemonv1.MigrationStatus) ([]infra.Migration, error) {
	seen := map[string]bool{}
	for _, a := range applied {
		if seen[a.GetServerId()] {
			s.Logger.WarnContext(ctx, "duplicate AppliedResources dropped", "node_id", nodeID, "server_id", a.GetServerId())
			continue
		}
		seen[a.GetServerId()] = true
		if err := s.storeApplied(ctx, tx, nodeID, a, nil); err != nil {
			return nil, err
		}
	}
	return s.applyMigrations(ctx, tx, nodeID, migs)
}

func (s *Service) applyMigrations(ctx context.Context, tx pgx.Tx, nodeID string, migs []*daemonv1.MigrationStatus) ([]infra.Migration, error) {
	q := store.New(tx)
	seen := map[string]bool{}
	out := []infra.Migration{}
	keep := []string{}
	for _, m := range migs {
		if seen[m.GetServerId()] || !ids.Valid(ids.Server, m.GetServerId()) {
			s.Logger.WarnContext(ctx, "duplicate or malformed MigrationStatus dropped", "node_id", nodeID)
			continue
		}
		seen[m.GetServerId()] = true
		mig := infra.Migration{ServerID: m.GetServerId(), Phase: MigrationPhases[m.GetPhase()], ProgressPermille: int(m.GetProgressPermille()),
			BytesDone: m.GetBytesDone(), BytesTotal: m.BytesTotal}
		if c := m.GetErrorCode(); c != "" {
			mig.ErrorCode = &c
		}
		if ts := m.GetUpdatedAt(); ts != nil {
			mig.UpdatedAt = ts.AsTime()
		} else {
			mig.UpdatedAt = s.Clock.Now()
		}
		n, err := q.SetStorageMigration(ctx, store.SetStorageMigrationParams{ID: mig.ServerID, NodeID: nodeID, StorageMigration: marshal(mig)})
		if err != nil {
			return nil, dbErr("set migration", err)
		}
		if n == 0 {
			s.Logger.WarnContext(ctx, "MigrationStatus for a server of another node dropped", "node_id", nodeID, "server_id", mig.ServerID)
			continue
		}
		keep = append(keep, mig.ServerID)
		out = append(out, mig)
	}
	if err := q.ClearNodeMigrations(ctx, store.ClearNodeMigrationsParams{NodeID: nodeID, Keep: keep}); err != nil {
		return nil, dbErr("clear migrations", err)
	}
	return out, nil
}

// EffectiveStartupJSON is the stored effective_startup (EffectiveStartup).
type EffectiveStartupJSON struct {
	Argv          []string     `json:"argv"`
	ArgvTruncated bool         `json:"argv_truncated"`
	JVM           *JvmPlanJSON `json:"jvm"`
	Cpuset        []uint32     `json:"cpuset"`
	ObservedAt    time.Time    `json:"observed_at"`
	// The start command the outcome belongs to: only a newer command's
	// outcome replaces it (audit follow-up of TASK-0033, F12). Not part of
	// the API (the handler decodes into openapi.EffectiveStartup).
	CommandCreatedAt *time.Time `json:"command_created_at,omitempty"`
	CommandID        string     `json:"command_id,omitempty"`
}

// visibleStartup is the stored effective startup as the API shows it: a
// key-only entry (no argv yet, after a truncated Hello) is no effective
// startup.
func visibleStartup(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var e struct {
		Argv []string `json:"argv"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Argv == nil {
		return nil
	}
	return raw
}

// newerThan reports whether the stored outcome belongs to a start command
// created after (createdAt, id); an outcome without a key (written before
// the key existed) is never newer.
func (e EffectiveStartupJSON) newerThan(createdAt time.Time, id string) bool {
	if e.CommandCreatedAt == nil {
		return false
	}
	if !e.CommandCreatedAt.Equal(createdAt) {
		return e.CommandCreatedAt.After(createdAt)
	}
	return e.CommandID > id
}

// JvmPlanJSON is JvmPlan.
type JvmPlanJSON struct {
	Profile              *string `json:"profile"`
	HeapMiB              uint32  `json:"heap_mib"`
	ActiveProcessorCount uint32  `json:"active_processor_count"`
	TransparentHugePages bool    `json:"transparent_huge_pages"`
	JavaMajor            uint32  `json:"java_major"`
	ProfilesVersion      uint32  `json:"profiles_version"`
}

// applyStartOutcome stores the effective command line as received (it is
// redacted by the daemon, S-13; never logged) and the applied resources of
// a successful start, and clears restart_required for the started
// generation (§ Behavior 17).
func (s *Service) applyStartOutcome(ctx context.Context, tx pgx.Tx, nodeID string, cmd store.LockCommandRow, o *daemonv1.StartOutcome, completed time.Time, keepArgv bool) error {
	q := store.New(tx)
	if err := q.ClearRestartRequired(ctx, store.ClearRestartRequiredParams{ID: cmd.ServerID, Generation: &cmd.Generation}); err != nil {
		return dbErr("clear restart required", err)
	}
	if o == nil {
		return nil
	}
	// F12: the latest start wins. A Hello replays finished commands in any
	// order and Connect results can arrive late, so an outcome of an older
	// start command never replaces the effective startup or the applied
	// container of a newer one. The server row is locked after the command
	// (lock order), so concurrent results of one server are serialized.
	cur, err := s.lockAndLoad(ctx, tx, cmd.ServerID)
	if err != nil {
		return err
	}
	var prev EffectiveStartupJSON
	if len(cur.storedStartup) > 0 && json.Unmarshal(cur.storedStartup, &prev) == nil && prev.newerThan(cmd.CreatedAt, cmd.ID) {
		s.Logger.InfoContext(ctx, "start outcome older than the stored one ignored", "server_id", cmd.ServerID, "command_id", cmd.ID)
		return nil
	}
	if err := s.applySkippedMounts(ctx, tx, nodeID, cmd.ServerID, fromStart, o.GetSkippedMounts()); err != nil {
		return err
	}
	createdAt := cmd.CreatedAt
	if keepArgv {
		// SPEC-0005 D60: the Hello cut the start-outcome argv; the stored
		// effective startup stays (never read as empty), now owned by this
		// newer command. Without a stored one only the ordering key is
		// stored (argv null: hidden from the API, keyOnly), so a later
		// older result still cannot replace this outcome (final review X5).
		if len(cur.storedStartup) == 0 {
			prev = EffectiveStartupJSON{}
		}
		prev.CommandCreatedAt, prev.CommandID = &createdAt, cmd.ID
		if err := q.SetEffectiveStartup(ctx, store.SetEffectiveStartupParams{ID: cmd.ServerID, EffectiveStartup: marshal(prev)}); err != nil {
			return dbErr("effective startup", err)
		}
		return s.storeOutcomeApplied(ctx, tx, nodeID, cmd, o)
	}
	es := EffectiveStartupJSON{Argv: append([]string{}, o.GetEffectiveArgv()...), ArgvTruncated: o.GetArgvTruncated(),
		Cpuset: append([]uint32{}, o.GetCpuset()...), ObservedAt: completed, CommandCreatedAt: &createdAt, CommandID: cmd.ID}
	if p := o.GetJvm(); p != nil {
		es.JVM = &JvmPlanJSON{HeapMiB: p.GetHeapMib(), ActiveProcessorCount: p.GetActiveProcessorCount(),
			TransparentHugePages: p.GetTransparentHugePages(), JavaMajor: p.GetJavaMajor(), ProfilesVersion: p.GetProfilesVersion()}
		if pr := p.GetProfile(); pr != "" {
			es.JVM.Profile = &pr
		}
	}
	if err := q.SetEffectiveStartup(ctx, store.SetEffectiveStartupParams{ID: cmd.ServerID, EffectiveStartup: marshal(es)}); err != nil {
		return dbErr("effective startup", err)
	}
	return s.storeOutcomeApplied(ctx, tx, nodeID, cmd, o)
}

// storeOutcomeApplied stores the AppliedResources of a start outcome.
func (s *Service) storeOutcomeApplied(ctx context.Context, tx pgx.Tx, nodeID string, cmd store.LockCommandRow, o *daemonv1.StartOutcome) error {
	if a := o.GetApplied(); a != nil {
		if a.GetServerId() == "" {
			c, _ := proto.Clone(a).(*daemonv1.AppliedResources)
			c.ServerId = cmd.ServerID
			a = c
		}
		if a.GetServerId() == cmd.ServerID {
			return s.storeApplied(ctx, tx, nodeID, a, nil)
		}
	}
	return nil
}

// applyExit records the exit reason of an OFFLINE event and clears the
// container part of the applied resources (the container stopped): its
// running core rows are released (D54).
func (s *Service) applyExit(ctx context.Context, tx pgx.Tx, nodeID string, ev *daemonv1.ServerStateChanged) error {
	q := store.New(tx)
	// A reason that the panel does not know changes no last exit; the rest of
	// the event applies.
	if reason, known := exitReasons[ev.GetExitReason()]; known {
		at := s.Clock.Now()
		if ts := ev.GetOccurredAt(); ts != nil {
			at = ts.AsTime()
		}
		if err := q.SetLastExit(ctx, store.SetLastExitParams{ID: ev.GetServerId(), NodeID: nodeID, Reason: &reason, Code: ev.ExitCode, At: &at}); err != nil {
			return dbErr("last exit", err)
		}
	}
	raw, err := q.GetApplied(ctx, store.GetAppliedParams{ID: ev.GetServerId(), NodeID: nodeID})
	if err != nil {
		return dbErr("get applied", err)
	}
	ap := parseApplied(raw)
	if ap == nil {
		ap = &Applied{}
	}
	ap.ContainerRunning, ap.ContainerID, ap.ContainerStartedAt, ap.MemoryBytes, ap.CPUPercent, ap.Cpuset = false, "", nil, 0, 0, []uint32{}
	ap.ReportedAt = s.Clock.Now()
	if raw != nil {
		if _, err := q.SetApplied(ctx, store.SetAppliedParams{ID: ev.GetServerId(), NodeID: nodeID, AppliedResources: marshal(ap)}); err != nil {
			return dbErr("set applied", err)
		}
	}
	return s.syncRunning(ctx, tx, nodeID, ev.GetServerId(), ap)
}

// ValidateReport checks a ResourceReport without state (S-07): ≤ 64 KiB,
// ≤ 100 servers and migrations, valid enums, ranges and timestamps.
func ValidateReport(r *daemonv1.ResourceReport) error {
	if proto.Size(r) > MaxReportBytes || len(r.GetServers()) > MaxReportServers || len(r.GetMigrations()) > infra.MaxMigrations {
		return ErrInvalidMessage
	}
	if r.GetSampledAt() == nil || !r.GetSampledAt().IsValid() || r.GetNode() == nil || r.GetEpoch() == 0 {
		return ErrInvalidMessage
	}
	n := r.GetNode()
	if n.GetCpuPressureAvg10Permille() > 1000 || n.GetCpuPressureAvg60Permille() > 1000 {
		return ErrInvalidMessage
	}
	for _, v := range []uint64{n.GetMemoryAvailableBytes(), n.GetDataCapacityBytes(), n.GetDataFreeBytes(), n.GetDataCommittedBytes(), n.GetMemoryTotalBytes()} {
		if v > 1<<62 {
			return ErrInvalidMessage
		}
	}
	for _, sr := range r.GetServers() {
		if _, ok := diskStates[sr.GetDiskState()]; !ok {
			return ErrInvalidMessage
		}
		if _, ok := burstStates[sr.GetCpuBurst()]; !ok {
			return ErrInvalidMessage
		}
		src := sr.GetDiskSource()
		if src == daemonv1.DiskSource_DISK_SOURCE_UNSPECIFIED && sr.GetDiskState() != daemonv1.DiskState_DISK_STATE_UNKNOWN {
			return ErrInvalidMessage
		}
		if _, ok := diskSources[src]; !ok && src != daemonv1.DiskSource_DISK_SOURCE_UNSPECIFIED {
			return ErrInvalidMessage
		}
		if sr.GetCpuThrottledPermille() > 1000 || sr.GetWindowSeconds() == 0 || sr.GetWindowSeconds() > 3600 ||
			!validTS(sr.GetDiskMeasuredAt(), sr.GetDiskMeasuredAt() != nil) {
			return ErrInvalidMessage
		}
		if sr.GetMemoryCurrentBytes() > 1<<63-1 || sr.GetDiskUsedBytes() > 1<<63-1 {
			return ErrInvalidMessage
		}
	}
	for _, m := range r.GetMigrations() {
		if err := ValidateMigration(m); err != nil {
			return err
		}
	}
	return nil
}

var diskStates = map[daemonv1.DiskState]string{
	daemonv1.DiskState_DISK_STATE_OK: "ok", daemonv1.DiskState_DISK_STATE_WARNING: "warning",
	daemonv1.DiskState_DISK_STATE_EXCEEDED: "exceeded", daemonv1.DiskState_DISK_STATE_UNKNOWN: "unknown",
}

var diskSources = map[daemonv1.DiskSource]string{
	daemonv1.DiskSource_DISK_SOURCE_QUOTA: "quota", daemonv1.DiskSource_DISK_SOURCE_SCAN: "scan",
}

var burstStates = map[daemonv1.CpuBurstState]string{
	daemonv1.CpuBurstState_CPU_BURST_STATE_ENABLED: "enabled", daemonv1.CpuBurstState_CPU_BURST_STATE_DISABLED: "disabled",
	daemonv1.CpuBurstState_CPU_BURST_STATE_UNSUPPORTED: "unsupported",
}

// SampleJSON is the stored ServerResources (the API shape).
type SampleJSON struct {
	SampledAt           time.Time  `json:"sampled_at"`
	WindowSeconds       uint32     `json:"window_seconds"`
	CPUUsagePercent     float64    `json:"cpu_usage_percent"`
	CPUThrottledPercent float64    `json:"cpu_throttled_percent"`
	CPUThrottledMs      uint64     `json:"cpu_throttled_ms"`
	CPUBursts           uint64     `json:"cpu_bursts"`
	MemoryBytes         uint64     `json:"memory_bytes"`
	MemoryLimitBytes    uint64     `json:"memory_limit_bytes"`
	OOMKills            uint64     `json:"oom_kills"`
	DiskUsedBytes       *uint64    `json:"disk_used_bytes"`
	DiskQuotaBytes      uint64     `json:"disk_quota_bytes"`
	DiskState           string     `json:"disk_state"`
	DiskSource          *string    `json:"disk_source"`
	DiskMeasuredAt      *time.Time `json:"disk_measured_at"`
	CPUBurst            string     `json:"cpu_burst"`
	// Nullable for samples stored before TASK-0343; those have no baseline.
	NetworkRxBytes *uint64 `json:"network_rx_bytes,omitempty"`
	NetworkTxBytes *uint64 `json:"network_tx_bytes,omitempty"`
}

// ApplyReportServers stores the latest sample of every server of the
// report that belongs to nodeID (other nodes' servers are dropped and
// logged, S-04; a server listed twice keeps its first entry), the
// quota_repair_pending flags and the running migrations.
func (s *Service) ApplyReportServers(ctx context.Context, tx pgx.Tx, nodeID string, r *daemonv1.ResourceReport) ([]infra.Migration, error) {
	if err := s.LockNodeServers(ctx, tx, nodeID, nil); err != nil {
		return nil, err
	}
	q := store.New(tx)
	sampled := r.GetSampledAt().AsTime()
	// The report transaction already holds the node row lock: reports of
	// this node and transfers cannot change these baselines concurrently.
	serverIDs := make([]string, 0, len(r.GetServers()))
	for _, sr := range r.GetServers() {
		serverIDs = append(serverIDs, sr.GetServerId())
	}
	previous, err := q.ReportSampleBaselines(ctx, store.ReportSampleBaselinesParams{NodeID: nodeID, Ids: serverIDs})
	if err != nil {
		return nil, dbErr("history baselines", err)
	}
	baselines := make(map[string]SampleJSON, len(previous))
	for _, prev := range previous {
		var smp SampleJSON
		if err := json.Unmarshal(prev.Sample, &smp); err != nil {
			return nil, dbErr("decode history baseline", err)
		}
		baselines[prev.ServerID] = smp
	}
	seen := map[string]bool{}
	var listed []string
	var encoded [][]byte
	samples, pending := map[string]SampleJSON{}, []string{}
	for _, sr := range r.GetServers() {
		id := sr.GetServerId()
		if seen[id] || !ids.Valid(ids.Server, id) {
			s.Logger.WarnContext(ctx, "duplicate or malformed ServerResources dropped", "node_id", nodeID)
			continue
		}
		seen[id] = true
		smp := SampleJSON{
			SampledAt: sampled, WindowSeconds: sr.GetWindowSeconds(),
			CPUUsagePercent: float64(sr.GetCpuUsagePermille()) / 10, CPUThrottledPercent: float64(sr.GetCpuThrottledPermille()) / 10,
			CPUThrottledMs: sr.GetCpuThrottledUs() / 1000, CPUBursts: sr.GetCpuBursts(), MemoryBytes: sr.GetMemoryCurrentBytes(),
			MemoryLimitBytes: sr.GetMemoryMaxBytes(), OOMKills: sr.GetOomKills(), DiskUsedBytes: sr.DiskUsedBytes,
			DiskQuotaBytes: sr.GetDiskQuotaBytes(), DiskState: diskStates[sr.GetDiskState()], CPUBurst: burstStates[sr.GetCpuBurst()],
		}
		if src, ok := diskSources[sr.GetDiskSource()]; ok {
			smp.DiskSource = &src
		}
		if ts := sr.GetDiskMeasuredAt(); ts != nil {
			t := ts.AsTime()
			smp.DiskMeasuredAt = &t
		}
		rx, txBytes := sr.GetNetworkRxBytes(), sr.GetNetworkTxBytes()
		smp.NetworkRxBytes, smp.NetworkTxBytes = &rx, &txBytes
		listed, encoded, samples[id] = append(listed, id), append(encoded, marshal(smp)), smp
		if sr.GetQuotaRepairPending() {
			pending = append(pending, id)
		}
	}
	// One statement per table, not one per server: every server of the node is
	// locked until the transaction ends, and a stop waits that long.
	stored, err := q.UpsertSamples(ctx, store.UpsertSamplesParams{NodeID: nodeID, SampledAt: sampled, Ids: listed, Samples: encoded})
	if err != nil {
		return nil, dbErr("upsert samples", err)
	}
	if len(stored) < len(listed) {
		// Another node's servers, or older samples than the stored ones.
		own, err := q.ServerNodeIDs(ctx, store.ServerNodeIDsParams{NodeID: nodeID, Ids: listed})
		if err != nil {
			return nil, dbErr("server node", err)
		}
		for _, id := range listed {
			if !slices.Contains(own, id) {
				s.Logger.WarnContext(ctx, "ServerResources for a server of another node dropped", "node_id", nodeID, "server_id", id)
			}
		}
	}
	if err := writeResourceHistory(ctx, q, sampled, stored, samples, baselines); err != nil {
		return nil, err
	}
	if err := q.SetQuotaRepairPending(ctx, store.SetQuotaRepairPendingParams{NodeID: nodeID, Ids: stored, PendingIds: pending}); err != nil {
		return nil, dbErr("quota repair pending", err)
	}
	return s.applyMigrations(ctx, tx, nodeID, r.GetMigrations())
}
