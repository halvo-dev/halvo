package backups

import (
	"context"
	"math"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// Backup digests (SPEC-0006 D125). They are metadata for people and API
// clients: no restore, compare or delete decision reads them.

// contentDigest is Backup.content_digest for a reported root tree ID: nil for
// a daemon that reports none, not ok for anything but 64 lower-case hex
// characters.
func contentDigest(tree string) (digest *string, ok bool) {
	if tree == "" {
		return nil, true
	}
	if !snapshotID(tree) {
		return nil, false
	}
	value := "restic-tree:" + tree
	return &value, true
}

// malformedDigests logs that a node reported count digests that are none. Only
// they are ignored: the backup or listing they came with is still applied. The
// value is the node's own text and stays out of the log.
func (s *Service) malformedDigests(ctx context.Context, command string, count int) {
	if count > 0 {
		s.Logger.WarnContext(ctx, "Ignored malformed backup content digests", "command_id", command, "count", count)
	}
}

// storeListedDigestsTx gives the repository's backups that have no digest yet
// the one from a validated snapshot listing of its node. A snapshot ID covers
// its tree, so a stored digest never changes.
func storeListedDigestsTx(ctx context.Context, tx pgx.Tx, repository string, list []*daemonv1.SnapshotInfo) error {
	var snapshots, digests []string
	for _, info := range list {
		if digest, ok := contentDigest(info.GetTreeId()); ok && digest != nil {
			snapshots, digests = append(snapshots, info.GetId()), append(digests, *digest)
		}
	}
	if len(snapshots) == 0 {
		return nil
	}
	// Repository before backups, as every other writer of several backups.
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repository).Scan(&locked); err != nil {
		return domainError(err)
	}
	_, err := tx.Exec(ctx, `UPDATE backups.backups b SET content_digest=l.digest FROM unnest($2::text[],$3::text[]) AS l(snapshot,digest)
 WHERE b.repository_id=$1 AND b.snapshot_id=l.snapshot AND b.state='succeeded' AND b.content_digest IS NULL`, repository, snapshots, digests)
	return err
}

const (
	// maxDigestReads bounds the snapshots one gateway scan reads for digests:
	// its lease keeps prune, forget and delete waiting.
	maxDigestReads = 50
	// maxDigestReadErrors in a row mean the target is unreadable, not one snapshot.
	maxDigestReadErrors = 3
)

// readMissingDigests does the same for a gateway repository, which the panel
// lists itself: it reads the listed snapshots of backups without a digest. It
// never fails the finished scan because of a snapshot that cannot be read or a
// context that expires; a later scan tries again.
func (s *Service) readMissingDigests(ctx context.Context, repo Repo, repository string, listed []string) error {
	err := s.readDigests(ctx, repo, repository, listed)
	if ctx.Err() == nil {
		return err
	}
	return nil
}

func (s *Service) readDigests(ctx context.Context, repo Repo, repository string, listed []string) error {
	// Every read first moves its snapshot behind all others with a scheduling
	// marker (as the sweep does), so snapshots that never become readable, or
	// whose read uses up the time, cannot starve the rest.
	rows, err := s.Pool.Query(ctx, `SELECT b.snapshot_id FROM backups.backups b
 LEFT JOIN backups.maintenance_results m ON m.repository_id=b.repository_id AND m.operation='digest/'||b.snapshot_id
 WHERE b.repository_id=$1 AND b.snapshot_id=ANY($2::text[]) AND b.state='succeeded' AND b.deleted_at IS NULL AND b.content_digest IS NULL
 ORDER BY coalesce(m.event_seq,0),b.id LIMIT $3`, repository, listed, maxDigestReads)
	if err != nil {
		return err
	}
	unknown, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	unread, failed := 0, 0
	for _, snapshot := range unknown {
		if err := s.recordSweepVisit(ctx, s.Pool, repository, "digest/"+snapshot); err != nil {
			return err
		}
		info, err := s.Runner.CatSnapshot(ctx, repo, snapshot)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			unread++
			if failed++; failed == maxDigestReadErrors {
				break
			}
			continue
		}
		failed = 0
		digest, ok := contentDigest(info.Tree)
		if info.ID != snapshot || !ok || digest == nil {
			unread++
			continue
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE backups.backups SET content_digest=$3 WHERE repository_id=$1 AND snapshot_id=$2 AND state='succeeded' AND content_digest IS NULL`, repository, snapshot, *digest); err != nil {
			return err
		}
	}
	if unread > 0 {
		s.Logger.WarnContext(ctx, "Backup content digests not read", "repository_id", repository, "count", unread)
	}
	// Only a backup that still needs its digest keeps a marker.
	_, err = s.Pool.Exec(ctx, `DELETE FROM backups.maintenance_results m WHERE m.repository_id=$1 AND m.operation LIKE 'digest/%'
 AND NOT EXISTS(SELECT 1 FROM backups.backups b WHERE b.repository_id=m.repository_id AND 'digest/'||b.snapshot_id=m.operation AND b.state='succeeded' AND b.deleted_at IS NULL AND b.content_digest IS NULL)`, repository)
	return err
}

// storeArchiveDigestTx stores the SHA-256 of an export. An export with the same
// bytes keeps the time of the first one; other bytes replace both.
func (s *Service) storeArchiveDigestTx(ctx context.Context, tx pgx.Tx, backup, sha256 string) error {
	_, err := tx.Exec(ctx, `UPDATE backups.backups SET archive_sha256=$2,archive_sha256_at=$3 WHERE id=$1 AND state='succeeded' AND deleted_at IS NULL AND archive_sha256 IS DISTINCT FROM $2`, backup, sha256, s.Clock.Now())
	return err
}

// ApplyExportReadyTx stores the SHA-256 of a finished export as the backup's
// archive digest. The event names a download; only the node and epoch that
// download was prepared on may report it (S-04). A grant that waits for this
// export gets its token now (SPEC-0006 D124); one that was canceled or ended
// otherwise stays as it is.
func (s *Service) ApplyExportReadyTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, ready *daemonv1.BackupExportReady) error {
	if !snapshotID(ready.GetSha256()) {
		return validation("/export_ready/sha256")
	}
	if found, err := s.digestBuiltTx(ctx, tx, node, epoch, ready); err != nil || found {
		return err
	}
	c, waiting, err := s.exportingTx(ctx, tx, node, epoch, ready.GetDownloadId())
	if err != nil {
		return err
	}
	var backup string
	if err := tx.QueryRow(ctx, `SELECT backup_id FROM backups.downloads WHERE id=$1`, c.op).Scan(&backup); err != nil {
		return err
	}
	if err := s.storeArchiveDigestTx(ctx, tx, backup, ready.GetSha256()); err != nil || !waiting {
		return err
	}
	if id := ready.GetExportId(); id == "" || len(id) > 64 || ready.GetSizeBytes() > math.MaxInt64 {
		return s.failDownloadTx(ctx, tx, c.op, apierrors.BackupFailed)
	}
	return s.prepareAgainTx(ctx, tx, c, ready)
}
