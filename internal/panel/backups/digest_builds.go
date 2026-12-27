package backups

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Digest builds (SPEC-0006 D125, AC-72). On a node with backup_archive_digest
// after_backup, every succeeded backup gets a row in backups.digest_builds. The
// sweep asks the node for the export with the first Prepare of a download that
// belongs to nobody: it is in digest_builds and not in downloads, its token was
// never signed, and it gets no second Prepare. ExportReady brings the SHA-256;
// the node drops the unused file after ten minutes.
//
// Nobody waits for the digest, so it never gets in the way: a build starts only
// while the node serves no download somebody asked for, one at a time for each
// node, and its failure changes nothing about the backup.

const (
	// A build that failed, also because the export had no room or the node was
	// busy with other downloads, is tried again digestBuildAttempts times.
	digestBuildAttempts = 3
	digestBuildRetry    = 15 * time.Minute
	// digestBuildAge is how long a backup waits for its turn. After that the
	// digest comes with the first download, as on every other node.
	digestBuildAge = 24 * time.Hour
	// digestBuildPutOff is the wait after a refusal that says nothing about the
	// export: maintenance, a transfer, a repository in use.
	digestBuildPutOff = 5 * time.Minute
	digestBuildExpiry = 5 * time.Minute
)

// openDownload holds for a command c, with its lease l, of a download that the
// node may still work on at $2.
const openDownload = `c.operation='download' AND ((c.lease_id IS NULL AND c.state='pending' AND c.expires_at>$2) OR (l.ended_at IS NULL AND $2<=coalesce(l.confirmed_deadline,l.command_expires_at+make_interval(secs=>l.max_duration_seconds::double precision))+interval '2 minutes'))`

// queueDigestBuildTx remembers a backup that just succeeded on node.
func (s *Service) queueDigestBuildTx(ctx context.Context, tx pgx.Tx, backup, node string) error {
	_, err := tx.Exec(ctx, `INSERT INTO backups.digest_builds(backup_id,created_at,next_at) SELECT $1,$3,$3 FROM infra.nodes
 WHERE id=$2 AND backup_archive_digest=$4 AND supports_backup_exports AND backup_export_max_bytes IS DISTINCT FROM 0 ON CONFLICT DO NOTHING`,
		backup, node, s.Clock.Now(), string(openapi.BackupArchiveDigestAfterBackup))
	return err
}

// sweepDigestBuilds ends builds that no answer will settle, forgets backups
// that need no digest any more and starts the next build of every idle node.
func (s *Service) sweepDigestBuilds(ctx context.Context) error {
	now := s.Clock.Now()
	// As for the build of a grant (sweepOperationHistory): the node enrolled
	// again, or the lease is over without a word about the export.
	rows, err := s.Pool.Query(ctx, `SELECT g.download_id FROM backups.digest_builds g
 LEFT JOIN backups.operation_commands c ON c.operation='download' AND c.operation_id=g.download_id AND c.attempt_id=g.download_id
 LEFT JOIN infra.nodes n ON n.id=c.node_id LEFT JOIN backups.repository_leases l ON l.id=c.lease_id
 WHERE g.download_id IS NOT NULL AND (c.id IS NULL OR n.enrollment_epoch<>c.epoch OR l.ended_at<$1
 OR $2>coalesce(l.confirmed_deadline,l.command_expires_at+make_interval(secs=>l.max_duration_seconds::double precision))+interval '2 minutes')`, now.Add(-10*time.Minute), now)
	if err != nil {
		return err
	}
	lost, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, download := range lost {
		if err := s.digestBuildFailed(ctx, s.Pool, download); err != nil {
			return err
		}
	}
	if _, err := s.Pool.Exec(ctx, `DELETE FROM backups.digest_builds g USING backups.backups b LEFT JOIN servers.servers v ON v.id=b.server_id LEFT JOIN infra.nodes n ON n.id=v.node_id
 WHERE b.id=g.backup_id AND g.download_id IS NULL AND (g.created_at<=$1 OR b.deleted_at IS NOT NULL OR b.archive_sha256 IS NOT NULL OR n.backup_archive_digest IS DISTINCT FROM $2)`,
		now.Add(-digestBuildAge), string(openapi.BackupArchiveDigestAfterBackup)); err != nil {
		return err
	}
	rows, err = s.Pool.Query(ctx, `SELECT DISTINCT n.id FROM backups.digest_builds g JOIN backups.backups b ON b.id=g.backup_id JOIN servers.servers v ON v.id=b.server_id JOIN infra.nodes n ON n.id=v.node_id
 WHERE g.download_id IS NULL AND g.next_at<=$1 AND n.last_seen_at>$2 ORDER BY n.id`, now, now.Add(-infra.OnlineWindow))
	if err != nil {
		return err
	}
	nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, node := range nodes {
		if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return s.startDigestBuildTx(ctx, tx, node) }); err != nil {
			if ctx.Err() != nil {
				return err
			}
			// A digest never keeps the rest of the maintenance from running.
			s.Logger.WarnContext(ctx, "Backup digest build not started", "node_id", node, "error", err.Error())
		}
	}
	return nil
}

// startDigestBuildTx starts the oldest due build of a node that has no download
// open. It locks like CreateDownload: node, server, repository, backup.
func (s *Service) startDigestBuildTx(ctx context.Context, tx pgx.Tx, node string) error {
	now := s.Clock.Now()
	if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR NO KEY UPDATE`, node).Scan(&node); err != nil {
		return err
	}
	if exports, err := infra.SupportsBackupExports(ctx, tx, node); err != nil || !exports {
		return err
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.operation_commands c LEFT JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.node_id=$1 AND c.expires_at>$3 AND `+openDownload+`)`, node, now, now.Add(-maxLeaseDuration-ClockAllowance)).Scan(&busy); err != nil || busy {
		return err
	}
	var backup, server, repo string
	err := tx.QueryRow(ctx, `SELECT b.id,v.id,b.repository_id FROM backups.digest_builds g JOIN backups.backups b ON b.id=g.backup_id JOIN servers.servers v ON v.id=b.server_id
 WHERE v.node_id=$1 AND g.download_id IS NULL AND g.next_at<=$2 ORDER BY g.next_at,b.id LIMIT 1`, node, now).Scan(&backup, &server, &repo)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	v, err := loadServer(ctx, tx, server, true)
	if err != nil {
		return err
	}
	if v.node != node {
		return nil // moved meanwhile; the next sweep asks its new node
	}
	if err := s.digestBuildAdmittedTx(ctx, tx, v, repo, backup); err != nil {
		if problem.CodeOf(err) == apierrors.Internal {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE backups.digest_builds SET next_at=$2 WHERE backup_id=$1`, backup, now.Add(digestBuildPutOff))
		return err
	}
	id := ids.New(ids.BackupDownload)
	if tag, err := tx.Exec(ctx, `UPDATE backups.digest_builds SET download_id=$2,attempts=attempts+1 WHERE backup_id=$1 AND download_id IS NULL`, backup, id); err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return s.queueOperationTx(ctx, tx, v, repo, "download", id, id, now.Add(digestBuildExpiry))
}

// digestBuildAdmittedTx refuses what CreateDownload refuses a user, too.
func (s *Service) digestBuildAdmittedTx(ctx context.Context, tx pgx.Tx, v serverRow, repo, backup string) error {
	if v.deleting || v.suspended {
		return busy()
	}
	if err := nodemaint.Check(ctx, tx, v.id); err != nil {
		return err
	}
	if err := transferstate.BackupConflict(ctx, tx, v.id); err != nil {
		return err
	}
	if err := s.checkSharedAdmissionTx(ctx, tx, repo); err != nil {
		return err
	}
	var ready bool
	if err := tx.QueryRow(ctx, `SELECT state='succeeded' AND deleted_at IS NULL AND deletion_state IS NULL FROM backups.backups WHERE id=$1 FOR UPDATE`, backup).Scan(&ready); err != nil {
		return domainError(err)
	}
	if !ready {
		return problem.New(apierrors.BackupNotReady, "The backup is not ready.")
	}
	return nil
}

// digestBuild is the running build behind a download without a grant.
type digestBuild struct {
	bytes  int64
	wanted bool // the backup exists and the setting is still on
}

// digestBuildOf returns the build that asked for a download. None was found when
// the download is the grant of a user.
func digestBuildOf(ctx context.Context, q db.DBTX, download string) (b digestBuild, found bool, err error) {
	err = q.QueryRow(ctx, `SELECT coalesce(b.total_bytes,0),b.state='succeeded' AND b.deleted_at IS NULL AND b.deletion_state IS NULL AND coalesce(n.backup_archive_digest=$2,false)
 FROM backups.digest_builds g JOIN backups.backups b ON b.id=g.backup_id LEFT JOIN servers.servers v ON v.id=b.server_id LEFT JOIN infra.nodes n ON n.id=v.node_id WHERE g.download_id=$1`,
		download, string(openapi.BackupArchiveDigestAfterBackup)).Scan(&b.bytes, &b.wanted)
	if db.IsNoRows(err) {
		return b, false, nil
	}
	return b, err == nil, err
}

// unsignedJTI is the token ID of a Prepare whose token nobody ever gets.
func unsignedJTI() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:]) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

// reportedDigestBuildTx reports whether download is a running build that this
// node and enrollment was asked for (S-04).
func reportedDigestBuildTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, download string) (command string, found bool, err error) {
	err = tx.QueryRow(ctx, `SELECT c.id FROM backups.digest_builds g JOIN backups.operation_commands c ON c.operation='download' AND c.operation_id=g.download_id AND c.attempt_id=g.download_id
 WHERE g.download_id=$1 AND c.node_id=$2 AND c.epoch=$3`, download, node, epoch).Scan(&command)
	if db.IsNoRows(err) {
		return "", false, nil
	}
	return command, err == nil, err
}

// digestBuiltTx stores the SHA-256 of a finished build and ends it.
func (s *Service) digestBuiltTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, ready *daemonv1.BackupExportReady) (found bool, err error) {
	command, found, err := reportedDigestBuildTx(ctx, tx, node, epoch, ready.GetDownloadId())
	if err != nil || !found {
		return false, err
	}
	if _, _, err := s.lockOperationTx(ctx, tx, node, epoch, command); err != nil {
		return true, err
	}
	var backup string
	err = tx.QueryRow(ctx, `DELETE FROM backups.digest_builds WHERE download_id=$1 RETURNING backup_id`, ready.GetDownloadId()).Scan(&backup)
	if db.IsNoRows(err) {
		return true, nil // the sweep gave it up meanwhile
	}
	if err != nil {
		return true, err
	}
	return true, s.storeArchiveDigestTx(ctx, tx, backup, ready.GetSha256())
}

// digestBuildFailed ends the running build of a download. The backup waits for
// another attempt, or keeps no digest. A grant of a user is not affected.
func (s *Service) digestBuildFailed(ctx context.Context, q db.DBTX, download string) error {
	_, err := q.Exec(ctx, `WITH last AS (DELETE FROM backups.digest_builds WHERE download_id=$1 AND attempts>=$2)
 UPDATE backups.digest_builds SET download_id=NULL,next_at=$3 WHERE download_id=$1 AND attempts<$2`, download, digestBuildAttempts, s.Clock.Now().Add(digestBuildRetry))
	return err
}
