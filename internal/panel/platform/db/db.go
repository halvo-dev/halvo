// Package db holds the panel's PostgreSQL pool and transaction helper
// (pgx v5, 01 §4).
package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/shared/secret"
)

// DBTX is what the sqlc store packages need; *pgxpool.Pool and pgx.Tx both
// implement it.
type DBTX interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Open connects a pool to the database URL. The URL may hold a password, so
// it is a secret.Secret (S-13) and never part of an error message.
// The pool allows 36 connections unless pool_max_conns explicitly overrides
// the panel's worker, HTTP/NodeLink and coordination budget below.
func Open(ctx context.Context, url secret.Secret) (*pgxpool.Pool, error) {
	cfg, err := poolConfig(url)
	if err != nil {
		return nil, errors.New("db: invalid database URL")
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	return pool, nil
}

// RiverWorkers is the default queue's worker count of `halvo serve`.
const RiverWorkers = 20

// RiverWorkerBudget is the total River worker count of `halvo serve`: the
// default queue plus one worker each for the node-settings and webhook queues
// and four for the revocation queue. The app package's queue test fails when
// its queues stop matching it.
const RiverWorkerBudget = RiverWorkers + 1 + 1 + 4

// defaultMaxConns budgets one connection per River worker, six for
// HTTP/NodeLink and four for River coordination and headroom.
// PostgreSQL connections are created on demand, not eagerly.
const defaultMaxConns int32 = RiverWorkerBudget + 6 + 4

func poolConfig(url secret.Secret) (*pgxpool.Config, error) {
	// Inspect with pgx before pgxpool consumes its pool_* parameters. This
	// preserves URL and keyword/value overrides, even one equal to pgx's
	// CPU-dependent default, without parsing or re-encoding credentials.
	conn, err := pgx.ParseConfig(url.Reveal())
	if err != nil {
		return nil, err
	}
	_, overridden := conn.RuntimeParams["pool_max_conns"]
	cfg, err := pgxpool.ParseConfig(url.Reveal())
	if err != nil {
		return nil, err
	}
	if !overridden {
		cfg.MaxConns = defaultMaxConns
	}
	return cfg, nil
}

// InTx runs fn in a read-committed transaction and commits it if fn returns
// nil. Never call the network (NodeLink, daemon) inside fn (AGENTS.md §6).
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return runTx(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

// InReadSnapshot runs fn in a read-only REPEATABLE READ transaction: every
// statement of fn sees the same snapshot (SPEC-0003 D42 catch-up). fn must
// not write.
func InReadSnapshot(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return runTx(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

// InSnapshotTx runs fn in a REPEATABLE READ read-write transaction, so fn
// may take row locks (an epoch fence) and still read one snapshot. A
// serialization failure (a locked row changed after the snapshot began) is
// retried up to snapshotAttempts times; fn must be safe to run again.
func InSnapshotTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	var err error
	for range snapshotAttempts {
		err = runTx(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, fn)
		if !IsSerializationFailure(err) {
			return err
		}
	}
	return err
}

const snapshotAttempts = 3

// RollbackTimeout bounds the rollback of a transaction whose callback
// failed or panicked; it does not inherit the caller's cancellation.
const RollbackTimeout = 5 * time.Second

// runTx is the one transaction lifecycle of the helpers above: the deferred
// rollback runs on every exit, a callback panic included (TASK-0228,
// PANEL-04), so the connection returns to the pool and no lock outlives
// the call; after a commit it is a no-op (pgx.ErrTxClosed). A panic
// propagates unchanged after the rollback.
func runTx(ctx context.Context, pool *pgxpool.Pool, opts pgx.TxOptions, fn func(pgx.Tx) error) (err error) {
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("db: begin: %w", err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RollbackTimeout)
		defer cancel()
		if rerr := ignoreClosed(tx.Rollback(rctx)); err != nil {
			err = errors.Join(err, rerr)
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: commit: %w", err)
	}
	return nil
}

// IsSerializationFailure reports whether err is a serialization failure.
func IsSerializationFailure(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40001"
}

func ignoreClosed(err error) error {
	if errors.Is(err, pgx.ErrTxClosed) {
		return nil
	}
	return err
}

// IsNoRows reports whether err is pgx.ErrNoRows.
func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// IsUniqueViolation reports whether err is a unique constraint violation.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
