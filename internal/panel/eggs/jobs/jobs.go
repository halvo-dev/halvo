// Package jobs holds the eggs module's River workers: the periodic prune of
// expired import previews (D26: TTL 1 h).
package jobs

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/eggs"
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

// Register adds the workers.
func Register(workers *river.Workers, svc *eggs.Service) {
	river.AddWorker(workers, &PruneWorker{Service: svc})
}

// Periodic returns the periodic jobs of the module.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(PruneInterval), func() (river.JobArgs, *river.InsertOpts) {
			return PruneArgs{}, nil
		}, &river.PeriodicJobOpts{RunOnStart: true}),
	}
}
