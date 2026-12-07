package schedules

import (
	"context"
	"time"

	"github.com/riverqueue/river"
)

// RunArgs carries only the durable execution identity.
type RunArgs struct {
	RunID    string `json:"run_id"`
	Sequence int    `json:"sequence"`
}

// Kind implements river.JobArgs.
func (RunArgs) Kind() string { return "schedules.run" }

// DispatchArgs is the periodic due-schedule scan.
type DispatchArgs struct{}

// Kind implements river.JobArgs.
func (DispatchArgs) Kind() string { return "schedules.dispatch" }

type runWorker struct {
	river.WorkerDefaults[RunArgs]
	service *Service
}

// NextRetry keeps infrastructure retries within the absolute execution bounds
// instead of allowing exponential backoff to strand a run past its deadline.
func (w *runWorker) NextRetry(*river.Job[RunArgs]) time.Time {
	return w.service.Clock.Now().Add(5 * time.Second)
}

func (w *runWorker) Work(ctx context.Context, j *river.Job[RunArgs]) error {
	wait, err := w.service.Advance(ctx, j.Args.RunID)
	if err != nil {
		return err
	}
	if wait > 0 {
		return river.JobSnooze(wait)
	}
	return nil
}

type dispatchWorker struct {
	river.WorkerDefaults[DispatchArgs]
	service *Service
}

func (w *dispatchWorker) Work(ctx context.Context, _ *river.Job[DispatchArgs]) error {
	return w.service.Dispatch(ctx)
}

// Register installs the schedule state machines.
func Register(w *river.Workers, s *Service) {
	river.AddWorker(w, &runWorker{service: s})
	river.AddWorker(w, &dispatchWorker{service: s})
}

// Periodic dispatch is unique across panel instances; database reservations
// still enforce exclusivity independently of periodic scheduler leadership.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(15*time.Second), func() (river.JobArgs, *river.InsertOpts) {
		return DispatchArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByPeriod: 15 * time.Second}}
	}, &river.PeriodicJobOpts{RunOnStart: true})}
}
