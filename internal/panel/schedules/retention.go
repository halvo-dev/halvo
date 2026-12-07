package schedules

import (
	"context"
	"fmt"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/db"
)

// RunRetention is how long finished schedule runs are kept (SPEC-0008 D8,
// § Limits: schedule runs 30 days); the activity retention job prunes them.
const RunRetention = 30 * 24 * time.Hour

// PruneRuns deletes the finished runs (and their steps) that finished
// before cutoff; open runs are never pruned.
func PruneRuns(ctx context.Context, q db.DBTX, cutoff time.Time) (int64, error) {
	tag, err := q.Exec(ctx, `DELETE FROM schedules.runs WHERE finished_at IS NOT NULL AND finished_at < $1
		AND state NOT IN ('queued','waiting','running')`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("schedules: prune runs: %w", err)
	}
	return tag.RowsAffected(), nil
}
