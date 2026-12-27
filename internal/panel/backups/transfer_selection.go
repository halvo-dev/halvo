package backups

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The selection of the node-local backups that travel with a transfer
// (SPEC-0011 D51, TASK-0552). The repository always travels whole. The start
// writes down which backups are not selected, the transaction that commits
// the transfer marks them for deletion and queues one job, and the job
// forgets them on the target by their snapshot IDs. Nothing is ever selected
// for deletion by a pattern or by what is missing in a list: a backup the
// start did not see is kept.

// opForgetTransferred is the job that forgets the unselected backups. Its
// arguments carry the IDs: every retry works on the same closed set.
const opForgetTransferred = "forget_transferred"

// maxForgetSnapshots is the size of one ForgetSnapshots command. The contract
// allows 1000, but the stored command is an envelope of at most 64 KiB
// (keys.Open), which holds about 740.
const maxForgetSnapshots = 500

// TransferSelectionTx checks the selection of a start against the backups in
// repo, the node-local repository TransferAdmissionTx returned and locked
// (empty without one), and returns the backups to delete after the commit.
// An ID that is not a backup of the server in repo is a 422 for that ID, no
// matter whether it exists elsewhere; so is one that is being deleted. A
// locked backup that is not selected is 409 backup_locked. Records without a
// snapshot (a failed or uncertain attempt) have nothing to forget and stay.
func (s *Service) TransferSelectionTx(ctx context.Context, tx pgx.Tx, serverID, repo string, take []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id, locked, state='succeeded' AND snapshot_id IS NOT NULL FROM backups.backups
 WHERE repository_id=$1 AND server_id=$2 AND deleted_at IS NULL AND deletion_state IS NULL ORDER BY id FOR UPDATE`, repo, serverID)
	if err != nil {
		return nil, err
	}
	type backup struct {
		ID              string
		Locked, Forgets bool
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[backup])
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(list))
	for _, b := range list {
		known[b.ID] = true
	}
	selected := make(map[string]bool, len(take))
	var bad []problem.FieldError
	for i, id := range take {
		if !known[id] {
			bad = append(bad, problem.Field("/take_backup_ids/"+strconv.Itoa(i), apierrors.ValidationFailed))
		}
		selected[id] = true
	}
	if len(bad) > 0 {
		return nil, problem.Validation(bad...)
	}
	drop := []string{}
	for _, b := range list {
		switch {
		case selected[b.ID]:
		case b.Locked:
			return nil, problem.New(apierrors.BackupLocked, "A backup that is not selected is locked. Select it or unlock it first.")
		case b.Forgets:
			drop = append(drop, b.ID)
		}
	}
	return drop, nil
}

// TransferDropTx marks the unselected backups of a committed transfer for
// deletion, records each deletion and queues the job, all in the transaction
// that ends the conflict state: a transfer that does not get there deletes
// nothing, and one that does cannot lose the deletion. In doubt a backup is
// kept, and the log says so: one that was locked since the start, or that a
// restore or a new server reads. One that somebody already deleted is theirs.
func (s *Service) TransferDropTx(ctx context.Context, tx pgx.Tx, transferID, serverID string, drop []string) error {
	if len(drop) == 0 {
		return nil
	}
	// Repository before backup, as every deletion.
	var repo string
	err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE server_id=$1
 AND id=(SELECT repository_id FROM backups.backups WHERE id=$2) FOR UPDATE`, serverID, drop[0]).Scan(&repo)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT b.id, b.locked
 OR EXISTS(SELECT 1 FROM backups.restores r JOIN servers.servers s ON s.restore_id=r.id WHERE r.backup_id=b.id AND s.restore_state IS NOT NULL)
 OR EXISTS(SELECT 1 FROM servers.servers s WHERE s.from_backup_id=b.id AND s.provisioning='pending')
 FROM backups.backups b WHERE b.repository_id=$1 AND b.server_id=$2 AND b.id=ANY($3)
 AND b.state='succeeded' AND b.snapshot_id IS NOT NULL AND b.deletion_state IS NULL AND b.deleted_at IS NULL
 ORDER BY b.id FOR UPDATE OF b`, repo, serverID, drop)
	if err != nil {
		return err
	}
	var list, kept []string
	var id string
	var inUse bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &inUse}, func() error {
		if inUse {
			kept = append(kept, id)
		} else {
			list = append(list, id)
		}
		return nil
	}); err != nil {
		return err
	}
	if len(kept) > 0 {
		s.Logger.WarnContext(ctx, "Transfer kept backups that were not selected: they are locked or in use", "transfer_id", transferID, "server_id", serverID, "backup_ids", kept)
	}
	if len(list) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.backups SET deletion_state='pending', deletion_reason='admin' WHERE id=ANY($1)`, list); err != nil {
		return err
	}
	for _, id := range list {
		if err := s.recordSystemTx(ctx, tx, serverID, id, genactivity.ServerBackupDelete, map[string]any{"reason": "transfer"}); err != nil {
			return err
		}
	}
	return s.enqueue(ctx, tx, JobArgs{Operation: opForgetTransferred, RepositoryID: repo, CommandID: transferID, BackupIDs: list})
}

// forgetTransferred forgets the marked backups on the node the repository is
// on now, and prunes it. A repeated run continues with what is left; a
// repository that is gone took its backups along.
func (s *Service) forgetTransferred(ctx context.Context, args JobArgs) error {
	r, err := s.Repository(ctx, nil, args.RepositoryID)
	if problem.CodeOf(err) == apierrors.NotFound {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.interruptDigestBuild(ctx, r.ID); err != nil {
		return err
	}
	n := 0
	for part := range slices.Chunk(args.BackupIDs, maxForgetSnapshots) {
		if err := s.forgetPart(ctx, r, "transfer-forget/"+args.CommandID+"/"+strconv.Itoa(n), part); err != nil {
			return err
		}
		n++
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return s.enqueue(ctx, tx, JobArgs{Operation: "prune", RepositoryID: r.ID})
	})
}

func (s *Service) forgetPart(ctx context.Context, r Repository, effect string, part []string) error {
	rows, err := s.Pool.Query(ctx, `SELECT id, snapshot_id FROM backups.backups WHERE repository_id=$1 AND id=ANY($2)
 AND deletion_state IN ('pending','failed') AND deleted_at IS NULL ORDER BY id`, r.ID, part)
	if err != nil {
		return err
	}
	type backup struct{ ID, Snapshot string }
	left, err := pgx.CollectRows(rows, pgx.RowToStructByPos[backup])
	if err != nil || len(left) == 0 {
		return err
	}
	backups, snapshots := make([]string, len(left)), make([]string, len(left))
	for i, b := range left {
		backups[i], snapshots[i] = b.ID, b.Snapshot
	}
	access, err := s.nodeAccess(ctx, r)
	if err != nil {
		return err
	}
	// The set only shrinks between two runs, so a replayed result always
	// covers what is left.
	if _, err := s.nodeEffect(ctx, r, effect, "forget", func(c *daemonv1.Command) error {
		c.Action = &daemonv1.Command_ForgetSnapshots{ForgetSnapshots: &daemonv1.ForgetSnapshots{Repository: access, SnapshotIds: snapshots}}
		return nil
	}); err != nil {
		if errors.Is(err, errNodeRefused) {
			if _, markErr := s.Pool.Exec(ctx, `UPDATE backups.backups SET deletion_state='failed' WHERE id=ANY($1) AND deletion_state='pending' AND deleted_at IS NULL`, backups); markErr != nil {
				return markErr
			}
		}
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, r.ID).Scan(&r.ID); err != nil {
			return err
		}
		for _, snapshot := range snapshots {
			if err := s.RecordForgetTx(ctx, tx, r.ID, snapshot); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE backups.backups SET deleted_at=$2, deletion_state=NULL WHERE id=ANY($1) AND deleted_at IS NULL`, backups, s.Clock.Now())
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE backups.repositories SET forgets_since_prune=forgets_since_prune+$2 WHERE id=$1`, r.ID, tag.RowsAffected())
		return err
	})
}
