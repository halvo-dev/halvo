package telemetry

import (
	"context"
	"time"

	"github.com/riverqueue/river"
)

// SendEvery is how often the panel looks whether the minute of the day has come.
const SendEvery = time.Minute

// SendArgs is the periodic look. It connects nowhere unless a payload is due.
type SendArgs struct{}

// Kind implements river.JobArgs.
func (SendArgs) Kind() string { return "telemetry.send" }

type sendWorker struct {
	river.WorkerDefaults[SendArgs]
	svc *Service
}

func (w *sendWorker) Work(ctx context.Context, _ *river.Job[SendArgs]) error {
	return w.svc.Send(ctx)
}

// Register installs the worker.
func Register(w *river.Workers, s *Service) { river.AddWorker(w, &sendWorker{svc: s}) }

// Periodic looks every SendEvery, once across panel instances per period. A
// failed look is not repeated: the next one comes in a minute.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(SendEvery), func() (river.JobArgs, *river.InsertOpts) {
		return SendArgs{}, &river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByPeriod: SendEvery}}
	}, nil)}
}
