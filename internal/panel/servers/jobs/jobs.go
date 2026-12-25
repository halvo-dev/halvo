// Package jobs holds the servers module's River workers: command delivery
// (the transactional outbox, D2) and the periodic command sweep (expiry and
// command_lost, D18, D25).
package jobs

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/servers"
)

// SweepInterval is how often the command sweep runs.
const SweepInterval = 10 * time.Second

// DeliverWorker delivers one command and snoozes until the next resend
// check; it stops at expiry or once the command is accepted.
type DeliverWorker struct {
	river.WorkerDefaults[servers.DeliverCommandArgs]
	Service *servers.Service
}

// Work implements river.Worker.
func (w *DeliverWorker) Work(ctx context.Context, job *river.Job[servers.DeliverCommandArgs]) error {
	out, err := w.Service.Deliver(ctx, job.Args.CommandID)
	if err != nil {
		return err
	}
	if out.Done {
		return nil
	}
	return river.JobSnooze(max(out.Retry, time.Second))
}

// SweepArgs is the periodic command sweep.
type SweepArgs struct{}

// Kind implements river.JobArgs.
func (SweepArgs) Kind() string { return "servers.sweep_commands" }

// SweepWorker runs servers.Service.Sweep.
type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Service *servers.Service
}

// Work implements river.Worker.
func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	return w.Service.Sweep(ctx)
}

// TransferWorker advances one transfer (SPEC-0011, servers.Service.Advance).
type TransferWorker struct {
	river.WorkerDefaults[servers.TransferAdvanceArgs]
	Service *servers.Service
}

// Work implements river.Worker.
func (w *TransferWorker) Work(ctx context.Context, job *river.Job[servers.TransferAdvanceArgs]) error {
	return w.Service.Advance(ctx, job.Args.TransferID)
}

// CompletionStartWorker queues the start after provisioning has completed.
type CompletionStartWorker struct {
	river.WorkerDefaults[servers.CompletionStartArgs]
	Service *servers.Service
}

func (w *CompletionStartWorker) Work(ctx context.Context, job *river.Job[servers.CompletionStartArgs]) error {
	return w.Service.StartOnCompletion(ctx, job.Args)
}

// Register adds the workers.
func Register(workers *river.Workers, svc *servers.Service) {
	river.AddWorker(workers, &DeliverWorker{Service: svc})
	river.AddWorker(workers, &SweepWorker{Service: svc})
	river.AddWorker(workers, &TransferWorker{Service: svc})
	river.AddWorker(workers, &CompletionStartWorker{Service: svc})
}

// Periodic returns the periodic jobs of the module.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(SweepInterval), func() (river.JobArgs, *river.InsertOpts) {
			return SweepArgs{}, nil
		}, &river.PeriodicJobOpts{RunOnStart: true}),
	}
}
