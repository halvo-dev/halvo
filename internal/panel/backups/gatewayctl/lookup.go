package gatewayctl

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PoolLookup reads a target's kind and root from backups.targets.
func PoolLookup(pool *pgxpool.Pool) func(ctx context.Context, targetID string) (Target, error) {
	return func(ctx context.Context, targetID string) (Target, error) {
		var t Target
		var root *string
		err := pool.QueryRow(ctx, `SELECT kind, root FROM backups.targets WHERE id = $1`, targetID).Scan(&t.Kind, &root)
		if errors.Is(err, pgx.ErrNoRows) {
			return Target{}, ErrUnknownTarget
		}
		if err != nil {
			return Target{}, fmt.Errorf("gatewayctl: target lookup: %w", err)
		}
		if root != nil {
			t.Root = *root
		}
		if t.Kind != KindDisk {
			return t, nil
		}
		rows, err := pool.Query(ctx, `SELECT root FROM backups.targets WHERE kind = 'gateway_disk' AND id <> $1 AND root IS NOT NULL`, targetID)
		if err != nil {
			return Target{}, fmt.Errorf("gatewayctl: target lookup: %w", err)
		}
		others, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return Target{}, fmt.Errorf("gatewayctl: target lookup: %w", err)
		}
		t.OtherRoots = others
		return t, nil
	}
}
