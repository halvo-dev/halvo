// Package nodesettings publishes complete, monotonically revisioned node
// settings through a durable outbox (SPEC-0007 D67).
package nodesettings

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"github.com/halvo/halvo/internal/shared/ids"
)

const (
	RetryInterval   = 5 * time.Second
	CommandLifetime = 30 * time.Second
)

// DefaultEditorMaxBytes is what a node reads for the editor without
// NodeSettings.editor_max_bytes, and MaxEditorMaxBytes the most it accepts
// (TASK-0691).
const (
	DefaultEditorMaxBytes = 4 << 20
	MaxEditorMaxBytes     = 16 << 20
)

// Snapshot binds every field to the same persisted per-node revision.
type Snapshot struct {
	Revision int64
	Epoch    int64
	Settings *daemonv1.NodeSettings
}

// Send runs after commit. Its adapter owns the frozen command wire shape.
type Send func(context.Context, string, string, time.Time, Snapshot) error

// Service holds only collaborators; desired state, retries and acknowledgements
// live in PostgreSQL, including across panel restarts and re-enrollment.
type Service struct {
	Pool       *pgxpool.Pool
	Clock      clock.Clock
	Logger     *slog.Logger
	Protection func(context.Context) ([]*daemonv1.ProtectedTuple, error)
	Send       Send
	// PullEnabled reads the setting files.pull_enabled in the snapshot's
	// transaction (SPEC-0014 D67(1), TASK-0136): NodeSettings.pull_disabled
	// is its negation for every node; nil reads true.
	PullEnabled func(context.Context, db.DBTX) (bool, error)
	// EditorMaxBytes reads the setting files.editor_max_bytes in the same
	// transaction (TASK-0691): NodeSettings.editor_max_bytes of every node; nil
	// reads DefaultEditorMaxBytes.
	EditorMaxBytes func(context.Context, db.DBTX) (int64, error)
}

// LockNodesTx establishes one stable order before validation acquires node
// locks. In particular, moving a host binding must not lock its new node before
// an older node while a global protection refresh holds the opposite order.
func LockNodesTx(ctx context.Context, tx pgx.Tx, nodes []string) error {
	if len(nodes) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id FROM infra.nodes WHERE id=ANY($1::text[]) ORDER BY id FOR UPDATE`, nodes)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
	}
	return rows.Err()
}

// BumpNodesTx invalidates exactly the old/new nodes affected by a host save or
// deletion, atomically with that mutation. It never resolves or sends anything.
func BumpNodesTx(ctx context.Context, tx pgx.Tx, nodes []string) error {
	if len(nodes) == 0 {
		return nil
	}
	if err := LockNodesTx(ctx, tx, nodes); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE infra.nodes SET settings_revision=settings_revision+1 WHERE id=ANY($1::text[])`, nodes)
	return err
}

func (s *Service) now() time.Time {
	if s.Clock == nil {
		return time.Now()
	}
	return s.Clock.Now()
}

// BumpOnStart advances every existing node once per panel start, even when
// protection discovery fails or returns the unchanged stored view (D71).
// The trigger applies the restore-safe clock floor and resets the durable
// delivery outbox atomically; sending only starts after that commit.
func (s *Service) BumpOnStart(ctx context.Context) error {
	if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var nodes []string
		if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(id ORDER BY id),'{}'::text[]) FROM infra.nodes`).Scan(&nodes); err != nil {
			return err
		}
		return BumpNodesTx(ctx, tx, nodes)
	}); err != nil {
		return err
	}
	// Offline nodes retain the pending revision for Hello and periodic retry.
	// A delivery failure must not make the panel itself unavailable.
	if err := s.Sync(ctx); err != nil && s.Logger != nil {
		s.Logger.WarnContext(ctx, "Startup node settings delivery remains pending")
	}
	return nil
}

// RefreshProtection serializes discovery and publication across panel instances.
// Its dedicated session holds an advisory lock, not a transaction, during DNS
// and PostgreSQL discovery. Closing that session also releases the lock after
// cancellation. A failure preserves the last successful view indefinitely.
func (s *Service) RefreshProtection(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	config := s.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = "halvo-node-settings-refresher"
	// A separate connection leaves even a size-one pool available to the
	// discovery source, and never returns a session lock to the pool.
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7521414709871148916)`); err != nil {
		return err
	}
	var tuples []*daemonv1.ProtectedTuple
	if s.Protection != nil {
		resolveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		tuples, err = s.Protection(resolveCtx)
		cancel()
	} else {
		err = errors.New("node settings: protection source missing")
	}
	if err != nil {
		if s.Logger != nil {
			s.Logger.WarnContext(ctx, "Node settings protection unavailable; retaining last successful view")
		}
		return err
	}
	canonical := map[string]*daemonv1.ProtectedTuple{}
	for _, t := range tuples {
		if t == nil || t.GetPort() == 0 || t.GetPort() > 65535 {
			return errors.New("node settings: invalid protected tuple")
		}
		canonical[t.GetAddress()+":"+strconv.FormatUint(uint64(t.GetPort()), 10)] = t
	}
	keys := make([]string, 0, len(canonical))
	for k := range canonical {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(keys) > 64 {
		return errors.New("node settings: too many protected tuples")
	}
	ordered := make([]*daemonv1.ProtectedTuple, 0, len(keys))
	for _, k := range keys {
		ordered = append(ordered, canonical[k])
	}
	payload, err := json.Marshal(ordered)
	if err != nil {
		return err
	}
	// Only the publication is transactional; the advisory lock still fences
	// every other refresher until this commit completes.
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := func() error {
		var old []byte
		if err := tx.QueryRow(ctx, `SELECT tuples FROM infra.panel_protection WHERE singleton FOR UPDATE`).Scan(&old); err != nil {
			return err
		}
		// Compare as JSONB: protobuf omits default fields and field order is
		// irrelevant. A no-op refresh never consumes another revision.
		var equal bool
		if err := tx.QueryRow(ctx, `SELECT $1::jsonb=$2::jsonb`, old, payload).Scan(&equal); err != nil {
			return err
		}
		if equal {
			return nil
		}
		_, err := tx.Exec(ctx, `UPDATE infra.panel_protection SET tuples=$1 WHERE singleton`, payload)
		return err
	}(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Snapshot reads the stored protection and all node fields under one row lock.
// A host/protection writer cannot commit a new revision during this snapshot.
func (s *Service) Snapshot(ctx context.Context, node string) (Snapshot, error) {
	var out Snapshot
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { var err error; out, err = s.readSnapshot(ctx, tx, node); return err })
	return out, err
}

// WireSnapshot is shared by Hello, GetServer and UpdateResources adapters.
func (s *Service) WireSnapshot(ctx context.Context, node string) (*daemonv1.NodeSettings, error) {
	snap, err := s.Snapshot(ctx, node)
	return snap.Settings, err
}

// WireSnapshotForEpoch prevents a response authenticated before re-enrollment
// from carrying a snapshot belonging to the new enrollment.
func (s *Service) WireSnapshotForEpoch(ctx context.Context, node string, epoch int64) (*daemonv1.NodeSettings, error) {
	snapshot, err := s.Snapshot(ctx, node)
	if err != nil {
		return nil, err
	}
	if snapshot.Epoch != epoch {
		return nil, errors.New("node settings: enrollment changed")
	}
	return snapshot.Settings, nil
}

// readSnapshot is readSnapshotOf with the setting files.pull_enabled
// (SPEC-0014 D67(1)): pull_disabled is a v1.10 field that ForContract never
// sends to a v1.9 node; it only restricts, so it is never a locked field. The
// setting files.editor_max_bytes (TASK-0691) is a v1.13 field; its default stays
// off the wire like the other defaults.
func (s *Service) readSnapshot(ctx context.Context, tx pgx.Tx, node string) (Snapshot, error) {
	out, err := readSnapshot(ctx, tx, node)
	if err != nil {
		return out, err
	}
	if s.PullEnabled != nil {
		enabled, err := s.PullEnabled(ctx, tx)
		if err != nil {
			return out, err
		}
		out.Settings.PullDisabled = !enabled
	}
	if s.EditorMaxBytes != nil {
		limit, err := s.EditorMaxBytes(ctx, tx)
		if err != nil {
			return out, err
		}
		if limit != DefaultEditorMaxBytes {
			out.Settings.EditorMaxBytes = proto.Uint32(uint32(min(max(limit, 1), MaxEditorMaxBytes)))
		}
	}
	var capable bool
	if err := tx.QueryRow(ctx, `SELECT supports_panel_origins FROM infra.nodes WHERE id=$1`, node).Scan(&capable); err != nil {
		return out, err
	}
	if capable {
		rows, err := tx.Query(ctx, `SELECT origin FROM infra.panel_origins ORDER BY origin`)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		for rows.Next() {
			var origin string
			if err := rows.Scan(&origin); err != nil {
				return out, err
			}
			out.Settings.PanelOrigins = append(out.Settings.PanelOrigins, origin)
		}
		if err := rows.Err(); err != nil {
			return out, err
		}
	}
	return out, nil
}

func readSnapshot(ctx context.Context, tx pgx.Tx, node string) (Snapshot, error) {
	var out Snapshot
	out.Settings = &daemonv1.NodeSettings{}
	st := out.Settings
	// Omit the TASK-0509 defaults on the wire. An unset override in the
	// complete snapshot selects the legacy value, including after a reset.
	var subnet, gateway, ipRange *string
	err := tx.QueryRow(ctx, `SELECT settings_revision, settings_revision, enrollment_epoch,
disk_overallocation_percent, memory_overallocation_percent, reserved_shared_cores, memory_reserve_mib,
backup_upload_limit_kib, backup_download_limit_kib, backup_local_max_bytes, sftp_read_only,
macvlan_subnet, macvlan_gateway, macvlan_ip_range,
NULLIF(upload_limit_mib, 0), NULLIF(sftp_max_sessions_per_user_server, $2),
NULLIF(sftp_max_authenticating_connections_per_ip, $3), NULLIF(sftp_key_only, false)
FROM infra.nodes WHERE id = $1 FOR UPDATE`, node, DefaultSFTPUserSessions, DefaultSFTPPreAuth).Scan(
		&out.Revision, &st.SettingsRevision, &out.Epoch,
		&st.DiskOverallocationPercent, &st.MemoryOverallocationPercent, &st.ReservedSharedCores, &st.MemoryReserveMib,
		&st.BackupUploadLimitKib, &st.BackupDownloadLimitKib, &st.BackupLocalMaxBytes, &st.SftpReadOnly,
		&subnet, &gateway, &ipRange,
		&st.UploadLimitMib, &st.SftpMaxSessionsPerUserServer, &st.SftpMaxAuthenticatingConnectionsPerIp, &st.SftpKeyOnly,
	)
	if err != nil {
		return out, err
	}
	// A statement of its own after the row lock: next to FOR UPDATE, a subselect
	// would still see the row from before the change that held the node.
	var daemon []byte
	if err := tx.QueryRow(ctx, `SELECT configured FROM infra.node_daemon_settings WHERE node_id = $1`, node).Scan(&daemon); err != nil && !db.IsNoRows(err) {
		return out, err
	}
	if subnet != nil && gateway != nil && ipRange != nil {
		st.Macvlan = &daemonv1.MacvlanPool{Subnet: *subnet, Gateway: *gateway, IpRange: *ipRange}
	}
	container, err := ReadContainer(ctx, tx, node)
	if err != nil {
		return out, err
	}
	container.addTo(st)
	exports, err := ReadBackupExports(ctx, tx, node)
	if err != nil {
		return out, err
	}
	exports.addTo(st)
	pull, err := ReadPull(ctx, tx, node)
	if err != nil {
		return out, err
	}
	pull.addTo(st)
	if daemon != nil {
		var configured daemonsettings.Settings
		if err := json.Unmarshal(daemon, &configured); err != nil {
			return out, err
		}
		st.Daemon = configured.Proto()
	}
	var payload []byte
	if err := tx.QueryRow(ctx, `SELECT tuples FROM infra.panel_protection WHERE singleton`).Scan(&payload); err != nil {
		return out, err
	}
	if err := json.Unmarshal(payload, &st.ProtectedTuples); err != nil {
		return out, err
	}
	if len(st.ProtectedTuples) == 0 {
		return out, nil
	} // Fail closed without protection.
	rows, err := tx.Query(ctx, `SELECT DISTINCT e->>'address',(e->>'port')::integer FROM databases.hosts h CROSS JOIN LATERAL jsonb_array_elements(h.container_access) e WHERE e->>'node_id'=$1 ORDER BY 1,2`, node)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		entry := &daemonv1.ContainerAccess{}
		if err := rows.Scan(&entry.Address, &entry.Port); err != nil {
			return out, err
		}
		st.ContainerAccess = append(st.ContainerAccess, entry)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(st.ContainerAccess) > 16 {
		return out, errors.New("node settings: too many container allowances")
	}
	return out, nil
}

// Deliver persists command identity and retry time before sending. Successful
// enqueue/CommandAccepted is not an acknowledgement; only the applied result is.
func (s *Service) Deliver(ctx context.Context, node string) error {
	return s.deliver(ctx, node)
}

func (s *Service) deliver(ctx context.Context, node string) error {
	var snapshot Snapshot
	var command string
	var expiry time.Time
	skip := false
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		snapshot, err = s.readSnapshot(ctx, tx, node)
		if err != nil {
			return err
		}
		var acked bool
		var savedCommand *string
		var savedExpiry *time.Time
		var next time.Time
		if err := tx.QueryRow(ctx, `SELECT acked,command_id,expires_at,next_attempt_at FROM infra.node_settings_delivery WHERE node_id=$1 FOR UPDATE`, node).Scan(&acked, &savedCommand, &savedExpiry, &next); err != nil {
			return err
		}
		if acked || snapshot.Epoch == 0 || s.now().Before(next) {
			skip = true
			return nil
		}
		if savedCommand != nil && savedExpiry != nil && s.now().Before(*savedExpiry) {
			command, expiry = *savedCommand, *savedExpiry
		} else {
			command, expiry = ids.New(ids.Command), s.now().Add(CommandLifetime)
		}
		payload, err := proto.Marshal(snapshot.Settings)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE infra.node_settings_delivery SET revision=$2,epoch=$3,command_id=$4,expires_at=$5,payload=$6,next_attempt_at=$7 WHERE node_id=$1`, node, snapshot.Revision, snapshot.Epoch, command, expiry, payload, s.now().Add(RetryInterval))
		return err
	})
	if err != nil || skip {
		return err
	}
	if s.Send == nil {
		return errors.New("node settings: sender unavailable")
	}
	return s.Send(ctx, node, command, expiry, snapshot)
}

// Sync drains bounded pages, isolating individual delivery failures. Periodic
// execution uses a dedicated queue so long backup jobs cannot starve revocation.
func (s *Service) Sync(ctx context.Context) error {
	after := ""
	var failures []error
	for {
		rows, err := s.Pool.Query(ctx, `SELECT node_id FROM infra.node_settings_delivery WHERE NOT acked AND node_id>$1 AND next_attempt_at<=$2 ORDER BY node_id LIMIT 100`, after, s.now())
		if err != nil {
			return err
		}
		nodes := []string{}
		for rows.Next() {
			var node string
			if err := rows.Scan(&node); err != nil {
				rows.Close()
				return err
			}
			nodes = append(nodes, node)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, node := range nodes {
			if err := s.deliver(ctx, node); err != nil {
				failures = append(failures, err)
			}
			after = node
		}
		if len(nodes) < 100 {
			return errors.Join(failures...)
		}
	}
}

// AcknowledgeTx is bound to node, enrollment epoch, command and latest revision.
// An old result cannot acknowledge a newer revocation; failure keeps retrying
// with a fresh command ID because the daemon journals terminal command results.
func (s *Service) AcknowledgeTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, command string, success bool) (bool, error) {
	if !ids.Valid(ids.Command, command) {
		return false, nil
	}
	var currentEpoch int64
	if err := tx.QueryRow(ctx, `SELECT enrollment_epoch FROM infra.nodes WHERE id=$1 FOR SHARE`, node).Scan(&currentEpoch); err != nil {
		return false, err
	}
	if currentEpoch != epoch {
		return false, nil
	}
	// SPEC-0010 D46 (TASK-0093): a success also keeps the applied revision
	// and enrollment, the source of Node.sftp_read_only_state.
	result, err := tx.Exec(ctx, `UPDATE infra.node_settings_delivery d SET acked=$4,command_id=CASE WHEN $4 THEN command_id ELSE NULL END,next_attempt_at=$5,acked_revision=CASE WHEN $4 THEN d.revision ELSE d.acked_revision END,acked_epoch=CASE WHEN $4 THEN d.epoch ELSE d.acked_epoch END FROM infra.nodes n WHERE d.node_id=$1 AND d.command_id=$2 AND d.epoch=$3 AND n.id=d.node_id AND n.enrollment_epoch=$3 AND n.settings_revision=d.revision`, node, command, epoch, success, s.now().Add(RetryInterval))
	return result.RowsAffected() > 0, err
}

// ApplyResultTx routes only this node/epoch's settings result to its outbox and
// stores its answer to the daemon settings. The caller holds the node with
// infra.Service.LockNode when the result has node settings.
func (s *Service) ApplyResultTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, result *daemonv1.CommandResult) (bool, error) {
	if result == nil {
		return false, nil
	}
	if !ids.Valid(ids.Command, result.GetCommandId()) {
		return false, nil
	}
	var requested uint64
	err := tx.QueryRow(ctx, `SELECT revision FROM infra.node_settings_delivery WHERE node_id=$1 AND epoch=$2 AND command_id=$3`, node, epoch, result.GetCommandId()).Scan(&requested)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := s.ApplyOutcomeTx(ctx, tx, node, epoch, result.GetNodeSettings()); err != nil {
		return false, err
	}
	success := result.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	if success && (result.GetNodeSettings() == nil || result.GetNodeSettings().GetSettingsRevision() < requested) {
		return true, nil
	}
	return s.AcknowledgeTx(ctx, tx, node, epoch, result.GetCommandId(), success)
}

// ApplyStatusTx recognizes pending settings commands during Hello replay.
func (s *Service) ApplyStatusTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, status *daemonv1.CommandStatus) (bool, error) {
	if status.GetResult() != nil {
		return s.ApplyResultTx(ctx, tx, node, epoch, status.GetResult())
	}
	if !ids.Valid(ids.Command, status.GetCommandId()) {
		return false, nil
	}
	var own bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM infra.node_settings_delivery WHERE node_id=$1 AND epoch=$2 AND command_id=$3)`, node, epoch, status.GetCommandId()).Scan(&own)
	return own, err
}

// BumpAllTx bumps the settings revision of every node in tx (a change of a
// panel setting that every node's snapshot carries, such as
// files.pull_enabled, SPEC-0014 D67(1), and files.editor_max_bytes, TASK-0691);
// the periodic Sync delivers it.
func BumpAllTx(ctx context.Context, tx pgx.Tx) error {
	var nodes []string
	if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(id ORDER BY id),'{}'::text[]) FROM infra.nodes`).Scan(&nodes); err != nil {
		return err
	}
	return BumpNodesTx(ctx, tx, nodes)
}
