package health

import (
	"context"

	"github.com/riverqueue/river"
)

// RefreshArgs is the periodic refresh of D10 (every 5 minutes).
type RefreshArgs struct{}

// Kind implements river.JobArgs.
func (RefreshArgs) Kind() string { return "health.refresh" }

type refreshWorker struct {
	river.WorkerDefaults[RefreshArgs]
	svc *Service
}

func (w *refreshWorker) Work(ctx context.Context, _ *river.Job[RefreshArgs]) error {
	_, err := w.svc.Refresh(ctx)
	return err
}

// Register installs the refresh worker.
func Register(w *river.Workers, s *Service) { river.AddWorker(w, &refreshWorker{svc: s}) }

// Periodic refreshes every RefreshEvery, once across panel instances per
// period, and once at start.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(RefreshEvery), func() (river.JobArgs, *river.InsertOpts) {
		return RefreshArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByPeriod: RefreshEvery}}
	}, &river.PeriodicJobOpts{RunOnStart: true})}
}
