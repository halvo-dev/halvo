package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// TASK-0228 (PANEL-04): a callback that panics after taking a row lock
// must not leave its transaction open. The helper rolls back, releases the
// pool connection and lets the panic propagate, also when the caller's
// context is already canceled.
func TestTxHelpersRollBackOnPanic(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	if _, err := pool.Exec(ctx, `CREATE TABLE tx_panic (id int PRIMARY KEY, v int NOT NULL); INSERT INTO tx_panic VALUES (1, 0)`); err != nil {
		t.Fatal(err)
	}
	type helper func(context.Context, *pgxpool.Pool, func(pgx.Tx) error) error
	for _, tc := range []struct {
		name  string
		run   helper
		write bool
	}{
		{"InTx", db.InTx, true},
		{"InSnapshotTx", db.InSnapshotTx, true},
		{"InReadSnapshot", db.InReadSnapshot, false},
	} {
		for _, cancelFirst := range []bool{false, true} {
			name := tc.name
			if cancelFirst {
				name += "/canceled"
			}
			t.Run(name, func(t *testing.T) {
				callCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				sentinel := errors.New("callback panic")
				var leaked pgx.Tx
				recovered := func() (p any) {
					defer func() { p = recover() }()
					_ = tc.run(callCtx, pool, func(tx pgx.Tx) error {
						leaked = tx
						stmt := `SELECT v FROM tx_panic WHERE id = 1`
						if tc.write {
							stmt = `UPDATE tx_panic SET v = v + 1 WHERE id = 1 RETURNING v`
						}
						var v int
						if err := tx.QueryRow(callCtx, stmt).Scan(&v); err != nil {
							t.Errorf("callback statement: %v", err)
						}
						if cancelFirst {
							cancel()
						}
						panic(sentinel)
					})
					return nil
				}()
				if err, ok := recovered.(error); !ok || !errors.Is(err, sentinel) {
					t.Fatalf("recovered %v, want the callback's panic", recovered)
				}
				if n := pool.Stat().AcquiredConns(); n != 0 {
					// Release the leaked transaction so the pool can close.
					_ = leaked.Rollback(context.Background())
					t.Fatalf("%d pool connections still acquired after the panic", n)
				}
				var open int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%'`).Scan(&open); err != nil {
					t.Fatal(err)
				}
				if open != 0 {
					t.Fatalf("%d transactions left idle in transaction", open)
				}
				// The row lock is free and the panicked write was rolled back.
				var v int
				err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
					return tx.QueryRow(ctx, `SELECT v FROM tx_panic WHERE id = 1 FOR UPDATE NOWAIT`).Scan(&v)
				})
				if err != nil {
					t.Fatalf("row still locked: %v", err)
				}
				if v != 0 {
					t.Fatalf("v = %d: the panicked transaction committed", v)
				}
			})
		}
	}
}

// A committed transaction still reports no rollback error, and a callback
// error still rolls back and is returned.
func TestTxHelpersCommitAndError(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	if _, err := pool.Exec(ctx, `CREATE TABLE tx_ok (id int PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO tx_ok VALUES (1)`)
		return err
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	failed := errors.New("callback failed")
	if err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tx_ok VALUES (2)`); err != nil {
			return err
		}
		return failed
	}); !errors.Is(err, failed) {
		t.Fatalf("callback error: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tx_ok`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d (%v), want only the committed one", n, err)
	}
	if n := pool.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d pool connections still acquired", n)
	}
}
