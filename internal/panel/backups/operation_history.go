package backups

import (
	"context"
	"errors"
	"time"
)

// maxLeaseDuration is the longest lease of any operation (AcquireLeaseTx): the
// 48 h of the largest backup and the 6 h in which its download may be read.
const maxLeaseDuration = 54 * time.Hour

// commandRetention is how long a settled operation command stays. It exceeds
// everything that can still name one:
//
//   - The daemon lists a finished operation in its Hello for 7 days after its
//     end, and an operation ends at most maxLeaseDuration after its command
//     expired.
//   - A node that was off or cut off for weeks reports an attempt that the
//     panel settled meanwhile. A report changes nothing about a settled
//     command, and nothing either once it is gone; until then the panel tells
//     it from one it never sent.
//   - Both attempts of a backup fit in 48 h, a download and its second Prepare
//     in maxLeaseDuration.
//   - A database restored from a dump makes every settled row older by the age
//     of the dump at once. The nodes still list their last 7 days, so the dump
//     may be about 80 days old.
//
// The time counts from the settlement, not from the command: a command nobody
// reported on for months is settled first and stays as long as any other.
const commandRetention = 90 * 24 * time.Hour

// One sweep removes at most commandPruneBatches batches, so a panel with years
// of history gets rid of it within minutes and without one long transaction.
const (
	commandPruneBatch   = 1000
	commandPruneBatches = 10
)

// historyBudget is how long one sweep removes old rows. River ends the job of a
// sweep after a minute, and the next one starts a minute after this one.
const historyBudget = 20 * time.Second

// PruneHistory removes old commands and leases. It is the last step of a sweep:
// nothing waits for it, and on a large panel it can take longer than the rest.
// Every batch is a transaction of its own, so what is gone stays gone when the
// time is over, and the next sweep goes on.
func (s *Service) PruneHistory(ctx context.Context) error {
	limited, cancel := context.WithTimeout(ctx, historyBudget)
	defer cancel()
	// The leases come after the commands that name them. None of the steps
	// needs the success of another.
	steps := []error{s.pruneOperationCommands(limited), s.pruneManagementCommands(limited), s.pruneLeases(limited)}
	if err := errors.Join(steps...); err != nil {
		s.Logger.WarnContext(ctx, "Old backup commands and leases were not all removed, the next sweep goes on", "error", err)
	}
	var failures error
	for _, err := range steps {
		// Out of time is no reason to repeat the whole sweep.
		if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

// pruneOperationCommands removes the commands settled for commandRetention.
// Each batch is a transaction of its own and never waits for a row that a
// report holds. A command whose backup, restore, comparison or download is
// still open stays, whatever its age: ForceFail and the expiry of a comparison
// read it. The state of a settled row never changes again, so the condition on
// expires_at, which has the index, only defers a row that settled early.
func (s *Service) pruneOperationCommands(ctx context.Context) error {
	cutoff := s.Clock.Now().Add(-commandRetention)
	for range commandPruneBatches {
		tag, err := s.Pool.Exec(ctx, `DELETE FROM backups.operation_commands WHERE id IN (
 SELECT o.id FROM infra.nodes n CROSS JOIN LATERAL (
  SELECT c.id FROM backups.operation_commands c
  WHERE c.node_id=n.id AND c.state IN ('succeeded','failed','fenced') AND c.expires_at<$1 AND c.completed_at<$1
  AND NOT EXISTS(SELECT 1 FROM backups.backups b WHERE c.operation='backup' AND b.id=c.operation_id AND b.state IN ('pending','running','uncertain'))
  AND NOT EXISTS(SELECT 1 FROM backups.restores r WHERE c.operation='restore' AND r.id=c.operation_id AND r.state IN ('pending','running','uncertain'))
  AND NOT EXISTS(SELECT 1 FROM backups.comparisons p WHERE c.operation='compare' AND p.id=c.operation_id AND p.state='pending')
  AND NOT EXISTS(SELECT 1 FROM backups.downloads d WHERE c.operation='download' AND d.id=c.operation_id)
  LIMIT $2 FOR UPDATE OF c SKIP LOCKED) o LIMIT $2)`, cutoff, commandPruneBatch)
		if err != nil {
			return err
		}
		if tag.RowsAffected() < commandPruneBatch {
			return nil
		}
	}
	return nil
}
