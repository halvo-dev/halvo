package app

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/authz"
)

// Jobs is the background work of a running panel: the River client and the
// direct delivery of revocations, which start and stop together.
type Jobs struct {
	river  *river.Client[pgx.Tx]
	direct *authz.DirectDelivery

	cancel context.CancelFunc
	done   chan struct{}
}

// Start starts both. The direct delivery connects on its own and never keeps
// the panel from starting.
func (j *Jobs) Start(ctx context.Context) error {
	if err := j.river.Start(ctx); err != nil {
		return err
	}
	run, cancel := context.WithCancel(ctx)
	j.cancel, j.done = cancel, make(chan struct{})
	go func() {
		defer close(j.done)
		j.direct.Run(run)
	}()
	return nil
}

// Stop ends the direct delivery and waits for running jobs until ctx ends.
func (j *Jobs) Stop(ctx context.Context) error { return j.stop(ctx, j.river.Stop) }

// StopAndCancel is Stop that cancels running jobs.
func (j *Jobs) StopAndCancel(ctx context.Context) error { return j.stop(ctx, j.river.StopAndCancel) }

func (j *Jobs) stop(ctx context.Context, stopRiver func(context.Context) error) error {
	if j.cancel == nil {
		return stopRiver(ctx)
	}
	j.cancel()
	err := stopRiver(ctx)
	select {
	case <-j.done:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
}
