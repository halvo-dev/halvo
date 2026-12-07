package updates

import (
	"context"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// CheckArgs is the channel index check job (D9: daily and on demand).
type CheckArgs struct{}

// Kind implements river.JobArgs.
func (CheckArgs) Kind() string { return "updates.check" }

// InsertOpts keeps one pending check at a time.
func (CheckArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending,
		rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled}}}
}

// DispatchArgs sends waiting node runs and expires stale ones (D15).
type DispatchArgs struct{}

// Kind implements river.JobArgs.
func (DispatchArgs) Kind() string { return "updates.dispatch" }

type checkWorker struct {
	river.WorkerDefaults[CheckArgs]
	s *Service
}

func (w *checkWorker) Work(ctx context.Context, _ *river.Job[CheckArgs]) error { return w.s.Check(ctx) }

type dispatchWorker struct {
	river.WorkerDefaults[DispatchArgs]
	s *Service
}

func (w *dispatchWorker) Work(ctx context.Context, _ *river.Job[DispatchArgs]) error {
	w.s.ImportState(ctx)
	return w.s.Dispatch(ctx)
}

// Register adds the update workers.
func Register(workers *river.Workers, s *Service) {
	river.AddWorker(workers, &checkWorker{s: s})
	river.AddWorker(workers, &dispatchWorker{s: s})
}

// Periodic are the daily index check (also at start when checkOnStart:
// serve, not the test panels) and the minutely dispatch.
func Periodic(checkOnStart bool) []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour), func() (river.JobArgs, *river.InsertOpts) { return CheckArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: checkOnStart}),
		river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) { return DispatchArgs{}, nil }, nil),
	}
}
