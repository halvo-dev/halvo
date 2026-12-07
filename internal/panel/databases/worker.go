package databases

import (
	"context"
	"errors"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// OperationArgs contains only a durable ID, never SQL or a password.
type OperationArgs struct {
	OperationID string `json:"operation_id"`
}

func (OperationArgs) Kind() string { return "databases.operation" }

// InsertOpts deduplicates only active workers, so discarded/completed jobs
// cannot strand an operation that still needs durable reconciliation.
func (OperationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled}}}
}

type sweepArgs struct{}

func (sweepArgs) Kind() string { return "databases.sweep" }

type operationWorker struct {
	river.WorkerDefaults[OperationArgs]
	service *Service
}

func (w *operationWorker) Timeout(*river.Job[OperationArgs]) time.Duration { return 5 * time.Minute }
func (w *operationWorker) Work(ctx context.Context, j *river.Job[OperationArgs]) error {
	wait, err := w.service.Advance(ctx, j.Args.OperationID)
	if err != nil {
		return err
	}
	if wait > 0 {
		return river.JobSnooze(wait)
	}
	return nil
}

type sweepWorker struct {
	river.WorkerDefaults[sweepArgs]
	service *Service
}

func (w *sweepWorker) Work(ctx context.Context, _ *river.Job[sweepArgs]) error {
	return w.service.Sweep(ctx)
}

// Sweep recovers even operations whose original River job exhausted retries.
// It enqueues independent unique jobs, never external SQL in the sweep budget.
func (s *Service) Sweep(ctx context.Context) error {
	adoptErr := s.adoptDetached(ctx)
	rows, err := s.Pool.Query(ctx, `SELECT o.id FROM databases.operations o WHERE o.state IN ('pending','running','unknown') AND (o.next_attempt_at IS NULL OR o.next_attempt_at<=$1) AND NOT EXISTS(SELECT 1 FROM river_job j WHERE j.kind='databases.operation' AND j.args->>'operation_id'=o.id AND j.state IN ('available','pending','running','retryable','scheduled')) ORDER BY o.created_at,o.id LIMIT 100`, s.now())
	if err != nil {
		return errors.Join(adoptErr, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return errors.Join(adoptErr, err)
	}
	failures := []error{adoptErr}
	for _, id := range ids {
		if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return s.Inserter.InsertTx(ctx, tx, OperationArgs{OperationID: id}, nil) }); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Register installs the external database workers in the panel's outbox.
func Register(w *river.Workers, s *Service) {
	river.AddWorker(w, &operationWorker{service: s})
	river.AddWorker(w, &sweepWorker{service: s})
}

// Periodic provides a persistent-operation recovery sweep, including orphans.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
		return sweepArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByPeriod: time.Minute}}
	}, &river.PeriodicJobOpts{RunOnStart: true})}
}
