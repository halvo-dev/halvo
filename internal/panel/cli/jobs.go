package cli

import (
	"context"
	"time"
)

type jobStopper interface {
	Stop(context.Context) error
	StopAndCancel(context.Context) error
}

func stopJobs(ctx context.Context, jobs jobStopper, grace, cancelGrace time.Duration) error {
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	if err := jobs.Stop(stop); err == nil {
		return nil
	}
	// Stop's deadline does not cancel job contexts. Give workers a separate
	// bounded interval to release leases and persist River's retry state.
	drain, stopDrain := context.WithTimeout(context.WithoutCancel(ctx), cancelGrace)
	defer stopDrain()
	return jobs.StopAndCancel(drain)
}
