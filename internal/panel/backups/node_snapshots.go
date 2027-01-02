package backups

import (
	"context"
	"slices"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

func snapshotID(id string) bool { return len(id) == 64 && strings.Trim(id, "0123456789abcdef") == "" }

func (s *Service) recordMaintenance(ctx context.Context, repository, operation string, ok bool) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repository).Scan(&id); err != nil {
			return domainError(err)
		}
		return s.recordMaintenanceTx(ctx, tx, repository, operation, ok, "")
	})
}

// recordMaintenanceTx stores the outcome of an operation and, with a lease, ends
// the exclusive operation of that lease. Both are one UPDATE: PostgreSQL checks
// the foreign keys of a row again when a transaction updates it a second time,
// and the caller must not reach the server row behind the repository row
// (lock order, internal/panel/doc.go).
func (s *Service) recordMaintenanceTx(ctx context.Context, q db.DBTX, repository, operation string, ok bool, lease string) error {
	_, err := q.Exec(ctx, `WITH recorded AS (INSERT INTO backups.maintenance_results(repository_id,operation,checked_at,ok) VALUES($1,$2,$3,$4) ON CONFLICT(repository_id,operation) DO UPDATE SET checked_at=excluded.checked_at,ok=excluded.ok,event_seq=excluded.event_seq RETURNING repository_id)
 UPDATE backups.repositories SET last_prune_at=CASE WHEN $2='prune' AND $4 THEN $3 ELSE last_prune_at END,forgets_since_prune=CASE WHEN $2='prune' AND $4 THEN 0 ELSE forgets_since_prune END,last_check_at=CASE WHEN $2='check' THEN $3 ELSE last_check_at END,last_check_ok=CASE WHEN $2='check' THEN $4 ELSE last_check_ok END,last_sample_at=CASE WHEN $2='sample' THEN $3 ELSE last_sample_at END,last_sample_ok=CASE WHEN $2='sample' THEN $4 ELSE last_sample_ok END,exclusive_op=nullif(exclusive_op,$5) WHERE id IN (SELECT repository_id FROM recorded)`, repository, operation, s.Clock.Now(), ok, lease)
	return err
}

// storeSuspicious keeps a listed snapshot that no backup of the repository knows
// as evidence. Every listing stores through it: a snapshot without tags arrives
// as a nil slice, which would be NULL in the column. An entry without a time,
// such as one that could not be read, is completed once a listing has the time.
//
// The snapshot of an attempt that is still open is neither known nor suspicious
// yet: a scan runs beside a backup, or just before its receipt arrives
// (TASK-0774). A job decides once the attempt is settled. Another scan could
// not: it is a duplicate of the one that runs now, and the cursor may have
// passed the snapshot.
func (s *Service) storeSuspicious(ctx context.Context, tx pgx.Tx, repository, snapshot string, at time.Time, tags []string) error {
	open, err := openAttempt(ctx, tx, repository, tags)
	if err != nil {
		return err
	}
	if open {
		return s.enqueue(ctx, tx, JobArgs{Operation: opScanOpenAttempt, RepositoryID: repository, CommandID: snapshot, SnapshotTime: at, SnapshotTags: tags})
	}
	return s.storeEvidence(ctx, tx, repository, snapshot, at, tags, nil)
}

const (
	// opScanOpenAttempt is the rest of a scan that met the snapshot of an open
	// attempt.
	opScanOpenAttempt = "scan_open_attempt"
	// openAttemptWait is the wait before it looks again whether the attempt is
	// settled. An uncertain attempt can stay open for long.
	openAttemptWait = time.Minute
)

// scanOpenAttempt stores the snapshot of an attempt as suspicious unless the
// attempt succeeded with it. It waits for the end of the attempt. A repository
// that is gone by then needs no evidence.
func (s *Service) scanOpenAttempt(ctx context.Context, args JobArgs) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		open, err := openAttempt(ctx, tx, args.RepositoryID, args.SnapshotTags)
		if err != nil {
			return err
		}
		if open {
			return river.JobSnooze(openAttemptWait)
		}
		var id string
		err = tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR KEY SHARE`, args.RepositoryID).Scan(&id)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.storeEvidence(ctx, tx, args.RepositoryID, args.CommandID, args.SnapshotTime, args.SnapshotTags, nil)
	})
}

// openAttempt reports whether the attempt that tags name may still succeed. An
// attempt that is settled, or that another one replaced, never opens again.
func openAttempt(ctx context.Context, q db.DBTX, repository string, tags []string) (open bool, err error) {
	attempt := attemptTag(tags)
	if attempt == nil {
		return false, nil
	}
	err = q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.backups WHERE repository_id=$1 AND attempt_id=$2 AND state IN ('pending','running','uncertain'))`, repository, *attempt).Scan(&open)
	return open, err
}

// attemptTag is the attempt that made a snapshot, by its own tag.
func attemptTag(tags []string) *string {
	var attempt *string
	for _, tag := range tags {
		if value, ok := strings.CutPrefix(tag, "halvo:attempt="); ok {
			attempt = &value
		}
	}
	return attempt
}

// storeDamagedSnapshot is storeSuspicious for a snapshot that cannot be read:
// its ID is all there is. A backup that was deleted before the listing does not
// know it any more. Its deletion left the file behind, as a release without
// RemoveDamaged did, and only this entry can still delete it.
func (s *Service) storeDamagedSnapshot(ctx context.Context, q db.DBTX, repository, snapshot string, listed time.Time) error {
	return s.storeEvidence(ctx, q, repository, snapshot, time.Time{}, nil, &listed)
}

func (s *Service) storeEvidence(ctx context.Context, q db.DBTX, repository, snapshot string, at time.Time, tags []string, deletedBefore *time.Time) error {
	if tags == nil {
		tags = []string{}
	}
	_, err := q.Exec(ctx, `INSERT INTO backups.suspicious_snapshots(repository_id,snapshot_id,time,tags,attempt_tag,first_seen_at) SELECT $1,$2,$3,$4,$5,$6 WHERE NOT EXISTS(SELECT 1 FROM backups.backups WHERE repository_id=$1 AND snapshot_id=$2 AND (deleted_at<=$8) IS NOT TRUE) ON CONFLICT(repository_id,snapshot_id) DO UPDATE SET time=excluded.time,tags=excluded.tags,attempt_tag=excluded.attempt_tag WHERE suspicious_snapshots.time=$7 AND excluded.time<>$7`, repository, snapshot, at, tags, attemptTag(tags), s.Clock.Now(), time.Time{}, deletedBefore)
	return err
}

// nodeScanSnapshots keeps the node's bounded enumeration cursor separate from
// receipt settlement. The stable job identity reuses a result after retries.
func (s *Service) nodeScanSnapshots(ctx context.Context, r Repository, runID string) error {
	var cursor string
	err := s.Pool.QueryRow(ctx, `SELECT cursor FROM backups.snapshot_cursors WHERE repository_id=$1`, r.ID).Scan(&cursor)
	if err != nil && !db.IsNoRows(err) {
		return err
	}
	access, err := s.nodeAccess(ctx, r)
	if err != nil {
		return err
	}
	effect := "scan/" + runID + "/" + cursor
	res, err := s.nodeEffect(ctx, r, effect, "snapshots", func(c *daemonv1.Command) error {
		c.Action = &daemonv1.Command_ListSnapshots{ListSnapshots: &daemonv1.ListSnapshots{Repository: access, Cursor: cursor, Limit: 1000}}
		return nil
	})
	if err != nil {
		return err
	}
	list := res.GetSnapshots()
	if list == nil {
		return unavailable()
	}
	// The node names a damaged snapshot by its ID alone.
	var damaged []string
	for _, info := range list.Snapshots {
		if info.Time.AsTime().IsZero() && info.TreeId == "" && len(info.Tags) == 0 {
			damaged = append(damaged, info.Id)
		}
	}
	next := ""
	if list.Truncated {
		next = list.NextCursor
		if next == "" || next == cursor {
			return unavailable()
		}
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := storeListedDigestsTx(ctx, tx, r.ID, list.Snapshots); err != nil {
			return err
		}
		// A backup deleted after the node was asked may still be in the answer.
		var asked time.Time
		if err := tx.QueryRow(ctx, `SELECT max(created_at) FROM backups.management_commands WHERE repository_id=$1 AND effect=$2`, r.ID, effect).Scan(&asked); err != nil {
			return err
		}
		for _, info := range list.Snapshots {
			var err error
			if slices.Contains(damaged, info.Id) {
				err = s.storeDamagedSnapshot(ctx, tx, r.ID, info.Id, asked)
			} else {
				err = s.storeSuspicious(ctx, tx, r.ID, info.Id, info.Time.AsTime(), info.Tags)
			}
			if err != nil {
				return err
			}
		}
		if err := s.settleListingTx(ctx, tx, r.ID, cursor == "" || list.CursorReset, next == "", len(damaged) == 0); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO backups.snapshot_cursors(repository_id,cursor,updated_at) VALUES($1,$2,$3) ON CONFLICT(repository_id) DO UPDATE SET cursor=excluded.cursor,updated_at=excluded.updated_at`, r.ID, next, s.Clock.Now())
		return err
	})
	if err != nil {
		return err
	}
	s.logDamaged(ctx, r.ID, damaged[:min(len(damaged), 10)])
	if next != "" {
		return errNodePending
	}
	return nil
}

// cleanListing marks, as a maintenance result, whether the pages of the current
// pass over a node's snapshots had no damaged one so far.
const cleanListing = "clean_listing"

// settleListingTx keeps the damaged-snapshot reason in line with what the node
// lists: it gives no reason for a failed prune, and with a damaged snapshot every
// prune fails. A pass that saw every snapshot and none damaged ends the reason,
// and so does a prune that works. It writes the repository row at most once
// (recordMaintenanceTx has the reason).
func (s *Service) settleListingTx(ctx context.Context, tx pgx.Tx, repository string, first, last, clean bool) error {
	damaged := !clean
	if clean && !first {
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.maintenance_results WHERE repository_id=$1 AND operation=$2 AND ok)`, repository, cleanListing).Scan(&clean); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO backups.maintenance_results(repository_id,operation,checked_at,ok) VALUES($1,$2,$3,$4) ON CONFLICT(repository_id,operation) DO UPDATE SET checked_at=excluded.checked_at,ok=excluded.ok,event_seq=excluded.event_seq`, repository, cleanListing, s.Clock.Now(), clean); err != nil {
		return err
	}
	if damaged {
		return s.flagRefusal(ctx, tx, repository, IntegritySnapshotDamaged)
	}
	if !clean || !last {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE backups.repositories SET integrity_refused_at=NULL,integrity_refusal=NULL WHERE id=$1 AND integrity_refusal=$2`, repository, IntegritySnapshotDamaged)
	return err
}

func (s *Service) nodeDeleteSuspicious(ctx context.Context, r Repository, id int64, runID string) error {
	var snapshot string
	if err := s.Pool.QueryRow(ctx, `SELECT snapshot_id FROM backups.suspicious_snapshots WHERE id=$1 AND repository_id=$2 AND decision='delete'`, id, r.ID).Scan(&snapshot); err != nil {
		return domainError(err)
	}
	if !snapshotID(snapshot) {
		return unavailable()
	}
	access, err := s.nodeAccess(ctx, r)
	if err != nil {
		return err
	}
	_, err = s.nodeEffect(ctx, r, "suspicious/"+runID, "forget", func(c *daemonv1.Command) error {
		c.Action = &daemonv1.Command_ForgetSnapshots{ForgetSnapshots: &daemonv1.ForgetSnapshots{Repository: access, SnapshotIds: []string{snapshot}}}
		return nil
	})
	if err != nil {
		return err
	}
	return s.pruneAfterSuspicious(ctx, r.ID, id)
}

// pruneAfterSuspicious frees the space of a deleted suspicious snapshot, which
// no backup and so no forget evidence stands for (pruneIfDueTx). A suspicious
// path needs no prune.
func (s *Service) pruneAfterSuspicious(ctx context.Context, repository string, id int64) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var snapshot bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.suspicious_snapshots WHERE id=$1 AND repository_id=$2)`, id, repository).Scan(&snapshot); err != nil || !snapshot {
			return err
		}
		return s.enqueue(ctx, tx, JobArgs{Operation: "prune", RepositoryID: repository})
	})
}
