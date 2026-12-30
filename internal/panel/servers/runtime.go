package servers

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Server runtime state (SPEC-0014 D1, D2, D23, D37, D63): the latest
// ServerRuntimeReport of a v1.10 node, a sample (the latest wins).

// Crash decisions as stored and served (Server.last_crash.decision).
var crashDecisions = map[daemonv1.RestartDecision]string{
	daemonv1.RestartDecision_RESTART_DECISION_RESTARTED:       "restarted",
	daemonv1.RestartDecision_RESTART_DECISION_CRASH_LOCKED:    "crash_locked",
	daemonv1.RestartDecision_RESTART_DECISION_POLICY_DISABLED: "policy_disabled",
}

// IO weight states as stored and served (Server.io_weight_state).
var ioWeightStates = map[daemonv1.IoWeightState]string{
	daemonv1.IoWeightState_IO_WEIGHT_STATE_APPLIED:     "applied",
	daemonv1.IoWeightState_IO_WEIGHT_STATE_UNSUPPORTED: "unsupported",
	daemonv1.IoWeightState_IO_WEIGHT_STATE_PENDING:     "pending",
}

// Reasons of a waiting start as stored and served (Server.pending_start).
var pendingStarts = map[daemonv1.PendingStartReason]string{
	daemonv1.PendingStartReason_PENDING_START_REASON_CRASH_BACKOFF: "crash_backoff",
	daemonv1.PendingStartReason_PENDING_START_REASON_HOST_RESTART:  "host_restart",
}

// MaxPendingStartWait bounds how far the time of a waiting start may lie ahead
// of the panel clock: a crash waits at most a minute, and after a host restart
// the servers start 3 seconds apart. A later one comes from a wrong clock.
const MaxPendingStartWait = time.Hour

// MaxRuntimeSkew bounds how far a reported crash time may lie ahead of the
// panel clock (as nodelink.MaxReportSkew for resource samples).
const MaxRuntimeSkew = 5 * time.Minute

// IO weight bounds and default (SPEC-0014 D23).
const (
	MinIOWeight     = 10
	MaxIOWeight     = 1000
	DefaultIOWeight = 500
)

// Crash is Server.last_crash.
type Crash struct {
	At       time.Time
	ExitCode int32
	OOM      bool
	Decision string
}

// PendingStart is the start that the node of a server is going to make by
// itself (TASK-0653).
type PendingStart struct {
	// Reason is crash_backoff or host_restart.
	Reason string
	// At is the earliest time of the start; nil while it is not known.
	At *time.Time
}

// ReportsPendingStarts reports whether the current enrollment of the node
// negotiated the minor with ServerRuntimeReport.pending_start: v1.13, the one of
// the host facts. On every other node a start may wait without a sign of it.
func ReportsPendingStarts(n infra.Node) bool { return n.SupportsHostFacts() }

// Runtime is a server's runtime state of the last report.
type Runtime struct {
	CrashLocked     bool
	LastCrash       *Crash
	ConsoleDetached bool
	// IOWeightState is applied, unsupported or pending; empty until the
	// node reported it.
	IOWeightState string
	// PendingStart is nil when no start waits.
	PendingStart *PendingStart
}

// ValidateServerRuntime checks a ServerRuntimeReport without state (S-07):
// a bounded server ID, a valid IO weight state, with a crash time, a valid
// time and a crash decision (fields 3–6 describe the last crash), and with a
// waiting start its reason and a valid time, if any.
func ValidateServerRuntime(r *daemonv1.ServerRuntimeReport) error {
	if len(r.GetServerId()) > 30 {
		return ErrInvalidMessage
	}
	if _, ok := ioWeightStates[r.GetIoWeightState()]; !ok && r.GetIoWeightState() != daemonv1.IoWeightState_IO_WEIGHT_STATE_UNSPECIFIED {
		return ErrInvalidMessage
	}
	// Fields 3–6 count only with a crash time (ApplyServerRuntime ignores
	// them otherwise); with one, the decision must be one of a crash.
	if at := r.GetLastCrashAt(); at != nil {
		if _, decided := crashDecisions[r.GetRestartDecision()]; !at.IsValid() || !decided {
			return ErrInvalidMessage
		}
	}
	if p := r.GetPendingStart(); p != nil {
		if _, ok := pendingStarts[p.GetReason()]; !ok || p.NextAttemptAt != nil && !p.GetNextAttemptAt().IsValid() {
			return ErrInvalidMessage
		}
	}
	return nil
}

// ApplyServerRuntime stores a validated ServerRuntimeReport of nodeID in the
// caller's transaction (bound to the node's epoch). A report about another
// node's server, or a malformed ID, changes nothing (S-04) and is logged.
//
// A waiting start is kept whatever the runtime state is, because the report can
// overtake the state changes before it, and also while the server is suspended;
// shownPendingStart decides who sees it. A server that is being deleted keeps
// none: the node may not know yet.
func (s *Service) ApplyServerRuntime(ctx context.Context, tx pgx.Tx, nodeID string, r *daemonv1.ServerRuntimeReport) error {
	id := r.GetServerId()
	if !ids.Valid(ids.Server, id) {
		s.Logger.WarnContext(ctx, "ServerRuntimeReport with a malformed server ID dropped", "node_id", nodeID)
		return nil
	}
	// TASK-0136 review F6: a crash time from the future is dropped like a
	// ResourceReport sample beyond the skew bound.
	if ts := r.GetLastCrashAt(); ts != nil && ts.AsTime().After(s.Clock.Now().Add(MaxRuntimeSkew)) {
		s.Logger.WarnContext(ctx, "ServerRuntimeReport with a crash time in the future dropped", "node_id", nodeID, "server_id", id)
		if err := s.applySkippedMounts(ctx, tx, nodeID, id, fromReport, r.GetSkippedMounts()); err != nil {
			return err
		}
		if r.GetPendingStart() == nil {
			// Its end is news that no later report has to bring again.
			return dbErr2("clear pending start", store.New(tx).ClearPendingStart(ctx, store.ClearPendingStartParams{ID: id, NodeID: nodeID}))
		}
		return nil
	}
	var at *time.Time
	var code *int32
	var oom *bool
	var decision, ioState *string
	if ts := r.GetLastCrashAt(); ts != nil {
		t, c, o, d := ts.AsTime(), r.GetLastExitCode(), r.GetLastOom(), crashDecisions[r.GetRestartDecision()]
		at, code, oom, decision = &t, &c, &o, &d
	}
	if v, ok := ioWeightStates[r.GetIoWeightState()]; ok {
		ioState = &v
	}
	var pending *string
	var pendingAt *time.Time
	if p := r.GetPendingStart(); p != nil {
		reason := pendingStarts[p.GetReason()]
		pending = &reason
		if ts := p.GetNextAttemptAt(); ts != nil && !ts.AsTime().After(s.Clock.Now().Add(MaxPendingStartWait)) {
			pendingAt = ptr(ts.AsTime())
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE servers.servers SET crash_locked = $3, console_detached = $4, io_weight_state = $5,
last_crash_at = coalesce($6, last_crash_at), last_crash_exit_code = CASE WHEN $6::timestamptz IS NULL THEN last_crash_exit_code ELSE $7 END,
last_crash_oom = CASE WHEN $6::timestamptz IS NULL THEN last_crash_oom ELSE $8 END,
last_crash_decision = CASE WHEN $6::timestamptz IS NULL THEN last_crash_decision ELSE $9 END,
pending_start = CASE WHEN deletion_state IS NULL THEN $10::text END,
pending_start_at = CASE WHEN deletion_state IS NULL THEN $11::timestamptz END
WHERE id = $1 AND node_id = $2`, id, nodeID, r.GetCrashLocked(), r.GetConsoleDetached(), ioState, at, code, oom, decision, pending, pendingAt)
	if err != nil {
		return dbErr("server runtime", err)
	}
	if tag.RowsAffected() == 0 {
		s.Logger.WarnContext(ctx, "ServerRuntimeReport for a server of another node dropped", "node_id", nodeID, "server_id", id)
		return nil
	}
	return s.applySkippedMounts(ctx, tx, nodeID, id, fromReport, r.GetSkippedMounts())
}

// ForgetPendingStarts clears the waiting starts of the servers of a node that
// does not report them any more: it went back to an older version (TASK-0653).
func (s *Service) ForgetPendingStarts(ctx context.Context, tx pgx.Tx, nodeID string) error {
	return dbErr2("forget pending starts", store.New(tx).ClearNodePendingStarts(ctx, nodeID))
}

// shownPendingStart is the waiting start of a server as its page shows it: only
// an offline server that is not suspended waits for one, and a time that has
// passed says nothing.
func (s *Service) shownPendingStart(srv *Server, node infra.Node) *PendingStart {
	p := srv.Runtime.PendingStart
	if p == nil || srv.RuntimeState != "offline" || srv.SuspendedAt != nil || !ReportsPendingStarts(node) {
		return nil
	}
	if p.At != nil && !p.At.After(s.Clock.Now()) {
		return &PendingStart{Reason: p.Reason}
	}
	return p
}

// runtimeColumns are the servers.servers columns of runtimeFacts.scan, in
// order.
const runtimeColumns = `crash_policy_enabled, crash_clean_exit_is_crash, io_weight, crash_locked, console_detached, io_weight_state,
last_crash_at, last_crash_exit_code, last_crash_oom, last_crash_decision, pending_start, pending_start_at,
crash_enabled_own, crash_clean_exit_own, crash_lock_seconds, crash_excerpt_lines, oom_killer, timezone, autostart`

// runtimeFacts are the scan targets of runtimeColumns.
type runtimeFacts struct {
	life    Lifecycle
	enabled bool
	clean   bool
	// enabledOwn and cleanOwn mark a true of enabled and clean as the server's
	// own; false always is.
	enabledOwn, cleanOwn bool

	w        int32
	rt       Runtime
	at       *time.Time
	code     *int32
	oom      *bool
	decision *string
	ioState  *string
	pending  *string
	start    *time.Time
}

func (f *runtimeFacts) targets() []any {
	return []any{&f.enabled, &f.clean, &f.w, &f.rt.CrashLocked, &f.rt.ConsoleDetached, &f.ioState, &f.at, &f.code, &f.oom, &f.decision, &f.pending, &f.start,
		&f.enabledOwn, &f.cleanOwn, &f.life.Crash.LockSeconds, &f.life.Crash.ExcerptLines, &f.life.OOMKiller, &f.life.Timezone, &f.life.Autostart}
}

func (f *runtimeFacts) values() (Lifecycle, int32, Runtime) {
	life, rt := f.life, f.rt
	if f.enabledOwn || !f.enabled {
		life.Crash.Enabled = &f.enabled
	}
	if f.cleanOwn || !f.clean {
		life.Crash.CleanExitIsCrash = &f.clean
	}
	if f.ioState != nil {
		rt.IOWeightState = *f.ioState
	}
	if f.at != nil && f.code != nil && f.oom != nil && f.decision != nil {
		rt.LastCrash = &Crash{At: *f.at, ExitCode: *f.code, OOM: *f.oom, Decision: *f.decision}
	}
	if f.pending != nil {
		rt.PendingStart = &PendingStart{Reason: *f.pending, At: f.start}
	}
	return life, f.w, rt
}

// runtimeOf reads a server's lifecycle settings, IO weight and runtime state.
func runtimeOf(ctx context.Context, dbtx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, serverID string) (Lifecycle, int32, Runtime, error) {
	var f runtimeFacts
	if err := dbtx.QueryRow(ctx, `SELECT `+runtimeColumns+` FROM servers.servers WHERE id = $1`, serverID).Scan(f.targets()...); err != nil {
		return Lifecycle{}, 0, Runtime{}, err
	}
	l, w, rt := f.values()
	return l, w, rt, nil
}

// NodeOutdated is the SPEC-0014 D56 indicator for clients that gate file
// actions, install logs and runtime settings on v1.10 support. Both
// supported minors provide those features after TASK-0508.
func NodeOutdated(node infra.Node) bool {
	return node.ContractVersion != nil && *node.ContractVersion == "v1.9"
}

// addRuntimeSpec sets the server's crash policy, IO weight, time zone and
// autostart in spec (SPEC-0014 D1, D23, SPEC-0017 D2; ServerSpec.crash_policy =
// 27, io_weight = 28, timezone = 35, autostart = 36). The crash policy is the
// complete policy in force on srv.NodeID, for a transfer the target. The OOM
// setting is panel data and has no field (SPEC-0017 D1).
func (s *Service) addRuntimeSpec(ctx context.Context, dbtx db.DBTX, spec *daemonv1.ServerSpec, srv Server) error {
	l, w, _, err := runtimeOf(ctx, dbtx, srv.ID)
	if err != nil {
		return dbErr("server runtime", err)
	}
	defaults, err := s.Infra.CrashDefaults(ctx, dbtx, srv.NodeID)
	if err != nil {
		return err
	}
	p := l.Crash.Resolve(defaults)
	spec.CrashPolicy = &daemonv1.CrashPolicy{Enabled: p.Enabled, CleanExitIsCrash: p.CleanExitIsCrash,
		LockSeconds: ptr(uint32(p.LockSeconds)), ExcerptLines: ptr(uint32(p.ExcerptLines))} //nolint:gosec // 0..3600 and 0..50 (check constraints)
	spec.IoWeight = uint32(w) //nolint:gosec // 10..1000 (check constraint)
	spec.Timezone, spec.Autostart = l.Timezone, ptr(l.Autostart)
	return nil
}

// UnappliedNodeSettings intersects the node's capabilities with the desired
// snapshot for this enrollment. Nil means the connection has not reported.
func (s *Service) UnappliedNodeSettings(ctx context.Context, node infra.Node, uploadSFTP nodesettings.UploadSFTP, bridgeMTU int32) ([]openapi.UnappliedNodeSetting, error) {
	unsupported, known := s.Infra.UnsupportedNodeSettings(node)
	var fields []openapi.UnappliedNodeSetting
	if known {
		fields = []openapi.UnappliedNodeSetting{}
	}
	for _, field := range uploadSFTP.Overrides() {
		switch {
		case !node.SupportsUploadSFTP():
			fields = append(fields, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(field), Reason: openapi.UnappliedNodeOutdated})
		case slices.Contains(unsupported, field):
			fields = append(fields, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(field), Reason: openapi.UnappliedFeatureUnavailable})
		}
	}
	if bridgeMTU != 0 {
		switch {
		case !node.SupportsBridgeMTU():
			fields = append(fields, openapi.UnappliedNodeSetting{Field: openapi.UnappliedBridgeMtu, Reason: openapi.UnappliedNodeOutdated})
		case slices.Contains(unsupported, nodesettings.BridgeMTUField):
			fields = append(fields, openapi.UnappliedNodeSetting{Field: openapi.UnappliedBridgeMtu, Reason: openapi.UnappliedFeatureUnavailable})
		}
	}
	if len(unsupported) == 0 || s.NodeSettingsSnapshot == nil {
		return fields, nil
	}
	desired, err := s.NodeSettingsSnapshot(ctx, node.ID, node.Epoch)
	if err != nil {
		return nil, err
	}
	// Zero selects the built-in default. An explicit default needs no override.
	reason := openapi.UnappliedFeatureUnavailable
	if !node.KnowsContainerSettings() {
		reason = openapi.UnappliedNodeOutdated
	}
	for _, setting := range []struct {
		name    string
		changed bool
	}{
		{"tmpfs_size_mib", desired.GetTmpfsSizeMib() != 0 && desired.GetTmpfsSizeMib() != 100},
		{"tmpfs_exec", desired.GetTmpfsExec()},
		{"pids", desired.GetPids() != 0 && desired.GetPids() != 512},
		{"dns_servers", len(desired.GetDnsServers()) != 0},
		{"chown_on_start", desired.GetChownOnStart()},
		{"console_lines_per_second", desired.GetConsoleLinesPerSecond() != 0 && desired.GetConsoleLinesPerSecond() != 2000},
		{"console_backlog_lines", desired.GetConsoleBacklogLines() != 0 && desired.GetConsoleBacklogLines() != 500},
	} {
		if setting.changed && slices.Contains(unsupported, setting.name) {
			fields = append(fields, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(setting.name), Reason: reason})
		}
	}
	return fields, nil
}
