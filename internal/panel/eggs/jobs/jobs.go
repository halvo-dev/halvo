// Package jobs holds the eggs module's River workers: the periodic prune of
// expired import previews (D26: TTL 1 h), the daily update check of eggs with
// a source URL (TASK-0570) and the import of the bundled eggs (TASK-0573).
package jobs

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/defaults"
)

// PruneInterval is how often expired previews are deleted.
const PruneInterval = 5 * time.Minute

// PruneArgs is the periodic preview prune.
type PruneArgs struct{}

// Kind implements river.JobArgs.
func (PruneArgs) Kind() string { return "eggs.prune_previews" }

// PruneWorker runs eggs.Service.Prune.
type PruneWorker struct {
	river.WorkerDefaults[PruneArgs]
	Service *eggs.Service
}

// Work implements river.Worker.
func (w *PruneWorker) Work(ctx context.Context, _ *river.Job[PruneArgs]) error {
	return w.Service.Prune(ctx)
}

// CheckUpdatesTimeout bounds one run of the update check: every source of a
// batch may use its whole fetch timeout.
const CheckUpdatesTimeout = eggs.UpdateCheckBatch*eggs.FetchTimeout + time.Minute

// CheckUpdatesArgs is the periodic update check.
type CheckUpdatesArgs struct{}

// Kind implements river.JobArgs.
func (CheckUpdatesArgs) Kind() string { return "eggs.check_updates" }

// CheckUpdatesWorker runs eggs.Service.CheckUpdates.
type CheckUpdatesWorker struct {
	river.WorkerDefaults[CheckUpdatesArgs]
	Service *eggs.Service
}

// Timeout implements river.Worker.
func (w *CheckUpdatesWorker) Timeout(*river.Job[CheckUpdatesArgs]) time.Duration {
	return CheckUpdatesTimeout
}

// Work implements river.Worker.
func (w *CheckUpdatesWorker) Work(ctx context.Context, _ *river.Job[CheckUpdatesArgs]) error {
	return w.Service.CheckUpdates(ctx)
}

// SeedInterval is how soon a bundled egg that could not be imported is tried
// again. Without one the job is a single read.
const SeedInterval = time.Hour

// SeedArgs is the import of the bundled eggs.
type SeedArgs struct{}

// Kind implements river.JobArgs.
func (SeedArgs) Kind() string { return "eggs.seed_bundled" }

// SeedWorker runs eggs.Service.SeedBundled.
type SeedWorker struct {
	river.WorkerDefaults[SeedArgs]
	Service *eggs.Service
}

// Work implements river.Worker.
func (w *SeedWorker) Work(ctx context.Context, _ *river.Job[SeedArgs]) error {
	list, err := defaults.Upstream()
	if err != nil {
		return err
	}
	return w.Service.SeedBundled(ctx, list)
}

// Register adds the workers.
func Register(workers *river.Workers, svc *eggs.Service) {
	river.AddWorker(workers, &PruneWorker{Service: svc})
	river.AddWorker(workers, &CheckUpdatesWorker{Service: svc})
	river.AddWorker(workers, &SeedWorker{Service: svc})
}

// Periodic returns the periodic jobs of the module.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(PruneInterval), func() (river.JobArgs, *river.InsertOpts) {
			return PruneArgs{}, nil
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(eggs.UpdateCheckInterval), func() (river.JobArgs, *river.InsertOpts) {
			return CheckUpdatesArgs{}, &river.InsertOpts{MaxAttempts: 1} // the next run takes what is still due
		}, nil),
		river.NewPeriodicJob(river.PeriodicInterval(SeedInterval), func() (river.JobArgs, *river.InsertOpts) {
			return SeedArgs{}, &river.InsertOpts{MaxAttempts: 1} // the next run takes what is still missing
		}, &river.PeriodicJobOpts{RunOnStart: true}),
	}
}
