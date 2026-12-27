package backups

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// lockCommandTx locks a command of the node and the epoch and reads it again.
// Anything else is not found and not locked (S-04).
func lockCommandTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, id string) (operationCommand, bool, error) {
	c, err := readCommand(ctx, tx, id)
	if db.IsNoRows(err) {
		return c, false, nil
	}
	if err != nil {
		return c, true, err
	}
	if c.node != node || c.epoch != epoch {
		return c, false, nil
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM backups.operation_commands WHERE id=$1 FOR UPDATE`, id).Scan(&id); err != nil {
		if db.IsNoRows(err) {
			return c, false, nil // removed meanwhile (pruneOperationCommands)
		}
		return c, true, err
	}
	c, err = readCommand(ctx, tx, id)
	return c, true, err
}

// lockSubjectTx locks what a locked command writes: its server, if there is
// one, and then its repository. The end of a safety backup starts the restore
// that waits for it, whose backup may be in another repository
// (startSafetyRestoreTx), hence the recovery lock between them.
func lockSubjectTx(ctx context.Context, tx pgx.Tx, c operationCommand) error {
	if c.server != "" {
		var server string
		if err := tx.QueryRow(ctx, `SELECT id FROM servers.servers WHERE id=$1 FOR UPDATE`, c.server).Scan(&server); err != nil {
			return err
		}
	}
	if err := shareRecoveryTx(ctx, tx); err != nil {
		return err
	}
	var repo string
	return tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, c.repo).Scan(&repo)
}

func (s *Service) lockOperationTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, id string) (operationCommand, bool, error) {
	c, found, err := lockCommandTx(ctx, tx, node, epoch, id)
	if err != nil || !found {
		return c, found, err
	}
	return c, true, lockSubjectTx(ctx, tx, c)
}

// lockReportedTx is lockOperationTx for a report of the daemon. A final command
// changes nothing any more, so only its own row is locked: the daemon lists a
// finished operation for days, and its server may be on another node by then
// (S-04; servers LockNodeServers leaves it out, too).
func (s *Service) lockReportedTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, id string) (operationCommand, bool, error) {
	c, found, err := lockCommandTx(ctx, tx, node, epoch, id)
	if err != nil || !found || c.final() {
		return c, found, err
	}
	return c, true, lockSubjectTx(ctx, tx, c)
}

func (c operationCommand) final() bool {
	return c.state == "succeeded" || c.state == "failed" || c.state == "fenced"
}

// AttemptCommandsTx returns the operation commands of the node with the given
// attempts. A fenced entry of a Hello settles its attempt's operation
// (ReconcileFencedTx), whatever command the entry names.
func (s *Service) AttemptCommandsTx(ctx context.Context, tx pgx.Tx, node string, attempts []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM backups.operation_commands WHERE node_id=$1 AND attempt_id=ANY($2)`, node, attempts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// OwnOperation lets the transport route malformed reports to this consumer's
// durable rejection path without relaxing validation for unknown/foreign IDs.
// Mutation repeats the node/epoch binding under the node transaction lock.
func (s *Service) OwnOperation(ctx context.Context, node string, epoch int64, id string) (bool, error) {
	if id == "" || len(id) > 64 {
		return false, nil
	}
	var own bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.operation_commands WHERE id=$1 AND node_id=$2 AND epoch=$3)`, id, node, epoch).Scan(&own)
	return own, err
}

// ApplyOperationAcceptedTx is used for live acknowledgments and Hello replay.
func (s *Service) ApplyOperationAcceptedTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, id string, deadline time.Time) (bool, error) {
	c, found, err := s.lockReportedTx(ctx, tx, node, epoch, id)
	if err != nil || !found {
		return found, err
	}
	if c.state != "pending" && c.state != "uncertain" {
		return true, nil
	}
	var maxSeconds int64
	if c.lease == nil {
		return true, s.rejectOperationTx(ctx, tx, c, "lease", true)
	}
	if err := tx.QueryRow(ctx, `SELECT max_duration_seconds FROM backups.repository_leases WHERE id=$1`, c.lease).Scan(&maxSeconds); err != nil {
		return true, err
	}
	latest := c.expires.Add(time.Duration(maxSeconds) * time.Second)
	if deadline.IsZero() || deadline.Before(c.created.Add(-ClockAllowance)) || deadline.After(latest.Add(ClockAllowance)) {
		return true, s.rejectOperationTx(ctx, tx, c, "execution_deadline", true)
	}
	deadline = minTime(deadline, latest)
	if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET state='accepted',accepted_at=coalesce(accepted_at,$2),execution_deadline=$3 WHERE id=$1`, id, s.Clock.Now(), deadline); err != nil {
		return true, err
	}
	switch c.kind {
	case "backup":
		_, err = tx.Exec(ctx, `UPDATE backups.backups SET state='running',started_at=coalesce(started_at,$3),execution_deadline=$4,overall_deadline=CASE WHEN attempts=1 THEN $4 ELSE overall_deadline END WHERE id=$1 AND attempt_id=$2 AND state IN ('pending','running','uncertain')`, c.op, c.attempt, s.Clock.Now(), deadline)
	case "restore":
		if _, err = tx.Exec(ctx, `UPDATE backups.restores SET state='running' WHERE id=$1 AND state IN ('pending','running','uncertain')`, c.op); err == nil {
			_, err = tx.Exec(ctx, `UPDATE servers.servers SET restore_state='running' WHERE id=$1 AND restore_id=$2`, c.server, c.op)
		}
	}
	return true, err
}

// restorableEntries revalidates the D111 counts (T-K06). Both zero is an older
// daemon (unknown, stored as NULL); otherwise the ceiling is positive, both fit
// int64 and the entries include at least every reported file.
func restorableEntries(b *daemonv1.BackupOutcome) (entries, ceiling *int64, ok bool) {
	e, c := b.GetEntries(), b.GetRestorableEntryCeiling()
	if e == 0 && c == 0 {
		return nil, nil, true
	}
	if c == 0 || e > math.MaxInt64 || c > math.MaxInt64 || e < b.GetFiles() {
		return nil, nil, false
	}
	ei, ci := int64(e), int64(c)
	return &ei, &ci, true
}

func validReceipt(out *daemonv1.BackupOutcome, attempt string) bool {
	receipt := out.GetReceipt()
	if out == nil || receipt == nil || receipt.GetAttemptId() != attempt || !snapshotID(receipt.GetSnapshotId()) || receipt.GetSnapshotId() != out.GetSnapshotId() || (receipt.GetExitCode() != 0 && receipt.GetExitCode() != 3) || len(receipt.GetSummary()) == 0 || len(receipt.GetSummary()) > 16<<10 {
		return false
	}
	var summary struct {
		MessageType string `json:"message_type"`
		SnapshotID  string `json:"snapshot_id"`
	}
	return json.Unmarshal(receipt.Summary, &summary) == nil && summary.MessageType == "summary" && summary.SnapshotID == receipt.SnapshotId
}

// ApplyOperationResultTx applies only a node/epoch/command-bound terminal
// receipt. A late result from a fenced predecessor cannot settle its successor.
func (s *Service) ApplyOperationResultTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, res *daemonv1.CommandResult) (bool, error) {
	if res == nil {
		return false, nil
	}
	c, found, err := s.lockReportedTx(ctx, tx, node, epoch, res.CommandId)
	if err != nil || !found {
		return found, err
	}
	if c.final() {
		return true, nil
	}
	success := res.Outcome == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	if success && res.ErrorCode != "" || !success && res.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
		return true, s.rejectOperationTx(ctx, tx, c, "outcome", false)
	}
	now := s.Clock.Now()
	finish := now
	if res.CompletedAt != nil && !res.CompletedAt.IsValid() {
		return true, s.rejectOperationTx(ctx, tx, c, "completed_at", false)
	}
	if res.CompletedAt != nil {
		finish = res.CompletedAt.AsTime()
	}
	if finish.Before(c.created.Add(-ClockAllowance)) || finish.After(now.Add(ClockAllowance)) {
		return true, s.rejectOperationTx(ctx, tx, c, "completed_at", false)
	}
	finish = maxTime(c.created, minTime(finish, now))
	code := apierrors.Code(res.ErrorCode)
	if !success {
		if _, ok := apierrors.Describe(code); !ok {
			code = apierrors.BackupFailed
		}
	}
	state := "failed"
	if success {
		state = "succeeded"
	}
	switch c.kind {
	case "backup":
		if success && !validReceipt(res.GetBackup(), c.attempt) {
			return true, s.rejectOperationTx(ctx, tx, c, "receipt", false)
		}
		if !success {
			start := c.created
			var accepted *time.Time
			if err := tx.QueryRow(ctx, `SELECT accepted_at FROM backups.operation_commands WHERE id=$1`, c.id).Scan(&accepted); err != nil {
				return true, err
			}
			if accepted != nil {
				start = *accepted
			}
			finish = maxTime(start, finish)
			// Gateway evidence and receipt arrival share the panel clock. The
			// node's completion clock must not shorten the correlation window.
			code, err = s.ClassifyFailedAttemptTx(ctx, tx, c.repo, start.Add(-ClockAllowance), now.Add(ClockAllowance), code)
			if err != nil {
				if problem.CodeOf(err) == apierrors.ValidationFailed {
					return true, s.rejectOperationTx(ctx, tx, c, "attempt_window", false)
				}
				return true, err
			}
			tag, err := tx.Exec(ctx, `UPDATE backups.backups SET state='failed',error_code=$3,started_at=coalesce(started_at,$4),finished_at=$5,progress=NULL WHERE id=$1 AND attempt_id=$2 AND state IN ('pending','running','uncertain')`, c.op, c.attempt, string(code), start, finish)
			if err != nil {
				return true, err
			}
			if tag.RowsAffected() > 0 {
				if err := s.recordBackupFailTx(ctx, tx, c.server, c.op, string(code)); err != nil {
					return true, err
				}
			}
		} else {
			b := res.GetBackup()
			r := b.GetReceipt()
			if b.BytesAdded > math.MaxInt64 || b.TotalBytes > math.MaxInt64 || b.Files > math.MaxInt64 || r.UnreadableFiles > math.MaxInt64 || b.RepositoryRawBytes > math.MaxInt64 {
				return true, s.rejectOperationTx(ctx, tx, c, "receipt_summary", false)
			}
			entries, ceiling, ok := restorableEntries(b)
			if !ok {
				return true, s.rejectOperationTx(ctx, tx, c, "receipt_entries", false)
			}
			digest, ok := contentDigest(b.GetTreeId())
			if !ok {
				s.malformedDigests(ctx, c.id, 1)
			}
			var duplicate bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.backups WHERE repository_id=$1 AND snapshot_id=$2 AND id<>$3)`, c.repo, b.SnapshotId, c.op).Scan(&duplicate); err != nil {
				return true, err
			}
			if duplicate {
				return true, s.rejectOperationTx(ctx, tx, c, "receipt_snapshot", false)
			}
			tag, err := tx.Exec(ctx, `UPDATE backups.backups SET state='succeeded',safety_receipt=true,error_code=NULL,snapshot_id=$3,bytes_added=$4,total_bytes=$5,files=$6,incomplete=$7,unreadable_files=$8,warning=CASE WHEN $7 THEN 'Some files could not be read.' ELSE NULL END,finished_at=$9,progress=NULL,entries=$10,restorable_entry_ceiling=$11,content_digest=$12 WHERE id=$1 AND attempt_id=$2 AND state IN ('pending','running','uncertain')`, c.op, c.attempt, b.SnapshotId, int64(b.BytesAdded), int64(b.TotalBytes), int64(b.Files), r.ExitCode == 3, int64(r.UnreadableFiles), finish, entries, ceiling, digest)
			if err != nil {
				return true, err
			}
			if tag.RowsAffected() > 0 {
				if err := s.recordSystemTx(ctx, tx, c.server, c.op, genactivity.ServerBackupComplete,
					map[string]any{"bytes": int64(b.TotalBytes), "incomplete": r.ExitCode == 3}); err != nil {
					return true, err
				}
				if err := s.queueDigestBuildTx(ctx, tx, c.op, c.node); err != nil {
					return true, err
				}
			}
		}
		if err := s.AfterBackupTx(ctx, tx, c.repo); err != nil {
			return true, err
		}
	case "restore":
		phase := res.GetRestore().GetPhaseReached()
		if phase < daemonv1.RestorePhase_RESTORE_PHASE_ACCEPTED || phase > daemonv1.RestorePhase_RESTORE_PHASE_DONE {
			return true, s.rejectOperationTx(ctx, tx, c, "phase_reached", false)
		}
		if success && phase != daemonv1.RestorePhase_RESTORE_PHASE_DONE {
			return true, s.rejectOperationTx(ctx, tx, c, "phase_reached", false)
		}
		phaseName := restorePhase(phase)
		var errorCode *string
		if !success {
			x := string(code)
			errorCode = &x
		}
		count, sample := s.restoreSkips(ctx, c.op, res.GetRestore())
		if _, err := tx.Exec(ctx, `UPDATE backups.restores SET state=$2,error_code=$3,phase_reached=$4,finished_at=$5,skipped_absolute_symlinks=$6,skipped_sample=$7 WHERE id=$1`, c.op, state, errorCode, phaseName, finish, count, sample); err != nil {
			return true, err
		}
		if success {
			skipped := int64(0) // an older daemon reports no count (SPEC-0006 D112)
			if count != nil {
				skipped = *count
			}
			err = s.recordRestoreTx(ctx, tx, c, genactivity.ServerBackupRestoreComplete, map[string]any{"skipped_absolute_symlinks": skipped})
		} else {
			err = s.recordRestoreTx(ctx, tx, c, genactivity.ServerBackupRestoreFail, map[string]any{"error_type": problemURN(string(code))})
		}
		if err != nil {
			return true, err
		}
		if err := servers.SettleProvisioningRestoreTx(ctx, tx, s.Inserter, c.server, c.op, success); err != nil {
			return true, err
		}
		if success || phase < daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING {
			_, err = tx.Exec(ctx, `UPDATE servers.servers SET restore_state=NULL,restore_id=NULL,restore_progress=NULL WHERE id=$1 AND restore_id=$2`, c.server, c.op)
		} else {
			_, err = tx.Exec(ctx, `UPDATE servers.servers SET restore_state='failed',restore_progress=NULL WHERE id=$1 AND restore_id=$2`, c.server, c.op)
		}
		if err != nil {
			return true, err
		}
		var origin *string
		if err := tx.QueryRow(ctx, `SELECT server_id FROM backups.repositories WHERE id=$1`, c.repo).Scan(&origin); err != nil {
			return true, err
		}
		if origin == nil || *origin != c.server {
			if err := s.enqueue(ctx, tx, JobArgs{Operation: "credential_rotate", RepositoryID: c.repo}); err != nil {
				return true, err
			}
		}
	case "compare":
		var data []byte
		var errorCode *string
		if success {
			result, err := comparisonResult(res.GetCompareBackup())
			if err != nil {
				return true, s.rejectOperationTx(ctx, tx, c, "comparison", false)
			}
			data, err = json.Marshal(result)
			if err != nil {
				return true, err
			}
		} else {
			if code == apierrors.ValidationFailed && res.GetCompareBackup() == nil {
				code = apierrors.FeatureUnavailable
			}
			x := string(code)
			errorCode = &x
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.comparisons SET state=$2,error_code=$3,result=$4,finished_at=$5 WHERE id=$1 AND state='pending'`, c.op, state, errorCode, data, finish); err != nil {
			return true, err
		}
	case "download":
		var errorCode *string
		if !success {
			x := string(code)
			errorCode = &x
		}
		if err := s.settleDownloadTx(ctx, tx, c, errorCode); err != nil {
			return true, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET state=$2,completed_at=$3,payload=NULL WHERE id=$1`, c.id, state, finish); err != nil {
		return true, err
	}
	// A successful Prepare is not the end of the stream lease.
	if c.kind == "download" && success {
		return true, s.settleStreamTx(ctx, tx, c.op)
	}
	_, err = tx.Exec(ctx, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, c.lease, now)
	return true, err
}

func restorePhase(p daemonv1.RestorePhase) string {
	switch p {
	case 1:
		return "accepted"
	case 2:
		return "stopped"
	case 3:
		return "admitted"
	case 4:
		return "extracting"
	case 5:
		return "verified"
	case 6:
		return "publishing"
	case 7:
		return "quota_restored"
	case 8:
		return "done"
	}
	return ""
}

// ApplyProgressTx persists only the current live operation/attempt and node.
func (s *Service) ApplyProgressTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, p *daemonv1.BackupProgress) error {
	if epoch < 0 || p == nil || p.GetEpoch() != uint64(epoch) || p.BytesDone > math.MaxInt64 || p.BytesTotal > math.MaxInt64 || p.Permille > 1000 || p.BytesTotal == 0 && p.Permille != 0 {
		return nil
	}
	data, err := json.Marshal(map[string]any{"operation_id": p.OperationId, "bytes_done": p.BytesDone, "bytes_total": p.BytesTotal, "permille": p.Permille, "updated_at": s.Clock.Now()})
	if err != nil {
		return err
	}
	switch p.Kind {
	case daemonv1.ProgressKind_PROGRESS_KIND_BACKUP:
		_, err = tx.Exec(ctx, `UPDATE backups.backups b SET progress=$6 FROM backups.operation_commands c WHERE b.id=$1 AND b.server_id=$2 AND b.attempt_id=$3 AND b.state IN ('pending','running') AND b.deleted_at IS NULL AND c.operation_id=b.id AND c.attempt_id=b.attempt_id AND c.node_id=$4 AND c.epoch=$5 AND c.state='accepted'`, p.OperationId, p.ServerId, p.AttemptId, node, epoch, data)
	case daemonv1.ProgressKind_PROGRESS_KIND_RESTORE:
		if p.OperationId != p.AttemptId {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE servers.servers s SET restore_progress=$5 FROM backups.operation_commands c WHERE s.id=$1 AND s.restore_id=$2 AND s.restore_state IN ('pending','running') AND c.operation_id=$2 AND c.server_id=s.id AND c.node_id=$3 AND c.epoch=$4 AND c.state='accepted'`, p.ServerId, p.OperationId, node, epoch, data)
	}
	return err
}

func (s *Service) proofTx(ctx context.Context, tx pgx.Tx, c operationCommand) (bool, error) {
	if c.final() {
		return true, nil
	}
	var proven bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.repository_leases WHERE id=$1 AND (ended_at IS NOT NULL OR $2>coalesce(confirmed_deadline,command_expires_at+make_interval(secs=>max_duration_seconds::double precision))+interval '2 minutes'))`, c.lease, s.Clock.Now()).Scan(&proven)
	return proven, err
}

// ReconcileFencedTx gives a backup at most one new explicit attempt (D84).
func (s *Service) ReconcileFencedTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, attempt string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM backups.operation_commands WHERE node_id=$1 AND epoch<=$2 AND attempt_id=$3`, node, epoch, attempt).Scan(&id)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	c, err := readCommand(ctx, tx, id)
	if err != nil {
		return err
	}
	c, _, err = s.lockReportedTx(ctx, tx, node, c.epoch, id)
	if err != nil {
		return err
	}
	if c.final() {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET state='fenced',payload=NULL,completed_at=$2 WHERE id=$1`, id, s.Clock.Now()); err != nil {
		return err
	}
	if c.kind != "backup" {
		return s.failOperationTx(ctx, tx, c, "backup_interrupted", true)
	}
	return s.retryBackupTx(ctx, tx, c)
}

func (s *Service) retryBackupTx(ctx context.Context, tx pgx.Tx, c operationCommand) error {
	if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET state='failed',payload=NULL,completed_at=coalesce(completed_at,$2) WHERE id=$1 AND state IN ('pending','accepted','uncertain')`, c.id, s.Clock.Now()); err != nil {
		return err
	}
	var attempts int
	var deadline time.Time
	if err := tx.QueryRow(ctx, `SELECT attempts,coalesce(overall_deadline,execution_deadline) FROM backups.backups WHERE id=$1 AND attempt_id=$2 AND state IN ('pending','running','uncertain') FOR UPDATE`, c.op, c.attempt).Scan(&attempts, &deadline); err != nil {
		if db.IsNoRows(err) {
			return nil
		}
		return err
	}
	v, err := loadServer(ctx, tx, c.server, false)
	if err != nil && problem.CodeOf(err) != apierrors.NotFound {
		return err
	}
	// The second attempt would go to the source of a running transfer. The
	// server is locked, as in the start of a transfer (TASK-0652).
	moving, activeErr := transferstate.Active(ctx, tx, c.server)
	if activeErr != nil {
		return activeErr
	}
	if attempts >= 2 || !s.Clock.Now().Before(deadline) || err != nil || moving || v.deleting || v.suspended || operationGate(v) != nil {
		_, err := tx.Exec(ctx, `UPDATE backups.backups SET state='failed',error_code='backup_interrupted',finished_at=$2,progress=NULL WHERE id=$1`, c.op, s.Clock.Now())
		if err != nil {
			return err
		}
		if err := s.recordBackupFailTx(ctx, tx, c.server, c.op, string(apierrors.BackupInterrupted)); err != nil {
			return err
		}
		return s.AfterBackupTx(ctx, tx, c.repo)
	}
	attempt := ids.New(ids.BackupAttempt)
	if _, err := tx.Exec(ctx, `UPDATE backups.backups SET state='pending',attempt_id=$2,attempts=attempts+1,progress=NULL,started_at=NULL WHERE id=$1`, c.op, attempt); err != nil {
		return err
	}
	if err := s.queueOperationTx(ctx, tx, v, c.repo, "backup", c.op, attempt, minTime(deadline, s.Clock.Now().Add(5*time.Minute))); err != nil {
		return err
	}
	return s.AfterBackupTx(ctx, tx, c.repo)
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// ForceFail requires the same process-end proof as every other settlement.
func (s *Service) ForceFail(ctx context.Context, sub authz.Subject, id string) error {
	if err := s.checkBackup(ctx, sub, permissions.AdminBackupsManage, id); err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var command, node string
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT c.id,c.node_id,c.epoch FROM backups.operation_commands c JOIN backups.backups b ON b.attempt_id=c.attempt_id WHERE b.id=$1 AND b.deleted_at IS NULL`, id).Scan(&command, &node, &epoch); err != nil {
			return domainError(err)
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR SHARE`, node).Scan(&node); err != nil {
			return err
		}
		c, _, err := s.lockOperationTx(ctx, tx, node, epoch, command)
		if err != nil {
			return err
		}
		proven, err := s.proofTx(ctx, tx, c)
		if err != nil {
			return err
		}
		if !proven {
			return problem.New(apierrors.BackupBusy, "The attempt may still be running.")
		}
		tag, err := tx.Exec(ctx, `UPDATE backups.backups SET state='failed',error_code='backup_interrupted',finished_at=$2,progress=NULL WHERE id=$1 AND state IN ('pending','running','uncertain')`, id, s.Clock.Now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return problem.New(apierrors.BackupBusy, "The backup attempt is already terminal.")
		}
		// SPEC-0008 D56: the admin's force-fail, and the backup's failure
		// (backup_finished mail, webhooks) as one batch.
		server, owner, err := backupServer(ctx, tx, id)
		if err != nil {
			return err
		}
		batch := activity.NewBatchID()
		ev := activity.With(activity.Origin(ctx, sub), genactivity.AdminBackupForceFail, map[string]any{}, adminBackupSubjects(server, id)...)
		ev.ServerID, ev.BatchID = server, batch
		if err := s.record(ctx, tx, ev); err != nil {
			return err
		}
		// An orphaned backup (its server deleted) has no server event and
		// nobody to mail, like every other outcome (recordSystemTx).
		if s.Recorder != nil && server != "" {
			base, err := activity.ServerOrigin(ctx, tx, sub, server, owner)
			if err != nil {
				return err
			}
			base.BatchID = batch
			if err := s.record(ctx, tx, activity.With(base, genactivity.ServerBackupFail, map[string]any{"error_type": problemURN(string(apierrors.BackupInterrupted))}, subject("backup", id))); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET state='failed',payload=NULL,completed_at=$2 WHERE id=$1 AND state IN ('pending','accepted','uncertain')`, command, s.Clock.Now()); err != nil {
			return err
		}
		return s.AfterBackupTx(ctx, tx, c.repo)
	})
}

// SweepOperations bounds each pass and never settles an accepted attempt from
// silence or a snapshot lookup. Lease proof is checked from durable rows.
func (s *Service) SweepOperations(ctx context.Context) error {
	if err := s.sweepOperationCommands(ctx, nil); err != nil {
		return err
	}
	if err := s.sweepOperationHistory(ctx); err != nil {
		return err
	}
	return s.sweepDigestBuilds(ctx)
}

// PruneStaleAttempts reconciles overdue backup attempts older than cutoff
// using the same lease and process-end proof as the maintenance worker.
func (s *Service) PruneStaleAttempts(ctx context.Context, cutoff time.Time) error {
	return s.sweepOperationCommands(ctx, &cutoff)
}

func (s *Service) sweepOperationCommands(ctx context.Context, cutoff *time.Time) error {
	now := s.Clock.Now()
	rows, err := s.Pool.Query(ctx, `SELECT id FROM backups.operation_commands
 WHERE ((state='pending' AND expires_at<$1) OR (state='accepted' AND execution_deadline<$1) OR state='uncertain')
 AND ($2::timestamptz IS NULL OR (operation='backup' AND created_at<$2))
 ORDER BY coalesce(last_swept_at,created_at),id LIMIT 1000`, now, cutoff)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var failures error
	for _, id := range ids {
		err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			c, err := readCommand(ctx, tx, id)
			if err != nil {
				return err
			}
			var node string
			if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR SHARE`, c.node).Scan(&node); err != nil {
				return err
			}
			c, _, err = s.lockOperationTx(ctx, tx, c.node, c.epoch, id)
			if err != nil {
				return err
			}
			due := c.state == "uncertain" ||
				(c.state == "pending" && c.expires.Before(now)) ||
				(c.state == "accepted" && c.deadline != nil && c.deadline.Before(now))
			if !due {
				return nil
			}
			if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET last_swept_at=$2 WHERE id=$1`, id, s.Clock.Now()); err != nil {
				return err
			}
			if c.state == "pending" && (c.payload == nil || c.unsent) {
				if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET state='failed',completed_at=$2 WHERE id=$1`, id, s.Clock.Now()); err != nil {
					return err
				}
				if c.kind == "backup" {
					tag, err := tx.Exec(ctx, `UPDATE backups.backups SET state='failed',error_code='command_expired',finished_at=$3,progress=NULL WHERE id=$1 AND attempt_id=$2`, c.op, c.attempt, s.Clock.Now())
					if err != nil || tag.RowsAffected() == 0 {
						return err
					}
					if err := s.recordBackupFailTx(ctx, tx, c.server, c.op, string(apierrors.CommandExpired)); err != nil {
						return err
					}
					return s.settleSafetyBackupTx(ctx, tx, c.op)
				}
				return s.failOperationTx(ctx, tx, c, "command_expired", false)
			}
			if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET state='uncertain' WHERE id=$1`, id); err != nil {
				return err
			}
			switch c.kind {
			case "backup":
				if _, err := tx.Exec(ctx, `UPDATE backups.backups SET state='uncertain',progress=NULL WHERE id=$1 AND attempt_id=$2 AND state IN ('pending','running')`, c.op, c.attempt); err != nil {
					return err
				}
				if err := s.settleSafetyBackupTx(ctx, tx, c.op); err != nil {
					return err
				}
				proven, err := s.proofTx(ctx, tx, c)
				if err != nil {
					return err
				}
				if proven {
					return s.retryBackupTx(ctx, tx, c)
				}
			case "compare":
				return s.failOperationTx(ctx, tx, c, string(apierrors.CommandExpired), false)
			case "restore":
				if _, err := tx.Exec(ctx, `UPDATE backups.restores SET state='uncertain' WHERE id=$1 AND state IN ('pending','running')`, c.op); err != nil {
					return err
				}
				proven, err := s.proofTx(ctx, tx, c)
				if err != nil {
					return err
				}
				if proven {
					return s.failOperationTx(ctx, tx, c, "restore_timeout", true)
				}
			}
			return nil
		})
		if err != nil {
			if cutoff != nil {
				failures = errors.Join(failures, err)
			}
			// A poisoned row must not monopolize the bounded sweep or prevent
			// maintenance for other repositories after its transaction rolls back.
			if _, visitErr := s.Pool.Exec(ctx, `UPDATE backups.operation_commands SET last_swept_at=$2 WHERE id=$1`, id, s.Clock.Now()); visitErr != nil {
				return visitErr
			}
			s.Logger.WarnContext(ctx, "Backup operation sweep failed", "command_id", id)
		}
	}
	return failures
}

func (s *Service) sweepOperationHistory(ctx context.Context) error {
	// D124: a build whose node enrolled again, or whose lease ended without a
	// word about its export, never gets ready.
	_, err := s.Pool.Exec(ctx, `UPDATE backups.downloads d SET state='failed',error_code=$1,token_envelope=NULL FROM backups.operation_commands c JOIN infra.nodes n ON n.id=c.node_id LEFT JOIN backups.repository_leases l ON l.id=c.lease_id
 WHERE c.operation='download' AND c.operation_id=d.id AND c.attempt_id=d.id AND d.state='preparing' AND d.resumable AND d.size_bytes IS NULL AND (n.enrollment_epoch<>c.epoch OR l.ended_at<$2)`, string(apierrors.OperationInterrupted), s.Clock.Now().Add(-10*time.Minute))
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `UPDATE backups.downloads SET state='expired',token_envelope=NULL WHERE expires_at<=$1 AND state IN ('preparing','ready')`, s.Clock.Now())
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `DELETE FROM backups.downloads d WHERE d.expires_at<$1 AND NOT EXISTS(SELECT 1 FROM backups.operation_commands c JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.operation_id=d.id AND l.ended_at IS NULL AND $2<=coalesce(l.confirmed_deadline,l.command_expires_at+make_interval(secs=>l.max_duration_seconds::double precision))+interval '2 minutes')`, s.Clock.Now().Add(-6*time.Hour-ClockAllowance), s.Clock.Now())
	if err != nil {
		return err
	}
	// A drop whose job was discarded has nothing left to drop either.
	if _, err := s.Pool.Exec(ctx, `DELETE FROM backups.export_drops WHERE created_at<=$1`, s.Clock.Now().Add(-exportDropAge)); err != nil {
		return err
	}
	// Discard tree summaries after fifteen minutes. Keep one hour of rate
	// history and unsupported-node evidence only for that daemon connection.
	if _, err := s.Pool.Exec(ctx, `UPDATE backups.comparisons SET result=NULL WHERE created_at<=$1 AND result IS NOT NULL`, s.Clock.Now().Add(-15*time.Minute)); err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, `DELETE FROM backups.comparisons c USING infra.nodes n WHERE n.id=c.node_id AND c.created_at<=$1 AND c.state<>'pending' AND (c.error_code IS DISTINCT FROM 'feature_unavailable' OR c.daemon_version IS DISTINCT FROM n.daemon_version OR c.hello_session<>n.hello_session)`, s.Clock.Now().Add(-time.Hour)); err != nil {
		return err
	}
	_, period, err := s.throttleConfig(ctx, s.Pool)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `DELETE FROM backups.backups b WHERE b.deleted_at IS NOT NULL AND b.created_at<=$1 AND NOT EXISTS(SELECT 1 FROM backups.restores r WHERE r.backup_id=b.id OR r.pre_backup_id=b.id) AND NOT EXISTS(SELECT 1 FROM backups.comparisons c WHERE c.backup_id=b.id) AND NOT EXISTS(SELECT 1 FROM backups.downloads d WHERE d.backup_id=b.id)`, s.Clock.Now().Add(-period))
	if err != nil {
		return err
	}
	return s.pruneOperationCommands(ctx)
}

func (s *Service) failOperationTx(ctx context.Context, tx pgx.Tx, c operationCommand, code string, mayHaveWritten bool) error {
	if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET state='failed',payload=NULL,completed_at=$2 WHERE id=$1`, c.id, s.Clock.Now()); err != nil {
		return err
	}
	// A reserved safety-restore lease whose command was never built cannot
	// have reached a node. Release it when preparation expires or is refused.
	// The same holds for a Prepare that was never handed to a connection.
	// One that was handed over and got lost with its connection keeps its
	// lease for the whole time, because the node may have started it.
	if c.state == "pending" && c.lease != nil && (c.kind == "restore" && c.payload == nil || c.unsent) {
		if _, err := tx.Exec(ctx, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1 AND ended_at IS NULL`, c.lease, s.Clock.Now()); err != nil {
			return err
		}
	}
	switch c.kind {
	case "backup":
		tag, err := tx.Exec(ctx, `UPDATE backups.backups SET state='failed',error_code=$3,finished_at=$4,progress=NULL WHERE id=$1 AND attempt_id=$2 AND state IN ('pending','running','uncertain')`, c.op, c.attempt, code, s.Clock.Now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			if err := s.recordBackupFailTx(ctx, tx, c.server, c.op, code); err != nil {
				return err
			}
		}
		return s.AfterBackupTx(ctx, tx, c.repo)
	case "restore":
		if _, err := tx.Exec(ctx, `UPDATE backups.restores SET state='failed',error_code=$2,finished_at=$3 WHERE id=$1`, c.op, code, s.Clock.Now()); err != nil {
			return err
		}
		if err := s.recordRestoreTx(ctx, tx, c, genactivity.ServerBackupRestoreFail, map[string]any{"error_type": problemURN(code)}); err != nil {
			return err
		}
		if err := servers.SettleProvisioningRestoreTx(ctx, tx, s.Inserter, c.server, c.op, false); err != nil {
			return err
		}
		if mayHaveWritten {
			_, err := tx.Exec(ctx, `UPDATE servers.servers SET restore_state='failed',restore_progress=NULL WHERE id=$1 AND restore_id=$2`, c.server, c.op)
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE servers.servers SET restore_state=NULL,restore_id=NULL,restore_progress=NULL WHERE id=$1 AND restore_id=$2`, c.server, c.op)
		return err
	case "compare":
		_, err := tx.Exec(ctx, `UPDATE backups.comparisons SET state='failed',error_code=$2,finished_at=$3 WHERE id=$1 AND state='pending'`, c.op, code, s.Clock.Now())
		return err
	case "download":
		end := s.digestBuildFailed
		if code == string(apierrors.BackupRepositoryBusy) && (c.lease == nil || c.unsent) {
			end = s.putOffDigestBuild
		}
		if err := end(ctx, tx, c.op); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE backups.downloads d SET state='failed',error_code=$5,token_envelope=NULL WHERE d.id=$1 AND d.state='preparing' AND `+downloadCommandCurrent, c.op, c.id, c.node, c.created, code)
		return err
	}
	return nil
}

// rejectOperationTx acknowledges permanently invalid remote values with a
// durable failure. A bad node value must never poison Process or Hello replay.
// Invalid acceptance is not process-end proof; a terminal result is.
func (s *Service) rejectOperationTx(ctx context.Context, tx pgx.Tx, c operationCommand, field string, acceptance bool) error {
	s.Logger.WarnContext(ctx, "Rejected backup operation report", "command_id", c.id, "field", field)
	code := string(apierrors.BackupFailed)
	if c.kind == "restore" {
		code = string(apierrors.RestoreVerificationFailed)
	}
	if err := s.failOperationTx(ctx, tx, c, code, true); err != nil {
		return err
	}
	if !acceptance {
		_, err := tx.Exec(ctx, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, c.lease, s.Clock.Now())
		return err
	}
	return nil
}
