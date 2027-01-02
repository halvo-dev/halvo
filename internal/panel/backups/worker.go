package backups

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Worker runs durable infrastructure jobs. River stores only identifiers.
type Worker struct {
	river.WorkerDefaults[JobArgs]
	Service *Service
}

// JobTimeout is the maximum infrastructure job budget, including snapshot
// scanning, measurement and settlement after a six-hour exclusive operation.
// The health check uses this upper bound (SPEC-0010 D10).
const JobTimeout = 6*time.Hour + 15*time.Minute

// Timeout also determines when River rescues an interrupted running job.
// Short delivery and credential jobs must not inherit a prune's budget.
func (w *Worker) Timeout(job *river.Job[JobArgs]) time.Duration {
	switch job.Args.Operation {
	case "operation_deliver", "node_deliver", "export_drop", "gateway_sync", "gateway_refusals", "credential_rotate", "epoch_rotate", "measure", "scan", opScanOpenAttempt:
		return 15 * time.Minute
	case "forget_backup", opForgetTransferred:
		return ExclusiveDuration("forget") + 10*time.Minute
	case "delete_repository":
		return ExclusiveDuration("delete") + 10*time.Minute
	case "init":
		// Initialization publishes the recovery key before becoming ready.
		return ExclusiveDuration("init") + ExclusiveDuration("key") + 10*time.Minute
	default:
		return ExclusiveDuration(job.Args.Operation) + 15*time.Minute
	}
}

// busyRetry is the wait before a job tries again to get a repository that
// something else holds.
const busyRetry = 15 * time.Second

// Work implements river.Worker; a repository conflict is retried, never treated
// as a completed operation. A job that did not get its repository has not
// failed: it runs again after busyRetry, because the pauses of River between
// failed attempts grow to minutes and hours. Errors never include external
// command output.
func (w *Worker) Work(ctx context.Context, job *river.Job[JobArgs]) error {
	err := w.Service.Work(ctx, job.Args)
	var held *heldError
	if errors.As(err, &held) {
		if snoozes(job)%(int64(time.Minute/busyRetry)) == 0 {
			w.Service.Logger.InfoContext(ctx, "Backup job waits for its repository",
				"operation", job.Args.Operation, "repository_id", held.repository, "held_by", held.by)
		}
		return river.JobSnooze(busyRetry)
	}
	var snooze *river.JobSnoozeError
	if err != nil && job.Args.Operation == "forget_backup" && job.Attempt >= job.MaxAttempts && !errors.As(err, &snooze) {
		// No retry is left, so nothing else would end the deletion.
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		err = errors.Join(err, w.Service.markDeletionFailed(finish, job.Args.CommandID))
	}
	return err
}

// snoozes is how often River put the job off so far. River keeps the number in
// the metadata of the job.
func snoozes(job *river.Job[JobArgs]) int64 {
	if job.JobRow == nil {
		return 0
	}
	var metadata struct {
		Snoozes int64 `json:"snoozes"`
	}
	if err := json.Unmarshal(job.Metadata, &metadata); err != nil {
		return 0
	}
	return metadata.Snoozes
}

// Work performs an infrastructure job after transactional outbox commit.
func (s *Service) Work(ctx context.Context, args JobArgs) error {
	switch args.Operation {
	case "operation_deliver":
		return s.DeliverOperation(ctx, args.CommandID)
	case "export_drop":
		return s.DeliverExportDrop(ctx, args.CommandID)
	case "forget_backup":
		return s.ForgetBackup(ctx, args.CommandID)
	case opForgetTransferred:
		return s.forgetTransferred(ctx, args)
	case "delete_repository":
		return s.DeleteRepository(ctx, args.RepositoryID)
	case "gateway_refusals":
		return s.ImportGatewayRefusals(ctx, args.TargetID)
	case "gateway_sync":
		return s.SyncGateway(ctx, args.TargetID)
	case "measure_target":
		// A sibling job may have completed a target scan since this request
		// was queued. Respect the shortest D87 sampling interval; uploads
		// remain counted by the captured gateway watermarks in between.
		target, err := s.Target(ctx, nil, args.TargetID)
		if err != nil {
			return err
		}
		if measured := target.View.UsedMeasuredAt; measured != nil && !measured.After(s.Clock.Now()) && measured.Add(time.Minute).After(s.Clock.Now()) {
			var unmeasured bool
			if err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.repositories WHERE target_id=$1 AND used_measured_at IS NULL)`, args.TargetID).Scan(&unmeasured); err != nil {
				return err
			}
			if !unmeasured {
				// The scan transaction also queues durable gateway sync,
				// so a failed publication can retry without rescanning or
				// rewriting the whole gateway once per sibling request.
				return nil
			}
		}
		return s.measureTarget(ctx, args.TargetID)
	case "credential_rotate", "epoch_rotate":
		return s.rotateCredential(ctx, args.RepositoryID, args.Operation == "epoch_rotate")
	case "scan":
		return s.scanSnapshots(ctx, args.RepositoryID, args.RunID)
	case opScanOpenAttempt:
		return s.scanOpenAttempt(ctx, args)
	case "recovery":
		return s.runRecovery(ctx, args.RepositoryID)
	case "node_deliver":
		return s.DeliverManagement(ctx, args.CommandID)
	}
	r, err := s.Repository(ctx, nil, args.RepositoryID)
	if err != nil {
		return err
	}
	target, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return err
	}
	if target.View.Kind == "node_local" {
		if args.Operation == "suspicious_delete" {
			return s.nodeDeleteSuspicious(ctx, r, args.SuspiciousID, args.RunID)
		}
		return s.nodeWork(ctx, r, args.Operation, args.RunID)
	}
	if args.Operation == "measure" {
		// Old persisted repository-scoped jobs also join the target job;
		// upgrades must not replay the old quadratic queue.
		return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			return s.enqueue(ctx, tx, args)
		})
	}
	if s.Runner == nil {
		return unavailable()
	}
	repo, err := s.FullAccess(ctx, r)
	if err != nil {
		return err
	}
	defer repo.Close()
	lease, err := s.beginExclusive(ctx, r, args.Operation)
	if err != nil {
		return err
	}
	run, cancel := context.WithTimeout(ctx, ExclusiveDuration(args.Operation))
	defer cancel()
	// The shared runner owns its process group, kills on cancellation and waits
	// for process exit before returning. Only that return ends the local lease.
	if args.Operation != "unlock" && args.Operation != "init" {
		err = s.Runner.Unlock(run, repo)
	}
	var serverKey string
	if err == nil {
		switch args.Operation {
		case "init":
			if _, e := s.Runner.KeyList(run, repo); e != nil {
				err = s.Runner.Init(run, repo)
			}
			if err == nil {
				var keys []Key
				keys, err = s.Runner.KeyList(run, repo)
				for _, key := range keys {
					if key.Current {
						serverKey = key.ID
					}
				}
				if err == nil && serverKey == "" {
					err = unavailable()
				}
			}
		case "prune":
			err = s.guardedPrune(run, target, r, repo)
		case "unlock":
			err = s.Runner.Unlock(run, repo)
		case "check":
			err = s.Runner.Check(run, repo, "1/32")
		case "sample":
			var snapshot string
			err = s.Pool.QueryRow(run, `SELECT snapshot_id FROM backups.backups WHERE repository_id=$1 AND state='succeeded' AND deleted_at IS NULL ORDER BY id DESC LIMIT 1`, r.ID).Scan(&snapshot)
			if db.IsNoRows(err) {
				err = nil
			} else if err == nil {
				err = s.Runner.VerifySample(run, repo, snapshot)
			}
		case "suspicious_delete":
			err = s.deleteSuspicious(run, r, repo, args.SuspiciousID)
		default:
			err = errors.New("backups: unknown infrastructure operation")
		}
	}
	finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	finishErr := s.endExclusive(finishCtx, r.ID, lease, args.Operation, err == nil)
	if errors.Is(err, errPruneRefused) {
		// Settled: flagged and alerted; the next scheduled prune re-verifies.
		return finishErr
	}
	if err != nil {
		return errors.Join(unavailable(), finishErr)
	}
	if finishErr != nil {
		return finishErr
	}
	if args.Operation == "init" {
		if _, err := s.Pool.Exec(ctx, `UPDATE backups.repositories SET server_restic_key_id=$2 WHERE id=$1`, r.ID, serverKey); err != nil {
			return err
		}
		// Recovery is part of initialization when configured. A queued first
		// backup must never race the initial recovery-key publication.
		if err := s.runRecovery(ctx, r.ID); err != nil {
			return err
		}
		if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE backups.repositories SET state='ready' WHERE id=$1`, r.ID); err != nil {
				return err
			}
			if err := s.enqueue(ctx, tx, JobArgs{Operation: "recovery", RepositoryID: r.ID}); err != nil {
				return err
			}
			return s.enqueue(ctx, tx, JobArgs{Operation: "measure", RepositoryID: r.ID})
		}); err != nil {
			return err
		}
	}
	if args.Operation == "suspicious_delete" {
		return s.pruneAfterSuspicious(ctx, r.ID, args.SuspiciousID)
	}
	if args.Operation == "prune" || args.Operation == "check" || args.Operation == "sample" {
		if err := s.followUp(ctx, r.ID, "scan", s.ScanSnapshots(ctx, r.ID)); err != nil {
			return err
		}
		return s.followUp(ctx, r.ID, "measure", s.measureRepository(ctx, target, r))
	}
	return nil
}

// followUp takes the outcome of a step that follows a finished operation. When
// the next operation has the repository already, the step gets a job of its own,
// so that the finished operation does not run again.
func (s *Service) followUp(ctx context.Context, repo, step string, err error) error {
	var held *heldError
	if !errors.As(err, &held) {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return s.enqueue(ctx, tx, JobArgs{Operation: step, RepositoryID: repo})
	})
}

// beginExclusive takes the repository for work of the panel. The maintenance
// that nobody waits for lets an operation go first that has been admitted and
// has no lease yet.
func (s *Service) beginExclusive(ctx context.Context, r Repository, operation string, snapshots ...string) (string, error) {
	maintenance := operation == "check" || operation == "sample" || operation == "prune"
	var lease string
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		lease, err = s.AcquireLeaseTx(ctx, tx, Lease{RepositoryID: r.ID, NodeID: r.NodeID, Epoch: r.Epoch, Kind: "exclusive", AttemptID: ids.New(ids.Command), Duration: ExclusiveDuration(operation), CommandExpiresAt: s.Clock.Now(), SnapshotIDs: snapshots, YieldToAdmitted: maintenance})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE backups.repositories SET exclusive_op=$2 WHERE id=$1`, r.ID, lease)
		return err
	})
	if !maintenance {
		s.StopDigestBuild(ctx, err)
	}
	return lease, err
}

func (s *Service) endExclusive(ctx context.Context, repo, lease, op string, ok bool) error {
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repo).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, lease, s.Clock.Now()); err != nil {
			return err
		}
		return s.recordMaintenanceTx(ctx, tx, repo, op, ok, lease)
	})
	if err == nil {
		return nil
	}
	// The process has ended, so its lease must not hold the repository for the
	// hours it could have run, and a transfer refuses a repository that still
	// names the operation. Two statements, each a transaction with one row, so
	// neither can be part of a deadlock. Without the second one the next
	// admission of an operation clears the name.
	last, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	_, leaseErr := s.Pool.Exec(last, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, lease, s.Clock.Now())
	_, nameErr := s.Pool.Exec(last, `UPDATE backups.repositories SET exclusive_op=NULL WHERE id=$1 AND exclusive_op=$2`, repo, lease)
	return errors.Join(err, leaseErr, nameErr)
}

// SyncGateway serializes a target's complete rewrite without a database
// transaction spanning the network. The advisory lock is connection-scoped.
func (s *Service) SyncGateway(ctx context.Context, target string) error {
	if s.Gateway == nil {
		return unavailable()
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, target); err != nil {
		return err
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1,0))`, target)
	}()
	t, err := s.Target(ctx, nil, target)
	if err != nil {
		return err
	}
	// A node-local target has no gateway process or plan. Its credential is
	// never disclosed (nodeAccess), so rotation, re-enrollment, bound refresh
	// and deletion jobs must not publish a rest-server plan without a disk root.
	if t.View.Kind == openapi.NodeLocal {
		return nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,credential_password,credential_previous,bound_bytes,coalesce(used_bytes,0),uploaded_at_measure_start FROM backups.repositories WHERE target_id=$1 AND NOT delete_requested ORDER BY id`, target)
	if err != nil {
		return err
	}
	var credentials []Credential
	var ciphertexts [][]byte
	for rows.Next() {
		var c Credential
		var sealed, previous []byte
		if err := rows.Scan(&c.RepositoryID, &sealed, &previous, &c.Bound, &c.Used, &c.UploadedAtStart); err != nil {
			rows.Close()
			return err
		}
		c.Password, err = s.open("repository/"+c.RepositoryID+"/credential", sealed)
		if err != nil {
			rows.Close()
			return err
		}
		if previous != nil {
			c.Previous, err = s.open("repository/"+c.RepositoryID+"/credential", previous)
			if err != nil {
				rows.Close()
				return err
			}
		}
		credentials = append(credentials, c)
		ciphertexts = append(ciphertexts, sealed)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if err := s.Gateway.Sync(ctx, t, credentials); err != nil {
		return unavailable()
	}
	for i, c := range credentials {
		if _, err := s.Pool.Exec(ctx, `UPDATE backups.repositories SET credential_ready=true,credential_previous=NULL WHERE id=$1 AND credential_password=$2 AND used_measured_at IS NOT NULL`, c.RepositoryID, ciphertexts[i]); err != nil {
			return err
		}
	}
	var version int64
	if err := s.Pool.QueryRow(ctx, `SELECT gateway_config_version FROM backups.targets WHERE id=$1`, target).Scan(&version); err != nil {
		return err
	}
	if version != t.ConfigVersion {
		return river.JobSnooze(time.Second)
	}
	return nil
}

func (s *Service) rotateCredential(ctx context.Context, id string, reenroll bool) error {
	var target string
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if reenroll {
			var locked string
			if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, id).Scan(&locked); err != nil {
				return domainError(err)
			}
		}
		if !reenroll {
			if err := s.lockFreeTx(ctx, tx, id); err != nil {
				return err
			}
		}
		r, err := s.Repository(ctx, tx, id)
		if err != nil {
			return err
		}
		target = r.TargetID
		// A retry reuses the pending password and old-password proof.
		if len(r.Previous) > 0 {
			return nil
		}
		pass, err := password()
		if err != nil {
			return err
		}
		sealed, err := s.seal("repository/"+id+"/credential", pass)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE backups.repositories SET credential_previous=credential_password,credential_password=$2,credential_ready=false,credential_epoch=(SELECT enrollment_epoch FROM infra.nodes WHERE id=node_id) WHERE id=$1`, id, sealed)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE backups.targets SET gateway_config_version=gateway_config_version+1 WHERE id=$1`, target)
		return err
	})
	s.StopDigestBuild(ctx, err)
	if err != nil {
		return err
	}
	return s.SyncGateway(ctx, target)
}

func (s *Service) deleteSuspicious(ctx context.Context, r Repository, repo Repo, id int64) error {
	var kind string
	var object string
	err := s.Pool.QueryRow(ctx, `SELECT 'snapshot',snapshot_id FROM backups.suspicious_snapshots WHERE id=$1 AND repository_id=$2 AND decision='delete'
 UNION ALL SELECT 'path',path FROM backups.suspicious_paths WHERE id=$1 AND repository_id=$2 AND decision='delete'`, id, r.ID).Scan(&kind, &object)
	if err != nil {
		return domainError(err)
	}
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return err
	}
	if kind == "snapshot" {
		return s.forgetSnapshot(ctx, t, r, repo, object)
	}
	if s.Backend == nil {
		return unavailable()
	}
	return s.Backend.DeletePath(ctx, t, r, object)
}
