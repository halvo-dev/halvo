package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// PruneClientData clears the client data outside the activity log that
// is older than cutoff (TASK-0148 FT-P2): the IP and user agent of
// sessions created before it and the last-use IP of API keys last used
// before it. The activity retention job calls it with
// activity.Cutoff(now, activity.retention_days). It returns the number of
// rows changed.
func PruneClientData(ctx context.Context, dbtx db.DBTX, cutoff time.Time) (int64, error) {
	q := store.New(dbtx)
	sessions, err := q.PruneSessionClientData(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("auth: prune session client data: %w", err)
	}
	keys, err := q.PruneApiKeyLastUsedIP(ctx, cutoff)
	if err != nil {
		return sessions, fmt.Errorf("auth: prune api key last-use ip: %w", err)
	}
	return sessions + keys, nil
}
