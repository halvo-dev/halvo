package backups

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// CommandSender is the node-bound control channel, never called in a transaction.
type CommandSender interface {
	SendEpoch(context.Context, string, int64, *daemonv1.Command) error
}

var errNodePending = river.JobSnooze(5 * time.Second)

// A node that refuses a management effect (its result failed, or the
// command expired undelivered) gets a fresh command only with backoff and at
// most nodeEffectAttempts times per nodeEffectWindow; then the effect fails
// with errNodeRefused instead of looping every few seconds (TASK-0110
// AC-08: a target that did not own a transferred repository refused every
// restore-size stats with backup_wrong_node and kept the restore pending).
const (
	nodeEffectAttempts = 3
	nodeEffectBackoff  = 5 * time.Second
	nodeEffectWindow   = time.Hour
)

var errNodeRefused = problem.New(apierrors.BackupTargetUnavailable, "The node refused the repository operation.")

func (s *Service) nodeAccess(ctx context.Context, r Repository) (*daemonv1.RepositoryAccess, error) {
	key, err := s.open("repository/"+r.ID+"/server", r.ServerKey)
	if err != nil {
		return nil, err
	}
	return &daemonv1.RepositoryAccess{RepositoryId: r.ID, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: key.Reveal()}, nil
}

// nodeEffect durably reuses a command across job retries, including orphaned
// repositories. The secret-bearing protobuf is stored only envelope-encrypted.
func (s *Service) nodeEffect(ctx context.Context, r Repository, effect, operation string, build func(*daemonv1.Command) error) (*daemonv1.CommandResult, error) {
	var command string
	var state string
	var result []byte
	var expiry time.Time
	err := s.Pool.QueryRow(ctx, `SELECT command_id,state,result,expires_at FROM backups.management_commands WHERE repository_id=$1 AND effect=$2 ORDER BY created_at DESC,command_id DESC LIMIT 1`, r.ID, effect).Scan(&command, &state, &result, &expiry)
	if err == nil {
		if state == "succeeded" {
			var res daemonv1.CommandResult
			if err := proto.Unmarshal(result, &res); err != nil {
				return nil, err
			}
			return &res, nil
		}
		if state == "pending" || state == "accepted" {
			if !s.Clock.Now().After(expiry.Add(ClockAllowance)) {
				return nil, errNodePending
			}
			if _, err := s.Pool.Exec(ctx, `UPDATE backups.management_commands SET state='failed',completed_at=coalesce(completed_at,$2) WHERE command_id=$1 AND state IN ('pending','accepted')`, command, s.Clock.Now()); err != nil {
				return nil, err
			}
		}
		if err := s.nodeEffectRetry(ctx, r.ID, effect); err != nil {
			return nil, err
		}
	} else if !db.IsNoRows(err) {
		return nil, err
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var epoch int64
		// Node first, then repository: the global lock order also applies to orphans.
		if err := tx.QueryRow(ctx, `SELECT enrollment_epoch FROM infra.nodes WHERE id=$1 FOR SHARE`, r.NodeID).Scan(&epoch); err != nil {
			return err
		}
		command = ids.New(ids.Command)
		expiry := s.Clock.Now().Add(ExclusiveDuration(operation)).Truncate(time.Microsecond)
		cmd := &daemonv1.Command{CommandId: command, ExpiresAt: timestamppb.New(expiry)}
		if err := build(cmd); err != nil {
			return err
		}
		l := Lease{ID: "bls_" + strings.TrimPrefix(command, "cmd_"), RepositoryID: r.ID, NodeID: r.NodeID, Kind: "management", Epoch: epoch, AttemptID: command, Duration: ExclusiveDuration(operation), CommandExpiresAt: expiry, SnapshotIDs: cmd.GetForgetSnapshots().GetSnapshotIds(), YieldToAdmitted: routineNodeEffect(effect, operation)}
		if read, restore := readingNodeEffect(effect); read {
			l.Kind, l.NodeRead, l.Restore = "check", true, restore
		}
		lease, err := s.AcquireLeaseTx(ctx, tx, l)
		if err != nil {
			return err
		}
		payload, err := proto.Marshal(cmd)
		if err != nil {
			return err
		}
		sealed, err := s.seal("management/"+command, secret.FromBytes(payload))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO backups.management_commands(command_id,repository_id,node_id,epoch,operation,effect,state,payload,lease_id,expires_at,created_at) VALUES($1,$2,$3,$4,$5,$6,'pending',$7,$8,$9,$10)`, command, r.ID, r.NodeID, epoch, operation, effect, sealed, lease, expiry, s.Clock.Now()); err != nil {
			return err
		}
		// D103: unlike explicit acceptance-relative leases, the implicit hard
		// deadline is already fixed by the immutable Command envelope.
		if _, err := tx.Exec(ctx, `UPDATE backups.repository_leases SET confirmed_deadline=$2 WHERE id=$1`, lease, expiry); err != nil {
			return err
		}
		return s.enqueue(ctx, tx, JobArgs{Operation: "node_deliver", CommandID: command})
	})
	if err != nil {
		if !routineNodeEffect(effect, operation) {
			s.StopDigestBuild(ctx, err)
		}
		return nil, err
	}
	return nil, errNodePending
}

// restoreSizeEffect is the effect that measures a restore, before its ID.
const restoreSizeEffect = "restore-size/"

// readingNodeEffect reports the effects that share the repository with other
// readers, and the restore that a size is measured for. restic takes no lock for
// the listing and a shared one for the statistics (TASK-0774). Everything else
// stays alone: a sample only reads as well, but it may take hours, and the
// listing of a repository that is being deleted must not see another reader.
func readingNodeEffect(effect string) (reads bool, restore string) {
	if restore, ok := strings.CutPrefix(effect, restoreSizeEffect); ok {
		return true, restore
	}
	return strings.HasPrefix(effect, "scan/") || strings.HasPrefix(effect, "measure/"), ""
}

// routineNodeEffect reports background maintenance that no user waits for: the
// sweep's measurement and sample, the prune, and the snapshot scan after a
// backup.
func routineNodeEffect(effect, operation string) bool {
	return operation == "prune" || operation == "measure" || operation == "sample" || strings.HasPrefix(effect, "scan/")
}

// nodeEffectRetry admits a new command for an effect whose latest command
// failed: errNodeRefused after nodeEffectAttempts failures in the window, a
// snooze until the exponential backoff since the latest failure elapsed.
func (s *Service) nodeEffectRetry(ctx context.Context, repo, effect string) error {
	now := s.Clock.Now()
	var failures int
	var last *time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT count(*),max(coalesce(completed_at,expires_at)) FROM backups.management_commands WHERE repository_id=$1 AND effect=$2 AND state='failed' AND created_at>$3`, repo, effect, now.Add(-nodeEffectWindow)).Scan(&failures, &last); err != nil {
		return err
	}
	if failures >= nodeEffectAttempts {
		return errNodeRefused
	}
	if failures == 0 || last == nil {
		return nil
	}
	if wait := last.Add(nodeEffectBackoff << (failures - 1)).Sub(now); wait > 0 {
		return river.JobSnooze(wait)
	}
	return nil
}

// DeliverManagement retries delivery within the immutable management deadline.
// A lost result never releases the lease; it remains until fencing/proven expiry.
func (s *Service) DeliverManagement(ctx context.Context, id string) error {
	if s.Sender == nil {
		return unavailable()
	}
	var node, state string
	var epoch int64
	var sealed []byte
	var expiry time.Time
	err := s.Pool.QueryRow(ctx, `SELECT c.node_id,c.state,c.payload,c.expires_at,c.epoch FROM backups.management_commands c JOIN infra.nodes n ON n.id=c.node_id AND n.enrollment_epoch=c.epoch WHERE c.command_id=$1`, id).Scan(&node, &state, &sealed, &expiry, &epoch)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if state == "succeeded" || state == "failed" {
		return nil
	}
	if !s.Clock.Now().Before(expiry) {
		return nil
	}
	plain, err := s.open("management/"+id, sealed)
	if err != nil {
		return err
	}
	var cmd daemonv1.Command
	if err := proto.Unmarshal(plain.RevealBytes(), &cmd); err != nil {
		return err
	}
	if err := s.Sender.SendEpoch(ctx, node, epoch, &cmd); err != nil {
		return unavailable()
	}
	return errNodePending
}

// cleanManagementResult returns the bounded part of res that the panel stores,
// and how many tree digests of a listing it left out. field names the part that
// makes the result invalid; then there is nothing to store.
func cleanManagementResult(res *daemonv1.CommandResult) (clean *daemonv1.CommandResult, malformed int, field string) {
	clean = &daemonv1.CommandResult{CommandId: res.CommandId, Outcome: res.Outcome, CompletedAt: res.CompletedAt}
	if res.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		clean.ErrorCode = string(apierrors.BackupTargetUnavailable)
	}
	if m := res.GetManagement(); m != nil {
		if m.GetBackendBytes() > math.MaxInt64 || m.GetRawBytes() > math.MaxInt64 || m.GetSnapshotCount() > math.MaxInt64 || m.GetSampleFiles() > 64 || m.GetRestoreSizeBytes() > math.MaxInt64 || m.GetRestoreFileCount() > 10000000 {
			return nil, 0, "management"
		}
		for _, id := range []string{m.KeyId, m.ServerKeyId, m.RecoveryKeyId} {
			if id != "" && !snapshotID(id) {
				return nil, 0, "management"
			}
		}
		clean.Management = &daemonv1.ManagementOutcome{KeyId: m.KeyId, ServerKeyId: m.ServerKeyId, RecoveryKeyId: m.RecoveryKeyId, RawBytes: m.RawBytes, BackendBytes: m.BackendBytes, SnapshotCount: m.SnapshotCount, SampleOk: m.SampleOk, SampleFiles: m.SampleFiles}
		clean.Management.RestoreSizeBytes, clean.Management.RestoreFileCount = m.RestoreSizeBytes, m.RestoreFileCount
	}
	list := res.GetSnapshots()
	if list == nil {
		return clean, 0, ""
	}
	if len(list.Snapshots) > 1000 || len(list.NextCursor) > 4096 || strings.Contains(list.NextCursor, "\x00") {
		return nil, 0, "snapshots"
	}
	clean.Snapshots = &daemonv1.SnapshotList{Truncated: list.Truncated, NextCursor: list.NextCursor, CursorReset: list.CursorReset}
	for _, info := range list.Snapshots {
		if info == nil || !snapshotID(info.Id) || len(info.Tags) > 32 {
			return nil, 0, "snapshots"
		}
		// A missing time is the zero time, as in restic's own output.
		at := info.Time
		if at == nil {
			at = timestamppb.New(time.Time{})
		}
		if at.CheckValid() != nil {
			return nil, 0, "snapshots"
		}
		tree := info.TreeId
		if _, ok := contentDigest(tree); !ok {
			tree = ""
			malformed++
		}
		for _, tag := range info.Tags {
			if len(tag) > 512 || strings.ContainsAny(tag, "\x00\r\n") {
				return nil, 0, "snapshots"
			}
		}
		clean.Snapshots.Snapshots = append(clean.Snapshots.Snapshots, &daemonv1.SnapshotInfo{Id: info.Id, Time: at, Tags: info.Tags, TreeId: tree})
	}
	return clean, malformed, ""
}

// ApplyManagementResultTx consumes only this node's matching-epoch command and
// whitelists its bounded outcome. Raw detail/stderr never enters an API or log.
func (s *Service) ApplyManagementResultTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, res *daemonv1.CommandResult) (bool, error) {
	if res == nil {
		return false, nil
	}
	var repo, lease, state, operation, effect string
	err := tx.QueryRow(ctx, `SELECT repository_id,lease_id,state,operation,effect FROM backups.management_commands WHERE command_id=$1 AND node_id=$2 AND epoch=$3`, res.GetCommandId(), node, epoch).Scan(&repo, &lease, &state, &operation, &effect)
	if db.IsNoRows(err) {
		// SPEC-0006 D122, D124: panel profile commands and DropBackupExport
		// have no repository.
		if found, err := s.applyExportDropResultTx(ctx, tx, node, epoch, res); err != nil || found {
			return found, err
		}
		return s.ApplyProfileResultTx(ctx, tx, node, epoch, res)
	}
	if err != nil {
		return true, err
	}
	if state == "succeeded" || state == "failed" {
		return true, nil
	}
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repo).Scan(&locked); err != nil {
		return true, err
	}
	if err := tx.QueryRow(ctx, `SELECT state FROM backups.management_commands WHERE command_id=$1 AND node_id=$2 AND epoch=$3 FOR UPDATE`, res.GetCommandId(), node, epoch).Scan(&state); err != nil {
		if db.IsNoRows(err) {
			return true, nil // removed meanwhile (pruneManagementCommands)
		}
		return true, err
	}
	if state == "succeeded" || state == "failed" {
		return true, nil
	}
	clean, malformed, field := cleanManagementResult(res)
	if field != "" {
		// An error here would fail the message of the node, which sends the
		// result again. The command fails instead, and its lease ends.
		s.Logger.WarnContext(ctx, "Rejected repository management result", "command_id", res.GetCommandId(), "field", field)
		clean = &daemonv1.CommandResult{CommandId: res.CommandId, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, CompletedAt: res.CompletedAt, ErrorCode: string(apierrors.BackupTargetUnavailable)}
	}
	s.malformedDigests(ctx, res.GetCommandId(), malformed)
	data, err := proto.Marshal(clean)
	if err != nil {
		return true, err
	}
	next := "failed"
	if clean.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		next = "succeeded"
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.management_commands SET state=$2,result=$3,completed_at=$4 WHERE command_id=$1`, res.GetCommandId(), next, data, s.Clock.Now()); err != nil {
		return true, err
	}
	if next == "failed" {
		if _, err := tx.Exec(ctx, `UPDATE backups.recovery_rotations SET error_code='backup_target_unavailable' WHERE repository_id=$1 AND $2 LIKE rotation_id||'/%'`, repo, effect); err != nil {
			return true, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO backups.maintenance_results(repository_id,operation,checked_at,ok) VALUES($1,$2,$3,false) ON CONFLICT(repository_id,operation) DO UPDATE SET checked_at=excluded.checked_at,ok=false,event_seq=excluded.event_seq`, repo, operation, s.Clock.Now()); err != nil {
			return true, err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, lease, s.Clock.Now())
	return true, err
}

// ApplyManagementAcceptedTx records acceptance only inside the authenticated epoch.
func (s *Service) ApplyManagementAcceptedTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, id string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE backups.management_commands SET state='accepted' WHERE command_id=$1 AND node_id=$2 AND epoch=$3 AND state='pending'`, id, node, epoch)
	if err != nil || tag.RowsAffected() > 0 {
		return tag.RowsAffected() > 0, err
	}
	// SPEC-0006 D122: profile results are synchronous; an acceptance of a
	// profile command of this node changes nothing.
	var own bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.profile_locations WHERE pending_command=$1 AND node_id=$2 AND pending_epoch=$3)`, id, node, epoch).Scan(&own)
	return own, err
}

func (s *Service) nodeWork(ctx context.Context, r Repository, op, runID string) error {
	access, err := s.nodeAccess(ctx, r)
	if err != nil {
		return err
	}
	var build func(*daemonv1.Command) error
	switch op {
	case "init":
		build = func(c *daemonv1.Command) error {
			var pass secret.Secret
			var err error
			if len(r.RecoveryPending) > 0 {
				pass, err = s.open("repository/"+r.ID+"/recovery", r.RecoveryPending)
				if err != nil {
					return err
				}
			}
			c.Action = &daemonv1.Command_InitRepository{InitRepository: &daemonv1.InitRepository{Repository: access, RecoveryPassword: pass.Reveal(), RecoveryFile: r.RecoveryFile}}
			return nil
		}
	case "prune":
		build = func(c *daemonv1.Command) error {
			c.Action = &daemonv1.Command_PruneRepository{PruneRepository: &daemonv1.PruneRepository{Repository: access}}
			return nil
		}
	case "unlock":
		build = func(c *daemonv1.Command) error {
			c.Action = &daemonv1.Command_UnlockRepository{UnlockRepository: &daemonv1.UnlockRepository{Repository: access}}
			return nil
		}
	case "measure":
		build = func(c *daemonv1.Command) error {
			c.Action = &daemonv1.Command_RepositoryStats{RepositoryStats: &daemonv1.RepositoryStats{Repository: access, Mode: daemonv1.StatsMode_STATS_MODE_RAW_DATA}}
			return nil
		}
	case "check":
		return s.recordMaintenance(ctx, r.ID, op, true) // D28: monthly restic check is gateway-only.
	case "sample":
		var snapshot string
		if err := s.Pool.QueryRow(ctx, `SELECT snapshot_id FROM backups.backups WHERE repository_id=$1 AND state='succeeded' AND deleted_at IS NULL ORDER BY id DESC LIMIT 1`, r.ID).Scan(&snapshot); err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return err
		}
		build = func(c *daemonv1.Command) error {
			c.Action = &daemonv1.Command_SampleRestore{SampleRestore: &daemonv1.SampleRestore{Repository: access, SnapshotId: snapshot, MaxFiles: 64, MaxBytes: 256 << 20}}
			return nil
		}
	default:
		return errors.New("backups: unsupported node management operation")
	}
	effect := op
	if op != "init" {
		effect = op + "/" + runID
	}
	res, err := s.nodeEffect(ctx, r, effect, op, build)
	if err != nil {
		return err
	}
	if op == "init" {
		m := res.GetManagement()
		if m.GetServerKeyId() == "" {
			return unavailable()
		}
		_, err = s.Pool.Exec(ctx, `UPDATE backups.repositories SET server_restic_key_id=$2,recovery_restic_key_id=nullif($3,''),recovery_missing=($3='') WHERE id=$1 AND server_restic_key_id IS NULL`, r.ID, m.GetServerKeyId(), m.GetRecoveryKeyId())
		if err != nil {
			return err
		}
		if err := s.runRecovery(ctx, r.ID); err != nil {
			return err
		}
		_, err = s.Pool.Exec(ctx, `UPDATE backups.repositories SET state='ready',recovery_password_pending=NULL WHERE id=$1`, r.ID)
		return err
	}
	if op == "measure" {
		m := res.GetManagement()
		_, err = s.Pool.Exec(ctx, `UPDATE backups.repositories SET used_bytes=$2,raw_bytes=$3,used_measured_at=$4,raw_bytes_measured_at=$4 WHERE id=$1`, r.ID, m.GetBackendBytes(), m.GetRawBytes(), s.Clock.Now())
		return err
	}
	if op == "sample" && !res.GetManagement().GetSampleOk() {
		return s.recordMaintenance(ctx, r.ID, op, false)
	}
	if err := s.recordMaintenance(ctx, r.ID, op, true); err != nil {
		return err
	}
	if op == "prune" {
		// Not in the transaction below, which can reach a server after a restore
		// and so must not hold the repository. A retry of the job clears it, too.
		if err := clearRefusal(ctx, s.Pool, r.ID); err != nil {
			return err
		}
		return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return s.AfterBackupTx(ctx, tx, r.ID) })
	}
	return nil
}
