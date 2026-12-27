package backups

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// RestoreWithSafetyBackup admits both resources and the restore fence atomically.
// Only backup completion can release the waiting restore into the durable outbox.
func (s *Service) RestoreWithSafetyBackup(ctx context.Context, sub authz.Subject, server, backup, mode string, locked bool) (openapi.RestoreWithBackup, error) {
	var out openapi.RestoreWithBackup
	for _, p := range safetyPermissions(locked) {
		if err := s.CheckClient(ctx, sub, server, p); err != nil {
			return out, err
		}
	}
	if mode != "replace" && mode != "merge" {
		return out, validation("/mode")
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		v, err := s.lockServer(ctx, tx, server)
		if err != nil {
			return err
		}
		for _, p := range safetyPermissions(locked) {
			if err := s.clientCheck(ctx, tx, sub, v, p); err != nil {
				return err
			}
		}
		if err := nodemaint.Check(ctx, tx, server); err != nil {
			return err
		}
		// The admission locks the restored backup's repository; the safety
		// backup may then need another one (EnsureRepositoryTx).
		if err := shareRecoveryTx(ctx, tx); err != nil {
			return err
		}
		if _, err := s.restoreAdmissionTx(ctx, tx, v, backup, false, true); err != nil {
			return err
		}
		pre, err := s.createTx(ctx, tx, sub, v, CreateInput{Name: "Before restore " + s.Clock.Now().UTC().Format(time.RFC3339), Locked: locked}, CreateOptions{}, ids.New(ids.Backup))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.backups SET pre_restore_of=$2 WHERE id=$1`, pre.Id, backup); err != nil {
			return err
		}
		id, now := ids.New(ids.Restore), s.Clock.Now()
		if _, err := tx.Exec(ctx, `INSERT INTO backups.restores(id,server_id,backup_id,mode,state,created_at,pre_backup_id,safety_waiting) VALUES($1,$2,$3,$4,'pending',$5,$6,true)`, id, server, backup, mode, now, pre.Id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE servers.servers SET restore_state='pending',restore_id=$2,latest_restore_id=$2,restore_progress=NULL WHERE id=$1`, server, id); err != nil {
			return err
		}
		pre.PreRestoreOf = &backup
		out = openapi.RestoreWithBackup{PreBackup: pre, Restore: openapi.Restore{Id: id, ServerId: server, BackupId: backup, PreBackupId: &pre.Id, Mode: openapi.BackupRestoreMode(mode), State: "pending", CreatedAt: now}}
		return nil
	})
	return out, err
}

func safetyPermissions(locked bool) []permissions.Permission {
	out := []permissions.Permission{permissions.ServerBackupsRestore, permissions.ServerBackupsCreate}
	if locked {
		out = append(out, permissions.ServerBackupsDelete)
	}
	return out
}

type safetyBackup struct {
	state                        string
	code, snapshot, deletion     *string
	entries, ceiling             *int64
	incomplete, receipt, deleted bool
}

func safetyFailure(b safetyBackup) apierrors.Code {
	if b.state != "succeeded" {
		if b.code != nil && *b.code != "" {
			return apierrors.Code(*b.code)
		}
		if b.deletion != nil || b.deleted {
			return apierrors.BackupNotReady
		}
		return apierrors.BackupFailed
	}
	if b.incomplete {
		return apierrors.BackupFailed
	}
	if b.entries != nil && b.ceiling != nil && *b.entries > *b.ceiling {
		return apierrors.BackupTooLarge
	}
	if b.snapshot == nil || b.deletion != nil || b.deleted {
		return apierrors.BackupNotReady
	}
	if !b.receipt {
		return apierrors.BackupFailed
	}
	return ""
}

// settleSafetyBackupTx also handles timeout, cancellation and deletion paths.
// The waiting bit is cleared exactly once; a later receipt can never start it.
func (s *Service) settleSafetyBackupTx(ctx context.Context, tx pgx.Tx, backup string) error {
	var id, server, target, mode string
	err := tx.QueryRow(ctx, `SELECT id,server_id,backup_id,mode FROM backups.restores WHERE pre_backup_id=$1 AND safety_waiting AND state='pending' FOR UPDATE`, backup).Scan(&id, &server, &target, &mode)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var b safetyBackup
	if err := tx.QueryRow(ctx, `SELECT state,error_code,snapshot_id,deletion_state,entries,restorable_entry_ceiling,incomplete,safety_receipt,deleted_at IS NOT NULL FROM backups.backups WHERE id=$1 FOR UPDATE`, backup).Scan(&b.state, &b.code, &b.snapshot, &b.deletion, &b.entries, &b.ceiling, &b.incomplete, &b.receipt, &b.deleted); err != nil {
		return err
	}
	if (b.state == "pending" || b.state == "running") && b.deletion == nil && !b.deleted {
		return nil
	}
	code := safetyFailure(b)
	if code == "" {
		// A savepoint rolls back stop/outbox/lease effects of a failed admission,
		// while preserving the successful pre-backup and its completion receipt.
		admission, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		err = s.startSafetyRestoreTx(ctx, admission, server, id, target, mode)
		if err == nil {
			return admission.Commit(ctx)
		}
		if rollbackErr := admission.Rollback(ctx); rollbackErr != nil {
			return rollbackErr
		}
		var domain *problem.Error
		if !errors.As(err, &domain) {
			return err
		}
		code = domain.Code
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.restores SET state='failed',error_code=$2,finished_at=$3,safety_waiting=false WHERE id=$1`, id, string(code), s.Clock.Now()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.servers SET restore_state=NULL,restore_id=NULL,restore_progress=NULL WHERE id=$1 AND restore_id=$2`, server, id); err != nil {
		return err
	}
	return s.recordRestoreTx(ctx, tx, operationCommand{op: id, server: server}, genactivity.ServerBackupRestoreFail, map[string]any{"error_type": problemURN(string(code))})
}

func (s *Service) startSafetyRestoreTx(ctx context.Context, tx pgx.Tx, server, id, backup, mode string) error {
	v, err := s.lockServer(ctx, tx, server)
	if err != nil {
		return err
	}
	var fenceID, fenceState *string
	if err := tx.QueryRow(ctx, `SELECT restore_id,restore_state FROM servers.servers WHERE id=$1`, server).Scan(&fenceID, &fenceState); err != nil {
		return err
	}
	if fenceID == nil || *fenceID != id || fenceState == nil || *fenceState != "pending" {
		return problem.New(apierrors.ServerRestoring, "The waiting restore no longer owns the pending fence.")
	}
	if err := nodemaint.Check(ctx, tx, server); err != nil {
		return err
	}
	// This restore owns the pending fence; its admission already consumed the
	// restore throttle slot. Every other restore still sees server_restoring.
	v.restoring = false
	repo, err := s.restoreAdmissionTx(ctx, tx, v, backup, false, false)
	if err != nil {
		return err
	}
	preparation := ExclusiveDuration("stats") + 11*time.Minute
	expires := s.Clock.Now().Add(preparation)
	lease, err := s.AcquireLeaseTx(ctx, tx, Lease{RepositoryID: repo, NodeID: v.node, Epoch: v.epoch, Kind: "restore", AttemptID: id, Duration: 48 * time.Hour, CommandExpiresAt: expires})
	if err != nil {
		return err
	}
	if s.QueueStopTx != nil && v.runtime != "offline" {
		if err := s.QueueStopTx(ctx, tx, server); err != nil {
			return err
		}
	}
	if err := s.queueOperationTx(ctx, tx, v, repo, "restore", id, id, expires); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.operation_commands SET lease_id=$2 WHERE operation='restore' AND operation_id=$1`, id, lease); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.restores SET safety_waiting=false WHERE id=$1`, id); err != nil {
		return err
	}
	return s.recordSystemTx(ctx, tx, server, backup, genactivity.ServerBackupRestore, map[string]any{"truncate": mode == "replace"})
}
