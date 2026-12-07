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
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Restore queues the stop and restore as durable commands, never network calls
// in the admission transaction. The daemon also waits for offline before work.
func (s *Service) Restore(ctx context.Context, sub authz.Subject, server, backup, mode string, admin bool) (openapi.Restore, error) {
	var out openapi.Restore
	if admin {
		if err := s.checkBackup(ctx, sub, permissions.AdminBackupsManage, backup); err != nil {
			return out, err
		}
		if err := s.checkServer(ctx, sub, permissions.AdminServersRead, server); err != nil {
			return out, err
		}
	} else if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsRestore); err != nil {
		return out, err
	} else if err := nodemaint.Check(ctx, s.Pool, server); err != nil {
		return out, err // SPEC-0014 D70: client restores only
	}
	if mode != "replace" && mode != "merge" {
		return out, validation("/mode")
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		v, err := s.lockServer(ctx, tx, server)
		if err != nil {
			return err
		}
		if !admin {
			if err := s.clientCheck(ctx, tx, sub, v, permissions.ServerBackupsRestore); err != nil {
				return err
			}
			if err := nodemaint.Check(ctx, tx, server); err != nil {
				return err
			}
		}
		out, err = s.restoreTx(ctx, tx, v, backup, mode, admin)
		if err != nil {
			return err
		}
		// SPEC-0008 D5, D56: server:backup.restore on the restored server;
		// an admin restore is actor_is_admin unless the admin is a member.
		p, err := activity.Properties(genactivity.ServerBackupRestoreProperties{Truncate: mode == "replace"})
		if err != nil {
			return err
		}
		return s.recordBackup(ctx, tx, sub, v.id, v.owner, backup, genactivity.ServerBackupRestore, p)
	})
	return out, err
}

func (s *Service) restoreTx(ctx context.Context, tx pgx.Tx, v serverRow, backup, mode string, admin bool) (openapi.Restore, error) {
	var out openapi.Restore
	repo, err := s.restoreAdmissionTx(ctx, tx, v, backup, admin, true)
	if err != nil {
		return out, err
	}
	id := ids.New(ids.Restore)
	now := s.Clock.Now()
	if _, err := tx.Exec(ctx, `INSERT INTO backups.restores(id,server_id,backup_id,mode,state,created_at) VALUES($1,$2,$3,$4,'pending',$5)`, id, v.id, backup, mode, now); err != nil {
		return out, err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.servers SET restore_state='pending',restore_id=$2,latest_restore_id=$2,restore_progress=NULL WHERE id=$1`, v.id, id); err != nil {
		return out, err
	}
	if s.QueueStopTx != nil && v.runtime != "offline" {
		if err := s.QueueStopTx(ctx, tx, v.id); err != nil {
			return out, err
		}
	}
	// Measurement is bounded at five minutes; the configured stop timeout is
	// at most ten minutes, plus the stop command's one-minute delivery window.
	preparation := ExclusiveDuration("stats") + 10*time.Minute + time.Minute
	if err := s.queueOperationTx(ctx, tx, v, repo, "restore", id, id, now.Add(preparation)); err != nil {
		return out, err
	}
	return openapi.Restore{Id: id, ServerId: v.id, BackupId: backup, Mode: openapi.BackupRestoreMode(mode), State: "pending", CreatedAt: now}, nil
}

// ValidateSourceTx is called inside server creation after locking the target
// node, before inserting a server or creating any outbox job.
func (s *Service) ValidateSourceTx(ctx context.Context, tx pgx.Tx, node, backup string) error {
	var origin, state string
	var deletion *string
	var deleting bool
	if err := tx.QueryRow(ctx, `SELECT r.node_id,b.state,b.deletion_state,r.delete_requested FROM backups.backups b JOIN backups.repositories r ON r.id=b.repository_id WHERE b.id=$1 AND b.deleted_at IS NULL FOR UPDATE OF r,b`, backup).Scan(&origin, &state, &deletion, &deleting); err != nil {
		return domainError(err)
	}
	if deleting {
		return busy()
	}
	var repo string
	if err := tx.QueryRow(ctx, `SELECT repository_id FROM backups.backups WHERE id=$1`, backup).Scan(&repo); err != nil {
		return err
	}
	if node != origin {
		// D114: a gateway repository of a decommissioned node moves to
		// the new server's node; everything else is the wrong node (D36).
		if err := s.adoptLostRepositoryTx(ctx, tx, repo, origin, node); err != nil {
			return err
		}
	}
	if state != "succeeded" || deletion != nil {
		return problem.New(apierrors.BackupNotReady, "The backup is not ready.")
	}
	return s.checkSharedAdmissionTx(ctx, tx, repo)
}

// ProvisionedTx replaces the install script with a restore after CreateServer
// succeeded. The normal create admission has already validated the source.
func (s *Service) ProvisionedTx(ctx context.Context, tx pgx.Tx, server, backup string) error {
	v, err := loadServer(ctx, tx, server, false)
	if err != nil {
		return err
	}
	// Roll back partial restore admission independently of the successful
	// CreateServer result. Domain failures are durable provisioning failures,
	// never a permanently unappliable result on Process or Hello replay.
	admission, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	_, err = s.restoreTx(ctx, admission, v, backup, "replace", true)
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
	_, err = tx.Exec(ctx, `UPDATE servers.servers SET provisioning='failed',provisioning_error_code=$2 WHERE id=$1`, server, string(domain.Code))
	return err
}

// restoreAdmissionTx is repeated when a usable safety backup finishes.
func (s *Service) restoreAdmissionTx(ctx context.Context, tx pgx.Tx, v serverRow, backup string, admin, throttle bool) (string, error) {
	if v.deleting {
		return "", problem.New(apierrors.ServerDeleting, "The server is deleting.")
	}
	if v.suspended {
		return "", problem.New(apierrors.ServerSuspended, "The server is suspended.")
	}
	var restoreState *string
	if err := tx.QueryRow(ctx, `SELECT restore_state FROM servers.servers WHERE id=$1`, v.id).Scan(&restoreState); err != nil {
		return "", err
	}
	if restoreState != nil && *restoreState == "failed" {
		var previous string
		if err := tx.QueryRow(ctx, `SELECT r.backup_id FROM servers.servers s JOIN backups.restores r ON r.id=s.restore_id WHERE s.id=$1`, v.id).Scan(&previous); err != nil {
			return "", err
		}
		if previous != backup {
			return "", problem.New(apierrors.ServerRestoring, "Recovery must restore the same backup.")
		}
		v.restoring = false
	}
	if err := operationGate(v); err != nil {
		return "", err
	}
	if throttle {
		if err := s.throttle(ctx, tx, v.id, true); err != nil {
			return "", err
		}
	}
	var repo string
	if err := tx.QueryRow(ctx, `SELECT repository_id FROM backups.backups WHERE id=$1 AND ($3 OR server_id=$2) AND deleted_at IS NULL`, backup, v.id, admin).Scan(&repo); err != nil {
		return "", domainError(err)
	}
	var node string
	var deleting bool
	if err := tx.QueryRow(ctx, `SELECT node_id,delete_requested FROM backups.repositories WHERE id=$1 FOR UPDATE`, repo).Scan(&node, &deleting); err != nil {
		return "", err
	}
	if deleting {
		return "", problem.New(apierrors.BackupRepositoryBusy, "The repository is deleting.")
	}
	if node != v.node {
		if err := s.adoptLostRepositoryTx(ctx, tx, repo, node, v.node); err != nil {
			return "", err
		}
	}
	var state string
	var deletion, snapshot *string
	if err := tx.QueryRow(ctx, `SELECT state,deletion_state,snapshot_id FROM backups.backups WHERE id=$1 FOR UPDATE`, backup).Scan(&state, &deletion, &snapshot); err != nil {
		return "", err
	}
	if state != "succeeded" || deletion != nil || snapshot == nil {
		return "", problem.New(apierrors.BackupNotReady, "The backup is not ready.")
	}
	if err := s.checkSharedAdmissionTx(ctx, tx, repo); err != nil {
		return "", err
	}
	return repo, nil
}
