package webhooks

import (
	"context"
	"fmt"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/db"
)

// PruneDeliveries deletes the deliveries created before cutoff
// (webhooks.retention_days, D8, D23); an in-flight delivery (sending, under
// a lease) is left to its job. Rows are taken in ID order and locked rows
// skipped, so pruning never waits on (or deadlocks with) a delivery or
// webhook transaction (D52).
func PruneDeliveries(ctx context.Context, q db.DBTX, cutoff time.Time) (int64, error) {
	for {
		tag, err := q.Exec(ctx, `DELETE FROM webhooks.redelivery_calls WHERE (caller_id, key) IN (
			SELECT caller_id, key FROM webhooks.redelivery_calls WHERE created_at < $1 ORDER BY caller_id, key LIMIT $2 FOR UPDATE SKIP LOCKED)`, cutoff, PruneBatch)
		if err != nil {
			return 0, fmt.Errorf("webhooks: prune redelivery calls: %w", err)
		}
		if tag.RowsAffected() < PruneBatch {
			break
		}
	}
	var total int64
	for {
		// Bounded statements keep each transaction and its WAL small (F11).
		tag, err := q.Exec(ctx, `DELETE FROM webhooks.deliveries WHERE id IN (
			SELECT id FROM webhooks.deliveries WHERE created_at < $1 AND state <> 'sending' ORDER BY id LIMIT $2 FOR UPDATE SKIP LOCKED)`, cutoff, PruneBatch)
		if err != nil {
			return total, fmt.Errorf("webhooks: prune deliveries: %w", err)
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < PruneBatch {
			return total, nil
		}
	}
}

// PruneBatch bounds one prune statement.
const PruneBatch = 1000
