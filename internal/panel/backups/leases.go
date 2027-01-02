package backups

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// ClockAllowance is the D83 allowance before a remote deadline proves expiry.
const ClockAllowance = 2 * time.Minute

// Lease is the durable admission record for an operation. Epoch changes never
// imply process termination; a previous epoch's row remains a blocker.
type Lease struct {
	ID, RepositoryID, Kind, NodeID, AttemptID string
	Epoch                                     int64
	Duration                                  time.Duration
	CommandExpiresAt                          time.Time
	// SnapshotIDs guards known-ID forget admission while holding the repository
	// lock shared with from-backup creation and restore admission.
	SnapshotIDs []string
	// YieldToAdmitted marks routine maintenance (measurement, scan, sample,
	// check, prune): it refuses while an admitted backup, restore or download
	// awaits its build, which would otherwise settle as backup_repository_busy
	// (D113, TASK-0234).
	YieldToAdmitted bool
	// NodeRead marks a "check" lease of a command of the node that only reads
	// the repository (nodeReadTx). Restore is the restore that waits for it.
	NodeRead bool
	Restore  string
}

// heldError is the busy answer of a repository that a lease, an exclusive
// operation, an admitted operation or a restore holds. A job tries again soon
// (Worker.Work), because most of them end by themselves. A restore that failed
// after it had begun does not: it holds its backup until another restore
// succeeds or the server is deleted, and the job asks until then.
type heldError struct {
	error
	repository, by string // for the log
}

func (e *heldError) Unwrap() error { return e.error }

func held(repository, by string) error { return &heldError{busy(), repository, by} }

// blockingLease is the condition for a lease l that may still run at $2.
const blockingLease = `l.ended_at IS NULL AND $2 <= coalesce(l.confirmed_deadline,l.command_expires_at+make_interval(secs=>l.max_duration_seconds::double precision))+interval '2 minutes'`

// leaseBy names a lease of this kind in heldError.
func leaseBy(kind string) string { return "lease:" + kind }

// lockIdle follows the repository lock order. Expiry alone is not proof until
// the confirmed deadline (or delivery expiry plus maximum duration) + allowance.
func (s *Service) lockIdle(ctx context.Context, tx pgx.Tx, repo string) error {
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repo).Scan(&locked); err != nil {
		return domainError(err)
	}
	var kind string
	err := tx.QueryRow(ctx, `SELECT l.kind FROM backups.repository_leases l WHERE l.repository_id=$1 AND `+blockingLease+` ORDER BY l.id LIMIT 1`, repo, s.Clock.Now()).Scan(&kind)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return held(repo, leaseBy(kind))
}

// targetHeld returns heldError while an exclusive operation holds a repository
// of the target.
func (s *Service) targetHeld(ctx context.Context, target string) error {
	var repo, kind string
	err := s.Pool.QueryRow(ctx, `SELECT l.repository_id,l.kind FROM backups.repository_leases l JOIN backups.repositories r ON r.id=l.repository_id
 WHERE r.target_id=$1 AND l.kind IN ('exclusive','management') AND `+blockingLease+` ORDER BY l.id LIMIT 1`, target, s.Clock.Now()).Scan(&repo, &kind)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return held(repo, leaseBy(kind))
}

// AcquireLeaseTx must be called after any node/server locks in the caller's
// transaction. Shared admissions refuse a pending exclusive operation.
func (s *Service) AcquireLeaseTx(ctx context.Context, tx pgx.Tx, l Lease) (string, error) {
	if l.Duration <= 0 || l.Duration > maxLeaseDuration || l.Epoch < 0 {
		return "", validation("/lease")
	}
	if l.Kind == "exclusive" || l.Kind == "management" {
		if err := s.lockFreeTx(ctx, tx, l.RepositoryID); err != nil {
			return "", err
		}
		if l.Kind == "management" {
			if err := managementInPlaceTx(ctx, tx, l.RepositoryID, l.NodeID); err != nil {
				return "", err
			}
		}
		if l.YieldToAdmitted {
			admitted, err := s.admittedTx(ctx, tx, l.RepositoryID)
			if err != nil {
				return "", err
			}
			if admitted {
				return "", held(l.RepositoryID, "admitted_operation")
			}
		}
		if len(l.SnapshotIDs) != 0 {
			var referenced bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.backups b WHERE b.repository_id=$1 AND b.snapshot_id=ANY($2::text[]) AND (
 EXISTS(SELECT 1 FROM backups.restores r JOIN servers.servers s ON s.restore_id=r.id WHERE r.backup_id=b.id AND s.restore_state IS NOT NULL)
 OR EXISTS(SELECT 1 FROM servers.servers s WHERE s.from_backup_id=b.id AND s.provisioning='pending')))`, l.RepositoryID, l.SnapshotIDs).Scan(&referenced); err != nil {
				return "", err
			}
			if referenced {
				return "", held(l.RepositoryID, "restore")
			}
		}
	} else {
		if err := s.checkSharedAdmissionTx(ctx, tx, l.RepositoryID); err != nil {
			return "", err
		}
		if l.NodeRead {
			if err := s.nodeReadTx(ctx, tx, l); err != nil {
				return "", err
			}
		}
	}
	if l.ID == "" {
		l.ID = ids.New(ids.RepositoryLease)
	}
	l.CommandExpiresAt = l.CommandExpiresAt.Truncate(time.Microsecond)
	_, err := tx.Exec(ctx, `INSERT INTO backups.repository_leases(id,repository_id,kind,node_id,epoch,attempt_id,max_duration_seconds,command_expires_at,state,created_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,'pending',$9)`, l.ID, l.RepositoryID, l.Kind, l.NodeID, l.Epoch, l.AttemptID, int64(l.Duration/time.Second), l.CommandExpiresAt, s.Clock.Now())
	return l.ID, err
}

// implicitRead is the condition for a lease l of a node's command that only
// reads. The panel's own reads (beginRead) have the kind "check", too, but no
// command.
const implicitRead = `(l.kind='check' AND EXISTS(SELECT 1 FROM backups.management_commands m WHERE m.command_id=l.attempt_id AND m.lease_id=l.id))`

// nodeReadTx admits a command of the node that only reads the repository: a
// scan, a measurement or the size of a restore (TASK-0774). It shares the
// repository with downloads, and a backup or a restore may start beside it. The
// caller holds the repository row.
//
// It does not start beside a backup or a restore that already has its lease. The
// node runs these one after the other, and the few minutes of the read would run
// out in the queue. The restore that asks for its own size does not count.
//
// Routine work also waits for another read, for every admitted operation and for
// a digest build.
// The size of a restore goes before a digest build instead, which is stopped.
func (s *Service) nodeReadTx(ctx context.Context, tx pgx.Tx, l Lease) error {
	if err := managementInPlaceTx(ctx, tx, l.RepositoryID, l.NodeID); err != nil {
		return err
	}
	var kind string
	err := tx.QueryRow(ctx, `SELECT l.kind FROM backups.repository_leases l WHERE l.repository_id=$1 AND `+blockingLease+`
 AND (l.kind='backup' OR l.kind='restore' AND l.attempt_id<>$3 OR $4 AND `+implicitRead+`) ORDER BY l.id LIMIT 1`, l.RepositoryID, s.Clock.Now(), l.Restore, l.YieldToAdmitted).Scan(&kind)
	if err == nil {
		return held(l.RepositoryID, leaseBy(kind))
	}
	if !db.IsNoRows(err) {
		return err
	}
	if l.YieldToAdmitted {
		admitted, err := s.admittedTx(ctx, tx, l.RepositoryID)
		if err != nil {
			return err
		}
		if admitted {
			return held(l.RepositoryID, "admitted_operation")
		}
	}
	var building bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.digest_builds g JOIN backups.operation_commands c ON c.operation='download' AND c.operation_id=g.download_id JOIN backups.repository_leases l ON l.id=c.lease_id
 WHERE l.repository_id=$1 AND `+blockingLease+`)`, l.RepositoryID, s.Clock.Now()).Scan(&building); err != nil || !building {
		return err
	}
	if l.YieldToAdmitted {
		return held(l.RepositoryID, "digest_build")
	}
	// A build beside the download of a user cannot be stopped; the size is
	// measured beside both.
	alone, err := s.digestBuildAloneTx(ctx, tx, l.RepositoryID)
	if err != nil || !alone {
		return err
	}
	return &digestHeldError{held(l.RepositoryID, "digest_build"), l.RepositoryID}
}

// admittedTx reports whether an admitted backup, restore, download or
// comparison waits for its lease, which it gets when its command is built. It
// ends with the expiry of the operation, also when no node ever runs it. The
// caller holds the repository row, which every admission locks, too.
func (s *Service) admittedTx(ctx context.Context, tx pgx.Tx, repo string) (bool, error) {
	var admitted bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.operation_commands WHERE repository_id=$1 AND state='pending' AND lease_id IS NULL AND expires_at>$2)`, repo, s.Clock.Now()).Scan(&admitted)
	return admitted, err
}

// putOffError puts a management run off: River runs the job again later and
// does not count it as a failed attempt.
type putOffError struct{ snooze error }

func (e *putOffError) Error() string { return "backups: the repository moves: " + e.snooze.Error() }
func (e *putOffError) Unwrap() error { return e.snooze }

// transferPutOff is the wait before a run looks again whether the transfer of
// its server ended.
const transferPutOff = time.Minute

// managementInPlaceTx puts a management run on node off while a transfer moves
// the repository's server: until the commit a change of the source's copy
// would be missing on the target, and until a revert ended one of the target's
// copy would be missing on the source (TASK-0647). It also puts a run off that
// read the repository before it moved to another node. The caller holds the
// repository row, which the start, the commit and the revert of a transfer
// lock, too, so the transfer needs no lock of its own.
func managementInPlaceTx(ctx context.Context, tx pgx.Tx, repo, node string) error {
	var server *string
	var owner string
	if err := tx.QueryRow(ctx, `SELECT server_id,node_id FROM backups.repositories WHERE id=$1`, repo).Scan(&server, &owner); err != nil {
		return err
	}
	if server != nil {
		moving, err := transferstate.Active(ctx, tx, *server)
		if err != nil {
			return err
		}
		if moving {
			return &putOffError{river.JobSnooze(transferPutOff)}
		}
	}
	if owner != node {
		return &putOffError{errNodePending}
	}
	return nil
}

// checkSharedAdmissionTx closes the API admission race without reserving an
// execution lease before repository initialization or restore-size measurement.
// The build transaction repeats it when acquiring the execution lease (D113).
func (s *Service) checkSharedAdmissionTx(ctx context.Context, tx pgx.Tx, repo string) error {
	var op *string
	if err := tx.QueryRow(ctx, `SELECT exclusive_op FROM backups.repositories WHERE id=$1 FOR UPDATE`, repo).Scan(&op); err != nil {
		return domainError(err)
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.repository_leases WHERE repository_id=$1 AND kind IN ('exclusive','management') AND ended_at IS NULL
 AND $2 <= coalesce(confirmed_deadline,command_expires_at+make_interval(secs=>max_duration_seconds::double precision))+interval '2 minutes')`, repo, s.Clock.Now()).Scan(&active); err != nil {
		return err
	}
	if op != nil && !active {
		if _, err := tx.Exec(ctx, `UPDATE backups.repositories r SET exclusive_op=NULL WHERE r.id=$1 AND EXISTS(SELECT 1 FROM backups.repository_leases l WHERE l.id=r.exclusive_op AND (l.ended_at IS NOT NULL OR $2>coalesce(l.confirmed_deadline,l.command_expires_at+make_interval(secs=>l.max_duration_seconds::double precision))+interval '2 minutes'))`, repo, s.Clock.Now()); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT exclusive_op FROM backups.repositories WHERE id=$1`, repo).Scan(&op); err != nil {
			return err
		}
	}
	if op != nil || active {
		return held(repo, "exclusive_operation")
	}
	return nil
}

// ValidAttemptID reports whether id has the form of an attempt ID: of a backup,
// a restore or a download, or the command ID of a management operation (D96).
func ValidAttemptID(id string) bool {
	return ids.Valid(ids.BackupAttempt, id) || ids.Valid(ids.Restore, id) || ids.Valid(ids.BackupDownload, id) || ids.Valid(ids.Command, id)
}

// ApplyLeaseEventTx is called inside the node's epoch-checked transaction.
// seq is from the independent durable OperationEvent sequence (D96).
func (s *Service) ApplyLeaseEventTx(ctx context.Context, tx pgx.Tx, node string, epoch, seq int64, e *daemonv1.LeaseEvent) error {
	if epoch < 0 {
		return validation("/lease")
	}
	if e == nil || seq < 1 || e.GetEpoch() > math.MaxInt64 || e.GetEpoch() != uint64(epoch) || !e.GetAt().IsValid() {
		return validation("/lease")
	}
	// The event of an implicit lease, which the command of a node has, has no
	// lease ID.
	if !ids.Valid(ids.BackupRepository, e.GetRepositoryId()) || !ValidAttemptID(e.GetAttemptId()) || e.GetLeaseId() != "" && !ids.Valid(ids.RepositoryLease, e.GetLeaseId()) {
		return validation("/lease")
	}
	var id, repo, kind, state string
	var implicit bool
	var duration int64
	var expiry time.Time
	var confirmed *time.Time
	// Implicit leases are identified by cmd_ attempt. Explicit leases
	// must match both the supplied ID and attempt, never an arbitrary repository.
	err := tx.QueryRow(ctx, `SELECT * FROM (SELECT l.id,l.repository_id,l.kind,l.state,l.kind='management' OR `+implicitRead+` implicit,l.max_duration_seconds,l.command_expires_at,l.confirmed_deadline FROM backups.repository_leases l
 WHERE l.node_id=$1 AND l.epoch=$2 AND l.attempt_id=$3 AND l.repository_id=$4) l WHERE l.id=$5 OR l.implicit`, node, epoch, e.GetAttemptId(), e.GetRepositoryId(), e.GetLeaseId()).Scan(&id, &repo, &kind, &state, &implicit, &duration, &expiry, &confirmed)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repo).Scan(&locked); err != nil {
		return err
	}
	// The event refers to the lease, which the sweep may have removed meanwhile.
	if err := tx.QueryRow(ctx, `SELECT id FROM backups.repository_leases WHERE id=$1 FOR KEY SHARE`, id).Scan(&locked); err != nil {
		if db.IsNoRows(err) {
			return nil
		}
		return err
	}
	name := ""
	switch e.GetKind() {
	case daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED:
		name = "started"
	case daemonv1.LeaseEventKind_LEASE_EVENT_KIND_RENEWED:
		name = "renewed"
	case daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED:
		name = "ended"
	case daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE:
		name = "killed_at_deadline"
	default:
		return validation("/lease/kind")
	}
	var deadline *time.Time
	if e.GetDeadline() != nil {
		if !e.GetDeadline().IsValid() {
			return validation("/lease/deadline")
		}
		// PostgreSQL timestamptz stores microseconds; daemon clocks may report
		// nanoseconds, including when echoing a pre-upgrade command envelope.
		d := e.GetDeadline().AsTime().Truncate(time.Microsecond)
		latest := expiry.Add(time.Duration(duration) * time.Second)
		if implicit {
			latest = expiry
		}
		if d.After(latest.Truncate(time.Microsecond)) || confirmed != nil && !confirmed.Truncate(time.Microsecond).Equal(d) {
			return validation("/lease/deadline")
		}
		deadline = &d
	}
	if name == "started" && deadline == nil {
		return validation("/lease/deadline")
	}
	ended := name == "ended" || name == "killed_at_deadline"
	if ended && !e.GetProcessEnded() {
		return validation("/lease/process_ended")
	}
	if name == "renewed" && confirmed == nil {
		return validation("/lease/deadline")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO backups.repository_lease_events(lease_id,seq,epoch,kind,deadline,at,process_ended) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, id, seq, epoch, name, deadline, e.GetAt().AsTime(), e.GetProcessEnded()); err != nil {
		return err
	}
	if state == "ended" || state == "killed_at_deadline" || state == "fenced" {
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE backups.repository_leases SET state=$2,confirmed_deadline=coalesce(confirmed_deadline,$3),ended_at=CASE WHEN $4 THEN $5 ELSE ended_at END WHERE id=$1`, id, name, deadline, ended, s.Clock.Now())
	if err == nil && kind == "download" && name == "started" {
		return s.settleStreamTx(ctx, tx, e.GetAttemptId())
	}
	return err
}

// FenceAttemptTx accepts only a same-or-later epoch Hello proving this node's
// attempt has no processes left. Re-enrollment itself never calls this method.
// Both commands of a download name the same attempt: the end of its export
// build must not end the lease of the stream that replaced it. The first
// command has the attempt of the lease, so both lookups have an index.
func (s *Service) FenceAttemptTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, command, attempt string) error {
	_, err := tx.Exec(ctx, `UPDATE backups.repository_leases l SET state='fenced',ended_at=$4 WHERE l.node_id=$1 AND l.epoch<=$2 AND l.attempt_id=$3 AND l.ended_at IS NULL
 AND (l.kind<>'download' OR NOT EXISTS(SELECT 1 FROM backups.operation_commands c WHERE c.operation='download' AND c.attempt_id=l.attempt_id) OR EXISTS(SELECT 1 FROM backups.operation_commands c WHERE c.id=$5 AND c.lease_id=l.id))`, node, epoch, attempt, s.Clock.Now(), command)
	return err
}

// ExclusiveDuration is the hard maximum of a management operation (D63/D103).
func ExclusiveDuration(op string) time.Duration {
	switch op {
	case "forget":
		return 30 * time.Minute
	case "prune", "check", "sample":
		return 6 * time.Hour
	case "unlock", "stats", "measure", "snapshots":
		return 5 * time.Minute
	case "suspicious_delete":
		return 30 * time.Minute
	case "delete":
		return 2 * time.Hour
	default:
		return 10 * time.Minute
	}
}

// beginRead protects panel-side enumeration/statistics from exclusive jobs.
// Its deadline is fixed at admission and the Linux child is parent-bound.
func (s *Service) beginRead(ctx context.Context, r Repository, op string) (string, error) {
	var lease string
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		lease, err = s.AcquireLeaseTx(ctx, tx, Lease{RepositoryID: r.ID, NodeID: r.NodeID, Epoch: r.Epoch, Kind: "check", AttemptID: ids.New(ids.Command), Duration: ExclusiveDuration(op), CommandExpiresAt: s.Clock.Now()})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE backups.repository_leases SET state='started',confirmed_deadline=$2 WHERE id=$1`, lease, s.Clock.Now().Add(ExclusiveDuration(op)).Truncate(time.Microsecond))
		return err
	})
	return lease, err
}
