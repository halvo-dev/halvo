package backups

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
)

// Delete never cancels a live attempt (D102). A known snapshot stays counted
// until its forget result is terminal, including retries and lost results.
func (s *Service) Delete(ctx context.Context, sub authz.Subject, server, id string, admin bool) error {
	if admin {
		if err := s.checkBackup(ctx, sub, permissions.AdminBackupsManage, id); err != nil {
			return err
		}
	} else if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsDelete); err != nil {
		return err
	} else if err := nodemaint.Check(ctx, s.Pool, server); err != nil {
		return err // SPEC-0014 D70: client deletes only
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var owner string
		if !admin {
			v, err := s.lockServer(ctx, tx, server)
			if err != nil {
				return err
			}
			if err := s.clientCheck(ctx, tx, sub, v, permissions.ServerBackupsDelete); err != nil {
				return err
			}
			if err := nodemaint.Check(ctx, tx, server); err != nil {
				return err
			}
			owner = v.owner
		}
		var repo, owningServer string
		if err := tx.QueryRow(ctx, `SELECT repository_id,coalesce(server_id,'') FROM backups.backups WHERE id=$1 AND ($3 OR server_id=$2) AND deleted_at IS NULL`, id, server, admin).Scan(&repo, &owningServer); err != nil {
			return domainError(err)
		}
		// SPEC-0011 D29: an admin delete reaches the server only through the
		// backup; it is in the transfer conflict state as well.
		if owningServer != "" {
			if err := transferstate.BackupConflict(ctx, tx, owningServer); err != nil {
				return err
			}
		}
		// SPEC-0008 D5, D56: server:backup.delete for a client delete,
		// admin:backup.delete for an admin delete, in this transaction.
		record := func() error {
			if admin {
				return s.recordAdmin(ctx, tx, sub, owningServer, genactivity.AdminBackupDelete, map[string]any{}, adminBackupSubjects(owningServer, id)...)
			}
			return s.recordBackup(ctx, tx, sub, owningServer, owner, id, genactivity.ServerBackupDelete, map[string]any{})
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repo).Scan(&repo); err != nil {
			return err
		}
		backup, err := lockBackupDeletion(ctx, tx, id)
		if err != nil {
			return domainError(err)
		}
		reason := "user"
		if admin {
			reason = "admin"
		}
		if err := s.queueBackupDeletion(ctx, tx, backup, reason); err != nil {
			return err
		}
		return record()
	})
}

type backupDeletion struct {
	id, state string
	pending   bool
}

func lockBackupDeletion(ctx context.Context, tx pgx.Tx, id string) (backupDeletion, error) {
	b := backupDeletion{id: id}
	var locked, restoring bool
	if err := tx.QueryRow(ctx, `SELECT state,locked,coalesce(deletion_state='pending',false) FROM backups.backups WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&b.state, &locked, &b.pending); err != nil {
		return b, err
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.restores r JOIN servers.servers s ON s.restore_id=r.id WHERE r.backup_id=$1 AND s.restore_state IS NOT NULL) OR EXISTS(SELECT 1 FROM servers.servers WHERE from_backup_id=$1 AND provisioning='pending')`, id).Scan(&restoring); err != nil {
		return b, err
	}
	switch {
	case restoring:
		return b, problem.New(apierrors.ServerRestoring, "The backup is being restored.")
	case locked:
		return b, problem.New(apierrors.BackupLocked, "Unlock the backup first.")
	case !ActiveBackupDeleteAllowed(b.state):
		return b, problem.New(apierrors.BackupBusy, "The backup attempt is still active.")
	}
	return b, nil
}

func (s *Service) queueBackupDeletion(ctx context.Context, tx pgx.Tx, b backupDeletion, reason string) error {
	if b.state == "failed" {
		_, err := tx.Exec(ctx, `UPDATE backups.backups SET deleted_at=$2 WHERE id=$1`, b.id, s.Clock.Now())
		return err
	}
	// A failed rotation gave up its slot (markDeletionFailed) and does not take
	// it again: the next attempt may be days away.
	if _, err := tx.Exec(ctx, `UPDATE backups.backups SET deletion_state=CASE WHEN deletion_reason='rotation' AND deletion_state='failed' THEN 'failed' ELSE 'pending' END,deletion_reason=coalesce(deletion_reason,$2) WHERE id=$1`, b.id, reason); err != nil {
		return err
	}
	return s.enqueue(ctx, tx, JobArgs{Operation: "forget_backup", CommandID: b.id})
}

// DeleteAll checks the whole batch under the server and repository locks
// before scheduling any deletion or recording its activity event. A digest build
// that nobody asked for refuses it only until its node has stopped the build.
func (s *Service) DeleteAll(ctx context.Context, sub authz.Subject, server string) error {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsDelete); err != nil {
		return err
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		v, err := s.lockServer(ctx, tx, server)
		if err != nil {
			return err
		}
		if err := s.clientCheck(ctx, tx, sub, v, permissions.ServerBackupsDelete); err != nil {
			return err
		}
		if err := nodemaint.Check(ctx, tx, server); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT repository_id FROM backups.backups WHERE server_id=$1 AND deleted_at IS NULL ORDER BY repository_id`, server)
		if err != nil {
			return err
		}
		repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, repo := range repositories {
			if err := s.lockFreeTx(ctx, tx, repo); err != nil {
				return err
			}
		}
		rows, err = tx.Query(ctx, `SELECT id FROM backups.backups WHERE server_id=$1 AND deleted_at IS NULL ORDER BY id`, server)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		batch := make([]backupDeletion, 0, len(ids))
		for _, id := range ids {
			b, err := lockBackupDeletion(ctx, tx, id)
			if err != nil {
				return domainError(err)
			}
			if !b.pending {
				batch = append(batch, b)
			}
		}
		for _, b := range batch {
			if err := s.queueBackupDeletion(ctx, tx, b, "user"); err != nil {
				return err
			}
			if err := s.recordBackup(ctx, tx, sub, server, v.owner, b.id, genactivity.ServerBackupDelete, map[string]any{}); err != nil {
				return err
			}
		}
		return nil
	})
	s.StopDigestBuild(ctx, err)
	return err
}

// ForgetBackup addresses exactly the panel's stored snapshot ID. The local
// worker cannot acknowledge before wait/exit; the node replays its durable result.
func (s *Service) ForgetBackup(ctx context.Context, id string) error {
	var repository, snapshot string
	var deleted *time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT repository_id,coalesce(snapshot_id,''),deleted_at FROM backups.backups WHERE id=$1 AND deletion_state IN ('pending','failed')`, id).Scan(&repository, &snapshot, &deleted); err != nil {
		if db.IsNoRows(err) {
			return nil
		}
		return err
	}
	if deleted != nil {
		return nil
	}
	if !snapshotID(snapshot) {
		return unavailable()
	}
	r, err := s.Repository(ctx, nil, repository)
	if err != nil {
		return err
	}
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return err
	}
	if t.View.Kind == "node_local" {
		access, err := s.nodeAccess(ctx, r)
		if err != nil {
			return err
		}
		_, err = s.nodeEffect(ctx, r, "backup-forget/"+id, "forget", func(c *daemonv1.Command) error {
			c.Action = &daemonv1.Command_ForgetSnapshots{ForgetSnapshots: &daemonv1.ForgetSnapshots{Repository: access, SnapshotIds: []string{snapshot}}}
			return nil
		})
		if err != nil {
			if errors.Is(err, errNodeRefused) {
				err = errors.Join(err, s.markDeletionFailed(ctx, id))
			}
			return err
		}
	} else {
		if s.Runner == nil {
			return unavailable()
		}
		repo, err := s.FullAccess(ctx, r)
		if err != nil {
			return err
		}
		defer repo.Close()
		lease, err := s.beginExclusive(ctx, r, "forget", snapshot)
		if err != nil {
			return err
		}
		run, cancel := context.WithTimeout(ctx, ExclusiveDuration("forget"))
		err = s.Runner.Unlock(run, repo)
		if err == nil {
			err = s.forgetSnapshot(run, t, r, repo, snapshot)
		}
		cancel()
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		endErr := s.endExclusive(finish, r.ID, lease, "forget", err == nil)
		if err != nil {
			// A rotation keeps its slot while only the repository was in the way
			// (D89); the retries of the job go on.
			var updateErr error
			if errors.Is(err, errSnapshotStays) {
				updateErr = s.markDeletionFailed(finish, id)
			} else {
				_, updateErr = s.Pool.Exec(finish, `UPDATE backups.backups SET deletion_state='failed' WHERE id=$1 AND deleted_at IS NULL AND deletion_reason IS DISTINCT FROM 'rotation'`, id)
			}
			return errors.Join(unavailable(), endErr, updateErr)
		}
		if endErr != nil {
			return endErr
		}
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repository).Scan(&repository); err != nil {
			return err
		}
		if err := s.RecordForgetTx(ctx, tx, repository, snapshot); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE backups.backups SET deleted_at=$2,deletion_state=NULL WHERE id=$1 AND deleted_at IS NULL`, id, s.Clock.Now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.repositories SET forgets_since_prune=forgets_since_prune+1 WHERE id=$1`, repository); err != nil {
			return err
		}
		if t.View.Kind == "node_local" {
			return nil // ForgetSnapshots dropped the export
		}
		return s.queueExportDropTx(ctx, tx, id)
	})
}

// markDeletionFailed records that the snapshot of a backup could not be deleted.
// The backup stays. A rotation gives up its slot with it, so that createTx takes
// the next backup instead of waiting for this one; its job still tries again.
func (s *Service) markDeletionFailed(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE backups.backups SET deletion_state='failed' WHERE id=$1 AND deleted_at IS NULL AND deletion_state IN ('pending','failed')`, id)
	return err
}

// DeleteServerBackupsTx is part of the confirmed server-delete transaction.
// Kept repositories become orphans; destructive cleanup runs after commit.
func (s *Service) DeleteServerBackupsTx(ctx context.Context, tx pgx.Tx, server string, keep bool) error {
	if _, err := s.serverRepositories(ctx, tx, server); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `UPDATE backups.repositories SET server_id=NULL,delete_requested=$2 WHERE server_id=$1 RETURNING id`, server, !keep)
	if err != nil {
		return err
	}
	var repositories []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		repositories = append(repositories, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// Restore history must not retain a restrictive FK to a deleted server.
	if _, err := tx.Exec(ctx, `DELETE FROM backups.restores WHERE server_id=$1`, server); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.backups SET server_id=NULL WHERE server_id=$1`, server); err != nil {
		return err
	}
	for _, repo := range repositories {
		if !keep {
			if err := s.enqueue(ctx, tx, JobArgs{Operation: "delete_repository", RepositoryID: repo}); err != nil {
				return err
			}
		}
	}
	return nil
}

// DeleteRepository waits for all shared leases, forgets only known snapshots,
// then removes the known layout and sidecars. Unknown content is retained.
func (s *Service) DeleteRepository(ctx context.Context, id string) error {
	r, err := s.Repository(ctx, nil, id)
	if err != nil {
		if problem.CodeOf(err) == apierrors.NotFound {
			return nil
		}
		return err
	}
	var requested bool
	if err := s.Pool.QueryRow(ctx, `SELECT delete_requested FROM backups.repositories WHERE id=$1`, id).Scan(&requested); err != nil {
		return err
	}
	if !requested {
		return nil
	}
	var restoring bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.restores x JOIN backups.backups b ON b.id=x.backup_id JOIN servers.servers s ON s.restore_id=x.id WHERE b.repository_id=$1 AND s.restore_state IS NOT NULL)
 OR EXISTS(SELECT 1 FROM servers.servers s JOIN backups.backups b ON b.id=s.from_backup_id WHERE b.repository_id=$1 AND s.provisioning='pending')`, id).Scan(&restoring); err != nil {
		return err
	}
	if restoring {
		return busy()
	}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM backups.backups WHERE repository_id=$1 AND deleted_at IS NULL ORDER BY id`, id)
	if err != nil {
		return err
	}
	var backups []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return err
		}
		backups = append(backups, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, b := range backups {
		if _, err := s.Pool.Exec(ctx, `UPDATE backups.backups SET locked=false,deletion_state='pending',deletion_reason='admin' WHERE id=$1 AND snapshot_id IS NOT NULL`, b); err != nil {
			return err
		}
		// The node removes a node-local repository as a whole, with the
		// snapshot that it could not forget.
		if err := s.ForgetBackup(ctx, b); err != nil && !errors.Is(err, errNodeRefused) {
			return err
		}
	}
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return err
	}
	if t.View.Kind != "node_local" {
		if err := s.SyncGateway(ctx, r.TargetID); err != nil {
			return err
		}
	}
	if t.View.Kind == "node_local" {
		access, err := s.nodeAccess(ctx, r)
		if err != nil {
			return err
		}
		if err := s.refuseUnknownSnapshots(ctx, r, nil); err != nil {
			return err
		}
		if _, err := s.nodeEffect(ctx, r, "delete-repository", "delete", func(c *daemonv1.Command) error {
			c.Action = &daemonv1.Command_DeleteRepository{DeleteRepository: &daemonv1.DeleteRepository{Repository: access}}
			return nil
		}); err != nil {
			return err
		}
	} else {
		repo, err := s.FullAccess(ctx, r)
		if err != nil {
			return err
		}
		defer repo.Close()
		lease, err := s.beginExclusive(ctx, r, "delete")
		if err != nil {
			return err
		}
		run, cancel := context.WithTimeout(ctx, ExclusiveDuration("delete"))
		if s.Runner == nil {
			err = unavailable()
		} else {
			err = s.refuseUnknownSnapshots(run, r, &repo)
			if err == nil {
				err = s.guardedPrune(run, t, r, repo)
			}
		}
		if err == nil {
			err = s.removeRepositoryLayout(run, t, r)
		}
		cancel()
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		endErr := s.endExclusive(finish, id, lease, "delete", err == nil)
		if err != nil || endErr != nil {
			return errors.Join(err, endErr)
		}
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := forgetRepositoriesTx(ctx, tx, []string{id}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.targets SET gateway_config_version=gateway_config_version+1 WHERE id=$1`, r.TargetID); err != nil {
			return err
		}
		return s.enqueue(ctx, tx, JobArgs{Operation: "gateway_sync", TargetID: r.TargetID})
	})
}
