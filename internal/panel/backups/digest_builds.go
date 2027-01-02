package backups

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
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
// Nobody waits for the digest, so it gives way: a build starts only while the
// node serves no download somebody asked for and no exclusive work waits for the
// repository, one at a time for each node, and its failure changes nothing about
// the backup. A build that already runs is stopped as soon as something else
// needs the repository for itself (stopDigestBuild): a deletion, a restore, a
// transfer, another key. Only routine maintenance waits for it. What a build
// still costs: a download that somebody starts for the same server meanwhile
// streams and cannot be resumed.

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
	// digestBuildTries bounds the backups one sweep looks at for each node, when
	// the ones before them were put off.
	digestBuildTries = 20
	// digestBuildStop is how often a restore looks whether the build it stopped
	// has ended.
	digestBuildStop = 5 * time.Second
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
 WHERE b.id=g.backup_id AND g.download_id IS NULL AND (g.created_at<=$1 OR b.deleted_at IS NOT NULL OR b.archive_sha256 IS NOT NULL OR n.backup_archive_digest IS DISTINCT FROM $2 OR n.backup_export_max_bytes=0)`,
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
		// One transaction for each backup: it locks the server.
		for range digestBuildTries {
			var next bool
			err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) (err error) {
				next, err = s.startDigestBuildTx(ctx, tx, node)
				return err
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				// A digest never keeps the rest of the maintenance from running.
				s.Logger.WarnContext(ctx, "Backup digest build not started", "node_id", node, "error", err.Error())
			}
			if err != nil || !next {
				break
			}
		}
	}
	return nil
}

// startDigestBuildTx starts the oldest due build of a node that has no download
// open. It locks like CreateDownload: node, server, repository, backup. next
// reports that it put this backup off instead, so another one may start.
func (s *Service) startDigestBuildTx(ctx context.Context, tx pgx.Tx, node string) (next bool, err error) {
	now := s.Clock.Now()
	if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR NO KEY UPDATE`, node).Scan(&node); err != nil {
		return false, err
	}
	if exports, err := infra.SupportsBackupExports(ctx, tx, node); err != nil || !exports {
		return false, err
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.operation_commands c LEFT JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.node_id=$1 AND c.expires_at>$3 AND `+openDownload+`)`, node, now, now.Add(-maxLeaseDuration-ClockAllowance)).Scan(&busy); err != nil || busy {
		return false, err
	}
	var backup, server, repo string
	err = tx.QueryRow(ctx, `SELECT b.id,v.id,b.repository_id FROM backups.digest_builds g JOIN backups.backups b ON b.id=g.backup_id JOIN servers.servers v ON v.id=b.server_id
 WHERE v.node_id=$1 AND g.download_id IS NULL AND g.next_at<=$2 ORDER BY g.next_at,b.id LIMIT 1`, node, now).Scan(&backup, &server, &repo)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	v, err := loadServer(ctx, tx, server, true)
	if err != nil {
		return false, err
	}
	if v.node != node {
		return false, nil // moved meanwhile; the next sweep asks its new node
	}
	if err := s.digestBuildAdmittedTx(ctx, tx, v, repo, backup); err != nil {
		if problem.CodeOf(err) == apierrors.Internal {
			return false, err
		}
		_, err = tx.Exec(ctx, `UPDATE backups.digest_builds SET next_at=$2 WHERE backup_id=$1`, backup, now.Add(digestBuildPutOff))
		return true, err
	}
	id := ids.New(ids.BackupDownload)
	if tag, err := tx.Exec(ctx, `UPDATE backups.digest_builds SET download_id=$2,attempts=attempts+1 WHERE backup_id=$1 AND download_id IS NULL`, backup, id); err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	return false, s.queueCommandTx(ctx, tx, v, repo, "download", id, id, now.Add(digestBuildExpiry), true)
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
	if err := s.digestRepositoryFreeTx(ctx, tx, repo); err != nil {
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

// digestExclusiveJobs are the jobs that need a repository for themselves and
// that a build would keep waiting. Measuring and scanning are missing: they
// follow every backup and take minutes.
var digestExclusiveJobs = []string{opForgetTransferred, "prune", "check", "sample", "delete_repository", "suspicious_delete", "recovery", "credential_rotate"}

// digestRepositoryFreeTx refuses a build while exclusive work or a read of the
// node holds the repository or somebody waits for it. Without the read a build
// that has to stop is alone in the repository (digestBuildAloneTx). It locks the repository row, as whoever
// asks for such work does.
func (s *Service) digestRepositoryFreeTx(ctx context.Context, tx pgx.Tx, repo string) error {
	if err := s.checkSharedAdmissionTx(ctx, tx, repo); err != nil {
		return err
	}
	var read bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.repository_leases l WHERE l.repository_id=$1 AND `+blockingLease+` AND `+implicitRead+`)`, repo, s.Clock.Now()).Scan(&read); err != nil {
		return err
	}
	if read {
		return held(repo, leaseBy("check"))
	}
	wanted, err := repositoryWanted(ctx, tx, repo)
	if err != nil {
		return err
	}
	if wanted {
		return busy()
	}
	return nil
}

// repositoryWanted reports whether something waits for the repository that a
// build would be in the way of: a deleted backup, also one that is rotated out
// by a backup that still runs, a restore, which stops a build in a node_local
// repository before the node measures its size, a server that is created from a backup, or a job.
func repositoryWanted(ctx context.Context, q db.DBTX, repo string) (wanted bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.backups WHERE repository_id=$1 AND deletion_state='pending' AND deleted_at IS NULL)
 OR EXISTS(SELECT 1 FROM backups.restores x JOIN backups.backups b ON b.id=x.backup_id WHERE b.repository_id=$1 AND x.state IN ('pending','running','uncertain'))
 OR EXISTS(SELECT 1 FROM servers.servers v JOIN backups.backups b ON b.id=v.from_backup_id WHERE b.repository_id=$1 AND v.provisioning='pending')
 OR EXISTS(SELECT 1 FROM river_job WHERE kind=$2 AND state IN ('available','pending','running','retryable','scheduled') AND args @> jsonb_build_object('repository_id',$1::text) AND args->>'operation'=ANY($3))`,
		repo, JobArgs{}.Kind(), digestExclusiveJobs).Scan(&wanted)
	return wanted, err
}

// digestHeldError is a refusal for the sake of a digest build alone.
type digestHeldError struct {
	error
	repository string
}

func (e *digestHeldError) Unwrap() error { return e.error }

// digestBuildAloneTx reports whether a digest build is open and no lease but its
// own may still run. The caller holds the repository row, which the end of a
// lease locks, too.
func (s *Service) digestBuildAloneTx(ctx context.Context, tx pgx.Tx, repo string) (only bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.digest_builds g JOIN backups.operation_commands c ON c.operation_id=g.download_id LEFT JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.repository_id=$1 AND `+openDownload+`)
 AND NOT EXISTS(SELECT 1 FROM backups.repository_leases o WHERE o.repository_id=$1 AND o.ended_at IS NULL AND $2<=coalesce(o.confirmed_deadline,o.command_expires_at+make_interval(secs=>o.max_duration_seconds::double precision))+interval '2 minutes'
 AND NOT EXISTS(SELECT 1 FROM backups.digest_builds g JOIN backups.operation_commands c ON c.operation='download' AND c.operation_id=g.download_id WHERE c.lease_id=o.id))`, repo, s.Clock.Now()).Scan(&only)
	return only, err
}

// digestHeldTx makes a refusal a digestHeldError when a digest build alone is
// the reason for it.
func (s *Service) digestHeldTx(ctx context.Context, tx pgx.Tx, repo string, refusal error) error {
	only, err := s.digestBuildAloneTx(ctx, tx, repo)
	if err != nil {
		return err
	}
	if only {
		return &digestHeldError{refusal, repo}
	}
	return refusal
}

// lockFreeTx is lockIdle for work that goes before a digest build. Its caller
// hands a refusal to StopDigestBuild after the end of the transaction.
func (s *Service) lockFreeTx(ctx context.Context, tx pgx.Tx, repo string) error {
	err := s.lockIdle(ctx, tx, repo)
	if problem.CodeOf(err) == apierrors.BackupRepositoryBusy {
		return s.digestHeldTx(ctx, tx, repo, err)
	}
	return err
}

// StopDigestBuild stops the digest build that alone was the reason of a
// refusal, so that the next try succeeds. It does nothing for any other error.
// It must run outside the refused transaction, which holds the server.
func (s *Service) StopDigestBuild(ctx context.Context, refusal error) {
	var held *digestHeldError
	if !errors.As(refusal, &held) {
		return
	}
	if err := s.interruptDigestBuild(ctx, held.repository); err != nil {
		s.Logger.WarnContext(ctx, "Backup digest build not stopped", "repository_id", held.repository, "error", err.Error())
	}
}

// withdrawDigestBuild ends the build of a repository whose Prepare no
// connection ever got. The node knows nothing of it, so the repository is free
// at once.
func (s *Service) withdrawDigestBuild(ctx context.Context, repo string) error {
	var command string
	err := s.Pool.QueryRow(ctx, `SELECT c.id FROM backups.digest_builds g JOIN backups.operation_commands c ON c.operation='download' AND c.operation_id=g.download_id
 WHERE c.repository_id=$1 AND c.state='pending' AND (c.unsent OR c.lease_id IS NULL)`, repo).Scan(&command)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.failPendingOperation(ctx, command, apierrors.BackupRepositoryBusy, func(c operationCommand) bool { return c.unsent || c.lease == nil })
}

// interruptDigestBuild ends the digest build that alone holds the repository.
// When the node may have its Prepare, the DropBackupExport of its backup asks
// the node to stop it, and the node ends the lease only when the build has
// ended. That attempt counts, so that frequent backups do not make the node
// build in vain all day.
func (s *Service) interruptDigestBuild(ctx context.Context, repo string) error {
	if err := s.withdrawDigestBuild(ctx, repo); err != nil {
		return err
	}
	command, now := ids.New(ids.Command), s.Clock.Now()
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO backups.export_drops(command_id,node_id,epoch,server_id,backup_id,created_at,download_id)
 SELECT $3,c.node_id,c.epoch,c.server_id,g.backup_id,$2,g.download_id FROM backups.digest_builds g JOIN backups.backups b ON b.id=g.backup_id
 JOIN backups.operation_commands c ON c.operation='download' AND c.operation_id=g.download_id AND c.attempt_id=g.download_id JOIN backups.repository_leases l ON l.id=c.lease_id
 WHERE b.repository_id=$1 AND c.server_id IS NOT NULL AND l.ended_at IS NULL AND NOT EXISTS(SELECT 1 FROM backups.repository_leases o WHERE o.repository_id=$1 AND o.id<>l.id AND o.ended_at IS NULL
 AND $2<=coalesce(o.confirmed_deadline,o.command_expires_at+make_interval(secs=>o.max_duration_seconds::double precision))+interval '2 minutes') ON CONFLICT DO NOTHING`, repo, now, command)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.enqueue(ctx, tx, JobArgs{Operation: "export_drop", CommandID: command})
	})
}

// digestBuild is the running build behind a download without a grant.
type digestBuild struct {
	bytes  int64
	wanted bool // the backup exists, and the setting and exports are still on
}

// digestBuildOf returns the build that asked for a download. None was found when
// the download is the grant of a user.
func digestBuildOf(ctx context.Context, q db.DBTX, download string) (b digestBuild, found bool, err error) {
	err = q.QueryRow(ctx, `SELECT coalesce(b.total_bytes,0),b.state='succeeded' AND b.deleted_at IS NULL AND b.deletion_state IS NULL AND coalesce(n.backup_archive_digest=$2,false) AND n.backup_export_max_bytes IS DISTINCT FROM 0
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
	if !ids.Valid(ids.BackupDownload, download) {
		return "", false, nil
	}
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

// putOffDigestBuild gives a build back whose Prepare never left the panel
// because the repository was taken meanwhile. That says nothing about the
// export, so it costs no attempt.
func (s *Service) putOffDigestBuild(ctx context.Context, q db.DBTX, download string) error {
	_, err := q.Exec(ctx, `UPDATE backups.digest_builds SET download_id=NULL,attempts=attempts-1,next_at=$2 WHERE download_id=$1`, download, s.Clock.Now().Add(digestBuildPutOff))
	return err
}
