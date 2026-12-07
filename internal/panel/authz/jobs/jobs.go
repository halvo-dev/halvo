// Package jobs holds the River workers of the revocation log: delivery of
// RevokeSessions commands (the transactional outbox) and the periodic sweep
// that expires them, marks lost ones and prunes log rows after 7 days
// (SPEC-0003 § Behavior 6.2, revocation command state machine).
package jobs

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/authz"
)

// SweepInterval is how often the revocation sweep runs.
const SweepInterval = 10 * time.Second

// DeliverWorker delivers one revocation command and snoozes until the next
// resend check; it stops at expiry or once the command is accepted.
type DeliverWorker struct {
	river.WorkerDefaults[authz.DeliverRevocationArgs]
	Revoker *authz.Revoker
}

// Work implements river.Worker.
func (w *DeliverWorker) Work(ctx context.Context, job *river.Job[authz.DeliverRevocationArgs]) error {
	out, err := w.Revoker.Deliver(ctx, job.Args.CommandID)
	if err != nil {
		return err
	}
	return deliveryResult(out)
}

// deliveryResult translates the persisted command's delivery decision into
// River scheduling, with a floor that prevents a hot resend loop.
func deliveryResult(out authz.DeliveryOutcome) error {
	if out.Done {
		return nil
	}
	return river.JobSnooze(max(out.Retry, time.Second))
}

// SweepArgs is the periodic revocation sweep.
type SweepArgs struct{}

// Kind implements river.JobArgs.
func (SweepArgs) Kind() string { return "authz.sweep_revocations" }

// SweepWorker runs authz.Revoker.Sweep and Prune.
type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Revoker *authz.Revoker
}

// Work implements river.Worker.
func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	if err := w.Revoker.Sweep(ctx); err != nil {
		return err
	}
	return w.Revoker.Prune(ctx)
}

// Register adds the workers.
func Register(workers *river.Workers, r *authz.Revoker) {
	river.AddWorker(workers, &DeliverWorker{Revoker: r})
	river.AddWorker(workers, &SweepWorker{Revoker: r})
}

// Periodic returns the periodic jobs of the revocation log.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(SweepInterval), func() (river.JobArgs, *river.InsertOpts) {
			return SweepArgs{}, nil
		}, &river.PeriodicJobOpts{RunOnStart: true}),
	}
}
