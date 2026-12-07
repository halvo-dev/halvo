package nodesettings

import (
	"context"

	"github.com/riverqueue/river"
)

const Queue = "node_settings"

type SyncArgs struct{}

func (SyncArgs) Kind() string { return "infra.sync_node_settings" }

type RefreshArgs struct{}

func (RefreshArgs) Kind() string { return "infra.refresh_node_protection" }

// RefreshWorker is the sole periodic discovery path. Both jobs use the
// single-worker queue, but a failed refresh never blocks stored-view delivery.
type RefreshWorker struct {
	river.WorkerDefaults[RefreshArgs]
	Service *Service
}

func (w *RefreshWorker) Work(ctx context.Context, _ *river.Job[RefreshArgs]) error {
	if err := w.Service.RefreshProtection(ctx); err != nil && w.Service.Logger != nil {
		w.Service.Logger.WarnContext(ctx, "Node settings protection refresh will retry")
	}
	return nil
}

type Worker struct {
	river.WorkerDefaults[SyncArgs]
	Service *Service
}

func (w *Worker) Work(ctx context.Context, _ *river.Job[SyncArgs]) error {
	if err := w.Service.Sync(ctx); err != nil {
		// Retries belong to the persistent node outbox. Leaving failed sweep
		// jobs snoozing alongside periodic jobs would accumulate duplicates.
		if w.Service.Logger != nil {
			w.Service.Logger.WarnContext(ctx, "Node settings delivery sweep will retry")
		}
	}
	return nil
}
func Register(workers *river.Workers, service *Service) {
	river.AddWorker(workers, &Worker{Service: service})
	river.AddWorker(workers, &RefreshWorker{Service: service})
}
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(RetryInterval), func() (river.JobArgs, *river.InsertOpts) { return RefreshArgs{}, &river.InsertOpts{Queue: Queue} }, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(RetryInterval), func() (river.JobArgs, *river.InsertOpts) { return SyncArgs{}, &river.InsertOpts{Queue: Queue} }, &river.PeriodicJobOpts{RunOnStart: true}),
	}
}
