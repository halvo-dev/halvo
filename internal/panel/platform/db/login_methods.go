package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// LockLoginMethods is the instance-wide D70/D58 invariant lock ("halvoroo").
// Login-method removals, public-origin publication and enrollment acquire it
// before any node, user or settings row. Enrollment may introduce a previously
// invisible node; locking only the transition's visible rows cannot fence it.
func LockLoginMethods(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(0x68616c766f726f6f)); err != nil {
		return fmt.Errorf("db: login-method lock: %w", err)
	}
	return nil
}
