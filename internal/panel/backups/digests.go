package backups

import (
	"context"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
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

// readMissingDigests does the same for a gateway repository, which the panel
// lists itself: it reads the listed snapshots of backups without a digest. A
// snapshot that cannot be read keeps its backup without one and never fails
// the scan; the next scan tries again.
func (s *Service) readMissingDigests(ctx context.Context, repo Repo, repository string, listed []string) error {
	rows, err := s.Pool.Query(ctx, `SELECT snapshot_id FROM backups.backups WHERE repository_id=$1 AND snapshot_id=ANY($2::text[]) AND state='succeeded' AND deleted_at IS NULL AND content_digest IS NULL ORDER BY id`, repository, listed)
	if err != nil {
		return err
	}
	unknown, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	unread := 0
	for _, snapshot := range unknown {
		info, err := s.Runner.CatSnapshot(ctx, repo, snapshot)
		if ctx.Err() != nil {
			break
		}
		digest, ok := contentDigest(info.Tree)
		if err != nil || info.ID != snapshot || !ok || digest == nil {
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
	return nil
}

// ApplyExportReadyTx stores the SHA-256 of a finished export as the backup's
// archive digest. The event names a download; only the node and epoch that
// download was prepared on may report it (S-04). An export with the same bytes
// keeps the time of the first one; other bytes replace both.
func (s *Service) ApplyExportReadyTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, ready *daemonv1.BackupExportReady) error {
	if !snapshotID(ready.GetSha256()) {
		return validation("/export_ready/sha256")
	}
	var backup string
	err := tx.QueryRow(ctx, `SELECT d.backup_id FROM backups.downloads d JOIN backups.operation_commands c ON c.operation_id=d.id AND c.operation='download' WHERE d.id=$1 AND c.node_id=$2 AND c.epoch=$3`, ready.GetDownloadId(), node, epoch).Scan(&backup)
	if db.IsNoRows(err) {
		return missing()
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE backups.backups SET archive_sha256=$2,archive_sha256_at=$3 WHERE id=$1 AND state='succeeded' AND deleted_at IS NULL AND archive_sha256 IS DISTINCT FROM $2`, backup, ready.GetSha256(), s.Clock.Now())
	return err
}
