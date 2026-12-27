package backups

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func (s *Service) queueOperationTx(ctx context.Context, tx pgx.Tx, v serverRow, repo, kind, op, attempt string, expires time.Time) error {
	return s.queueCommandTx(ctx, tx, v, repo, kind, op, attempt, expires, false)
}

// queueCommandTx is queueOperationTx that also marks the download of a digest
// build, which is nobody's download.
func (s *Service) queueCommandTx(ctx context.Context, tx pgx.Tx, v serverRow, repo, kind, op, attempt string, expires time.Time, forDigest bool) error {
	id := ids.New(ids.Command)
	if kind == "compare" || attempt == "" {
		// Older daemons/panels understand cmd_ attempt identities during
		// rollback; the public bcm_ ID belongs only to the comparison row.
		// The second Prepare of a download has no attempt of its own either.
		attempt = id
	}
	if _, err := tx.Exec(ctx, `INSERT INTO backups.operation_commands(id,repository_id,server_id,node_id,epoch,operation,operation_id,attempt_id,expires_at,created_at,generation,for_digest) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, id, repo, v.id, v.node, v.epoch, kind, op, attempt, expires, s.Clock.Now(), v.generation, forDigest); err != nil {
		return err
	}
	return s.enqueue(ctx, tx, JobArgs{Operation: "operation_deliver", CommandID: id})
}

type operationCommand struct {
	id, repo, server, node, kind, op, attempt, state string
	epoch, generation                                int64
	payload                                          []byte
	lease                                            *string
	expires, created                                 time.Time
	deadline                                         *time.Time
	unsent                                           bool // built, but never handed to a connection
}

func readCommand(ctx context.Context, q db.DBTX, id string) (operationCommand, error) {
	var c operationCommand
	err := q.QueryRow(ctx, `SELECT id,repository_id,coalesce(server_id,''),node_id,epoch,operation,operation_id,attempt_id,state,payload,lease_id,expires_at,created_at,execution_deadline,generation,unsent FROM backups.operation_commands WHERE id=$1`, id).Scan(&c.id, &c.repo, &c.server, &c.node, &c.epoch, &c.kind, &c.op, &c.attempt, &c.state, &c.payload, &c.lease, &c.expires, &c.created, &c.deadline, &c.generation, &c.unsent)
	return c, err
}

func (s *Service) buildOperationTx(ctx context.Context, tx pgx.Tx, c operationCommand, v serverRow, r Repository) (*daemonv1.Command, error) {
	if c.generation < 1 || v.upload < 0 || v.upload > math.MaxUint32 || v.download < 0 || v.download > math.MaxUint32 {
		return nil, unavailable()
	}
	if c.kind == "compare" && (v.node != c.node || r.NodeID != c.node) {
		return nil, problem.New(apierrors.BackupWrongNode, "The backup belongs to another node.")
	}
	// Only ready repositories can disclose a credential; repository init precedes
	// this admission, so its exclusive lease cannot deadlock the first backup.
	if r.State != "ready" {
		return nil, river.JobSnooze(time.Second)
	}
	var resumable *bool
	var exported bool // the export is ready, this Prepare brings its token
	var snapshotBytes int64
	var digest digestBuild
	var forDigest bool // the download is for a digest, not for a user
	if c.kind == "download" {
		var err error
		if digest, forDigest, err = digestBuildOf(ctx, tx, c.op); err != nil {
			return nil, err
		}
		if forDigest && !digest.wanted {
			return nil, problem.New(apierrors.OperationCanceled, "The digest is not wanted any more.")
		}
		if forDigest {
			if err := s.digestRepositoryFreeTx(ctx, tx, r.ID); err != nil {
				return nil, err
			}
		}
	}
	if c.kind == "download" && !forDigest {
		var preparing bool
		if err := tx.QueryRow(ctx, `SELECT d.state='preparing',d.resumable,d.size_bytes IS NOT NULL,coalesce(b.total_bytes,0) FROM backups.downloads d JOIN backups.backups b ON b.id=d.backup_id WHERE d.id=$1`, c.op).Scan(&preparing, &resumable, &exported, &snapshotBytes); err != nil {
			if db.IsNoRows(err) { // a digest build that the sweep gave up
				return nil, problem.New(apierrors.OperationCanceled, "The download is gone.")
			}
			return nil, err
		}
		if !preparing {
			return nil, problem.New(apierrors.OperationCanceled, "The download was canceled.")
		}
	}
	var comparisonBackup, comparisonSnapshot string
	if c.kind == "compare" {
		// Serialize with admin deletes as well as client mutations. Refuse an
		// unusable snapshot before creating a lease that was never delivered.
		if err := s.checkSharedAdmissionTx(ctx, tx, r.ID); err != nil {
			return nil, err
		}
		err := tx.QueryRow(ctx, `SELECT b.id,b.snapshot_id FROM backups.comparisons c JOIN backups.backups b ON b.id=c.backup_id WHERE c.id=$1 AND c.state='pending' AND b.state='succeeded' AND b.snapshot_id IS NOT NULL AND b.deletion_state IS NULL AND b.deleted_at IS NULL`, c.op).Scan(&comparisonBackup, &comparisonSnapshot)
		if db.IsNoRows(err) {
			return nil, problem.New(apierrors.BackupNotReady, "The backup is not ready.")
		}
		if err != nil {
			return nil, err
		}
	}
	access, err := s.operationAccess(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	duration := backupDuration(v.disk << 20)
	if c.kind == "backup" {
		var attempts int
		var overall time.Time
		if err := tx.QueryRow(ctx, `SELECT attempts,overall_deadline FROM backups.backups WHERE id=$1`, c.op).Scan(&attempts, &overall); err != nil {
			return nil, err
		}
		if attempts > 1 {
			duration = min(duration, overall.Sub(s.Clock.Now()).Truncate(time.Second))
			if duration < time.Second {
				return nil, validation("/attempt_window")
			}
		}
	}
	switch c.kind {
	case "restore":
		var size int64
		if err := tx.QueryRow(ctx, `SELECT restore_size_bytes FROM backups.restores WHERE id=$1`, c.op).Scan(&size); err != nil {
			return nil, err
		}
		duration = restoreDuration(size)
		// Admission's preparation deadline covers stop and measurement. The
		// immutable daemon delivery window starts only after both have finished.
		c.expires = s.Clock.Now().Add(5 * time.Minute)
	case "download":
		duration = 6*time.Hour + 10*time.Minute
		if resumable == nil {
			// D124: the window of the build and D65's tail.
			duration = backupDuration(snapshotBytes) + 6*time.Hour
		}
		if forDigest {
			duration = backupDuration(digest.bytes) // nobody reads the export
		}
		if exported {
			// The token of an export reads no repository: it names the lease
			// that ended with the build.
			var seconds int64
			if err := tx.QueryRow(ctx, `SELECT l.id,l.max_duration_seconds FROM backups.operation_commands c JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.operation='download' AND c.operation_id=$1 AND c.attempt_id=$1`, c.op).Scan(&c.lease, &seconds); err != nil {
				return nil, err
			}
			duration = time.Duration(seconds) * time.Second
		}
	case "compare":
		duration = time.Minute
	}
	lease := ""
	if c.lease != nil {
		lease = *c.lease
	} else {
		kind := c.kind
		if kind == "compare" {
			kind = "check"
		}
		attempt := c.attempt
		if kind == "download" {
			attempt = c.op // the node names the download, for a second Prepare too
		}
		lease, err = s.AcquireLeaseTx(ctx, tx, Lease{RepositoryID: r.ID, NodeID: v.node, Epoch: c.epoch, Kind: kind, AttemptID: attempt, Duration: duration, CommandExpiresAt: c.expires})
		if err != nil {
			return nil, err
		}
	}
	l := &daemonv1.RepositoryLease{LeaseId: lease, DurationSeconds: uint32(duration / time.Second)}
	cmd := &daemonv1.Command{CommandId: c.id, ExpiresAt: timestamppb.New(c.expires)}
	switch c.kind {
	case "backup":
		var ignored []string
		var description []byte
		if err := tx.QueryRow(ctx, `SELECT ignored,description FROM backups.backups WHERE id=$1 AND attempt_id=$2`, c.op, c.attempt).Scan(&ignored, &description); err != nil {
			return nil, err
		}
		cmd.Action = &daemonv1.Command_BackupServer{BackupServer: &daemonv1.BackupServer{BackupId: c.op, ServerId: v.id, Generation: uint64(c.generation), Repository: access, Ignored: ignored, Description: description, UploadLimitKib: uint32(v.upload), Lease: l, AttemptId: c.attempt}}
	case "restore":
		var backup, snapshot, mode string
		var size int64
		if err := tx.QueryRow(ctx, `SELECT b.id,b.snapshot_id,r.mode,r.restore_size_bytes FROM backups.restores r JOIN backups.backups b ON b.id=r.backup_id WHERE r.id=$1`, c.op).Scan(&backup, &snapshot, &mode, &size); err != nil {
			return nil, err
		}
		m := daemonv1.RestoreMode_RESTORE_MODE_REPLACE
		if size < 0 {
			return nil, unavailable()
		}
		if mode == "merge" {
			m = daemonv1.RestoreMode_RESTORE_MODE_MERGE
		}
		cmd.Action = &daemonv1.Command_RestoreBackup{RestoreBackup: &daemonv1.RestoreBackup{RestoreId: c.op, ServerId: v.id, BackupId: backup, SnapshotId: snapshot, Repository: access, Mode: m, RestoreSize: uint64(size), DownloadLimitKib: uint32(v.download), Lease: l}}
	case "compare":
		cmd.Action = &daemonv1.Command_CompareBackup{CompareBackup: &daemonv1.CompareBackup{ComparisonId: c.op, ServerId: v.id, BackupId: comparisonBackup, SnapshotId: comparisonSnapshot, Repository: access, Lease: l, MaxEntries: 1000000, DownloadLimitKib: uint32(v.download)}}
	case "download":
		var backup, snapshot, jti string
		var expiry time.Time
		if forDigest {
			// A node that streams instead waits for this token until it expires.
			jti, expiry = unsignedJTI(), c.expires
			if err := tx.QueryRow(ctx, `SELECT b.id,b.snapshot_id FROM backups.digest_builds g JOIN backups.backups b ON b.id=g.backup_id WHERE g.download_id=$1`, c.op).Scan(&backup, &snapshot); err != nil {
				return nil, err
			}
		} else if err := tx.QueryRow(ctx, `SELECT b.id,b.snapshot_id,d.token_jti,d.expires_at FROM backups.downloads d JOIN backups.backups b ON b.id=d.backup_id WHERE d.id=$1`, c.op).Scan(&backup, &snapshot, &jti, &expiry); err != nil {
			return nil, err
		}
		cmd.Action = &daemonv1.Command_PrepareBackupDownload{PrepareBackupDownload: &daemonv1.PrepareBackupDownload{DownloadId: c.op, ServerId: v.id, BackupId: backup, SnapshotId: snapshot, Repository: access, ExpiresAt: timestamppb.New(expiry), DownloadLimitKib: uint32(v.download), TokenJti: jti, Lease: l, ResumableExport: resumable == nil || *resumable}}
	}
	payload, err := proto.Marshal(cmd)
	if err != nil {
		return nil, err
	}
	encrypted, err := s.seal("operation/"+c.id, secret.FromBytes(payload))
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE backups.operation_commands SET payload=$2,lease_id=$3,expires_at=$4,unsent=operation='download' WHERE id=$1`, c.id, encrypted, lease, c.expires)
	return cmd, err
}

func (s *Service) operationAccess(ctx context.Context, q db.DBTX, r Repository) (*daemonv1.RepositoryAccess, error) {
	t, err := s.Target(ctx, q, r.TargetID)
	if err != nil {
		return nil, err
	}
	if t.View.Kind == "node_local" {
		return s.nodeAccess(ctx, r)
	}
	if !r.CredentialReady || t.View.GatewayUrl == nil {
		return nil, unavailable()
	}
	key, err := s.open("repository/"+r.ID+"/server", r.ServerKey)
	if err != nil {
		return nil, err
	}
	pass, err := s.open("repository/"+r.ID+"/credential", r.Credential)
	if err != nil {
		return nil, err
	}
	return &daemonv1.RepositoryAccess{RepositoryId: r.ID, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY, Url: strings.TrimRight(*t.View.GatewayUrl, "/") + "/" + r.ID + "/", User: r.ID, Credential: pass.Reveal(), Password: key.Reveal(), CaPem: []byte(t.CA)}, nil
}

// DeliverOperation builds the immutable secret-bearing envelope once, after
// init, stores it encrypted and sends it only after the transaction commits.
func (s *Service) DeliverOperation(ctx context.Context, id string) error {
	c, err := readCommand(ctx, s.Pool, id)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if c.state != "pending" {
		return nil
	}
	if !s.Clock.Now().Before(c.expires) {
		return s.SweepOperations(ctx)
	}
	if c.kind == "restore" && c.payload == nil {
		var runtime string
		if err := s.Pool.QueryRow(ctx, `SELECT runtime_state FROM servers.servers WHERE id=$1`, c.server).Scan(&runtime); err != nil {
			return domainError(err)
		}
		if runtime != "offline" {
			return river.JobSnooze(time.Second)
		}
		if err := s.prepareRestoreSize(ctx, c); err != nil {
			var held *digestHeldError
			if errors.As(err, &held) {
				return river.JobSnooze(digestBuildStop) // the build is asked to stop
			}
			if problem.CodeOf(err) == apierrors.BackupRepositoryBusy {
				return s.failPendingOperation(ctx, id, apierrors.BackupRepositoryBusy, nil)
			}
			// The node refused the restore-size stats repeatedly: the
			// restore fails before anything was written, so restore_state
			// is released instead of staying pending until expiry.
			if errors.Is(err, errNodeRefused) {
				return s.failPendingOperation(ctx, id, apierrors.BackupTargetUnavailable, nil)
			}
			return err
		}
	}
	if c.payload != nil && c.unsent {
		// The connection was gone. A digest build gives way to whatever has
		// been asked for since then.
		var wanted bool
		err := s.Pool.QueryRow(ctx, `SELECT for_digest FROM backups.operation_commands WHERE id=$1`, id).Scan(&wanted)
		if err == nil && wanted {
			wanted, err = repositoryWanted(ctx, s.Pool, c.repo)
		}
		if err != nil {
			return err
		}
		if wanted {
			return s.withdrawDigestBuild(ctx, c.repo)
		}
	}
	cmd := &daemonv1.Command{}
	if c.payload != nil {
		data, err := s.open("operation/"+c.id, c.payload)
		if err != nil {
			return err
		}
		if err := proto.Unmarshal(data.RevealBytes(), cmd); err != nil {
			return err
		}
	} else {
		err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			var epoch int64
			if err := tx.QueryRow(ctx, `SELECT enrollment_epoch FROM infra.nodes WHERE id=$1 FOR SHARE`, c.node).Scan(&epoch); err != nil {
				return err
			}
			if epoch != c.epoch {
				return river.JobSnooze(time.Second)
			}
			if err := tx.QueryRow(ctx, `SELECT id FROM backups.operation_commands WHERE id=$1 FOR UPDATE`, id).Scan(&id); err != nil {
				return err
			}
			fresh, err := readCommand(ctx, tx, id)
			if err != nil {
				return err
			}
			if fresh.state != "pending" {
				return nil
			}
			if !s.Clock.Now().Before(fresh.expires) {
				return s.failOperationTx(ctx, tx, fresh, "command_expired", false)
			}
			if fresh.payload != nil {
				data, err := s.open("operation/"+id, fresh.payload)
				if err != nil {
					return err
				}
				return proto.Unmarshal(data.RevealBytes(), cmd)
			}
			v, err := loadServer(ctx, tx, fresh.server, true)
			if err != nil {
				return err
			}
			r, err := s.Repository(ctx, tx, fresh.repo)
			if err != nil {
				return err
			}
			built, err := s.buildOperationTx(ctx, tx, fresh, v, r)
			if err != nil {
				if problem.CodeOf(err) == apierrors.BackupRepositoryBusy || fresh.kind == "compare" && (problem.CodeOf(err) == apierrors.BackupNotReady || problem.CodeOf(err) == apierrors.BackupWrongNode) || fresh.kind == "download" && problem.CodeOf(err) == apierrors.OperationCanceled {
					return s.failOperationTx(ctx, tx, fresh, string(problem.CodeOf(err)), false)
				}
				return err
			}
			cmd = built
			return nil
		})
		if err != nil {
			return err
		}
	}
	if cmd.CommandId == "" {
		return nil
	}
	if s.Sender == nil {
		return unavailable()
	}
	// From here on the node may have the command. An error of SendEpoch says
	// that it was not handed to a connection, so the first send takes the mark
	// back; after a later one the node may still have the command.
	var first bool
	err = s.Pool.QueryRow(ctx, `UPDATE backups.operation_commands c SET unsent=false FROM (SELECT id,unsent FROM backups.operation_commands WHERE id=$1 AND state='pending' FOR UPDATE) o WHERE c.id=o.id RETURNING o.unsent`, id).Scan(&first)
	if db.IsNoRows(err) {
		return nil // settled meanwhile
	}
	if err != nil {
		return err
	}
	if err := s.Sender.SendEpoch(ctx, c.node, c.epoch, cmd); err != nil {
		if first {
			if _, err := s.Pool.Exec(ctx, `UPDATE backups.operation_commands SET unsent=true WHERE id=$1 AND state='pending'`, id); err != nil {
				return err
			}
		}
		return unavailable()
	}
	return river.JobSnooze(5 * time.Second)
}

// failPendingOperation settles an operation that is still pending. only, if not
// nil, is asked again under the locks.
func (s *Service) failPendingOperation(ctx context.Context, id string, code apierrors.Code, only func(operationCommand) bool) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		c, err := readCommand(ctx, tx, id)
		if err != nil {
			return err
		}
		var node string
		if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR SHARE`, c.node).Scan(&node); err != nil {
			return err
		}
		c, _, err = s.lockOperationTx(ctx, tx, c.node, c.epoch, id)
		if err != nil || c.state != "pending" || only != nil && !only(c) {
			return err
		}
		return s.failOperationTx(ctx, tx, c, string(code), false)
	})
}
