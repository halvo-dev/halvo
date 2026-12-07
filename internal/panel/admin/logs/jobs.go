package logs

import (
	"context"
	"time"

	"github.com/riverqueue/river"
)

// PruneEvery is the interval of the retention job (D12).
const PruneEvery = time.Hour

// PruneArgs deletes the log days older than logs.retention_days.
type PruneArgs struct{}

// Kind implements river.JobArgs.
func (PruneArgs) Kind() string { return "logs.prune" }

type pruneWorker struct {
	river.WorkerDefaults[PruneArgs]
	files     *Files
	retention func(context.Context) (int, error)
}

func (w *pruneWorker) Work(ctx context.Context, _ *river.Job[PruneArgs]) error {
	days, err := w.retention(ctx)
	if err != nil {
		return err
	}
	_, err = w.files.Prune(days)
	return err
}

// Register installs the retention worker; retention reads
// logs.retention_days.
func Register(w *river.Workers, f *Files, retention func(context.Context) (int, error)) {
	river.AddWorker(w, &pruneWorker{files: f, retention: retention})
}

// Periodic prunes every PruneEvery and once at start.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(PruneEvery), func() (river.JobArgs, *river.InsertOpts) {
		return PruneArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByPeriod: PruneEvery}}
	}, &river.PeriodicJobOpts{RunOnStart: true})}
}
