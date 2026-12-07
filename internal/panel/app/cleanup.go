package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/platform/clock"
)

// Cleanup job names of `halvo maintenance cleanup` (SPEC-0014 D24; the
// jobs property of admin:maintenance.cleanup).
const (
	CleanupJobPlatform   = "platform.maintenance"
	CleanupJobPartitions = "activity.partitions"
)

// CleanupResult is what one on-demand cleanup did.
type CleanupResult struct {
	// Jobs are the jobs that finished, in run order.
	Jobs []string
	// DeletedRows counts the rows of the retention pruners.
	DeletedRows int64
	// DroppedPartitions counts the expired activity partitions.
	DroppedPartitions int
}

// Cleanup runs the panel's periodic prune jobs once, on demand (SPEC-0014
// D24, P-BASE-09): the platform maintenance (expired sessions, counters,
// node assertion records), the activity partitions (ahead and expired)
// and every retention pruner (schedule runs, webhook deliveries, mail
// outbox, notifications). Every job runs; the errors are joined and the
// result lists the jobs that finished.
func (a *App) Cleanup(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock) (CleanupResult, error) {
	var res CleanupResult
	var errs []error
	if err := a.Prune(ctx, pool, clk); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", CleanupJobPlatform, err))
	} else {
		res.Jobs = append(res.Jobs, CleanupJobPlatform)
	}
	_, err := a.ActivityMaintenance.EnsurePartitions(ctx)
	if err == nil {
		res.DroppedPartitions, err = a.ActivityMaintenance.DropExpired(ctx)
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", CleanupJobPartitions, err))
	} else {
		res.Jobs = append(res.Jobs, CleanupJobPartitions)
	}
	now := clk.Now()
	for _, p := range a.ActivityMaintenance.Pruners {
		n, err := p.Prune(ctx, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Name, err))
			continue
		}
		res.Jobs = append(res.Jobs, p.Name)
		res.DeletedRows += n
	}
	return res, errors.Join(errs...)
}
