package backups

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Repository leases and their events stay for commandRetention after the lease
// was over, like the commands that hold them:
//
//   - Admission, ForceFail, the download limit and every sweep ask for leases
//     that may still run. They see no difference between a lease that is over
//     and one that is gone.
//   - A daemon reports the events and the end of a lease for 7 days. A report
//     about a lease that is gone changes nothing.
//   - An operation command names its lease, and so does a management command. A
//     lease stays as long as one of them does, so pruneManagementCommands comes
//     first; the measurements alone make a lease every hour for each repository.
//   - repositories.exclusive_op names a lease without a foreign key, and only
//     the row of the lease proves that the operation is over: without it the
//     repository would stay busy for good.

// leaseOver holds for a lease l that ended before $1 or, without a word from
// its node, whose deadline passed before $1. Everything that asks whether a
// lease may still run uses the same deadline (lockIdle).
const leaseOver = `coalesce(l.ended_at,l.confirmed_deadline,l.command_expires_at+make_interval(secs=>l.max_duration_seconds::double precision))<$1`

// leaseRemovable holds for a lease l that nothing needs any more. For the
// commands it is a subquery each: PostgreSQL then looks up those of one lease in
// the indexes of the migration for TASK-0668. As NOT EXISTS it reads and hashes
// all commands of a large panel instead. A lease never ends before it is
// created, so created_at, which has an index, spares it the young leases.
const leaseRemovable = `l.created_at<$1 AND ` + leaseOver + `
 AND (SELECT 1 FROM backups.operation_commands c WHERE c.lease_id=l.id LIMIT 1) IS NULL
 AND (SELECT 1 FROM backups.management_commands c WHERE c.lease_id=l.id LIMIT 1) IS NULL
 AND NOT EXISTS(SELECT 1 FROM backups.repositories r WHERE r.exclusive_op=l.id)`

// A sweep goes through the old leases once, a page at a time, and historyBudget
// ends it: every measurement of a target makes a lease for each of its
// repositories, so no fixed number is enough for every panel. A batch holds its
// leases until they are gone, so it is small.
const (
	leasePrunePage  = 1000
	leasePruneBatch = 10
)

// pruneManagementCommands removes the commands of repository maintenance that
// were settled for commandRetention, or expired so long ago without an answer:
// nodeEffect gives those up at once. A retried job looks up the result of its
// command by the effect. River retries a job for about three weeks, but four
// effects belong to a record instead of a job, which may stay unfinished for
// longer. Their commands stay until it is finished: a second initialization,
// key change or deletion is not the same as the answer to the first.
func (s *Service) pruneManagementCommands(ctx context.Context) error {
	cutoff := s.Clock.Now().Add(-commandRetention)
	for range commandPruneBatches {
		tag, err := s.Pool.Exec(ctx, `DELETE FROM backups.management_commands WHERE command_id IN (
 SELECT c.command_id FROM backups.management_commands c JOIN backups.repositories r ON r.id=c.repository_id
 WHERE c.created_at<$1 AND coalesce(c.completed_at,c.expires_at)<$1
 AND NOT (c.operation='init' AND r.state<>'ready')
 AND NOT (c.operation='delete' AND r.delete_requested)
 AND NOT (c.operation='key' AND EXISTS(SELECT 1 FROM backups.recovery_rotations k WHERE k.repository_id=c.repository_id AND k.state<>'done'))
 AND NOT (c.operation='forget' AND EXISTS(SELECT 1 FROM backups.backups b WHERE c.effect='backup-forget/'||b.id AND b.deletion_state IS NOT NULL AND b.deleted_at IS NULL))
 LIMIT $2 FOR UPDATE OF c SKIP LOCKED)`, cutoff, commandPruneBatch)
		if err != nil {
			return err
		}
		if tag.RowsAffected() < commandPruneBatch {
			return nil
		}
	}
	return nil
}

// pruneLeases removes leases that are over for commandRetention with their
// events. Each batch is a transaction of its own. It waits for no row, neither
// of a report nor of the deletion of a node, which takes the events before the
// leases: what somebody holds stays until a later sweep.
func (s *Service) pruneLeases(ctx context.Context) error {
	cutoff := s.Clock.Now().Add(-commandRetention)
	var last struct {
		ID        string
		CreatedAt time.Time
	}
	for {
		rows, err := s.Pool.Query(ctx, `SELECT l.id,l.created_at FROM backups.repository_leases l WHERE `+leaseRemovable+`
 AND (l.created_at,l.id)>($2,$3) ORDER BY l.created_at,l.id LIMIT $4`, cutoff, last.CreatedAt, last.ID, leasePrunePage)
		if err != nil {
			return err
		}
		var page []string
		if _, err := pgx.ForEachRow(rows, []any{&last.ID, &last.CreatedAt}, func() error {
			page = append(page, last.ID)
			return nil
		}); err != nil {
			return err
		}
		for batch := range slices.Chunk(page, leasePruneBatch) {
			if err := s.removeLeases(ctx, cutoff, batch); err != nil {
				return err
			}
		}
		if len(page) < leasePrunePage {
			return nil
		}
	}
}

func (s *Service) removeLeases(ctx context.Context, cutoff time.Time, batch []string) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// A late event may have given a lease another deadline meanwhile.
		rows, err := tx.Query(ctx, `SELECT l.id FROM backups.repository_leases l WHERE `+leaseRemovable+` AND l.id=ANY($2) FOR UPDATE OF l SKIP LOCKED`, cutoff, batch)
		if err != nil {
			return err
		}
		leases, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(leases) == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM backups.repository_lease_events WHERE (lease_id,seq) IN (
 SELECT lease_id,seq FROM backups.repository_lease_events WHERE lease_id=ANY($1) FOR UPDATE SKIP LOCKED)`, leases); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM backups.repository_leases l WHERE l.id=ANY($1) AND NOT EXISTS(SELECT 1 FROM backups.repository_lease_events e WHERE e.lease_id=l.id)`, leases)
		return err
	})
}
