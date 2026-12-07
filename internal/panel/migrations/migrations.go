// Package migrations holds the panel's goose migrations (one sequence for
// every module schema, expand/contract, 01 §4) and applies them together
// with River's own migrations.
package migrations

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

//go:embed *.sql
var files embed.FS

// FS returns the embedded migration files (also the sqlc schema source).
func FS() fs.FS { return files }

// lockID is the advisory lock that serializes concurrent `halvo migrate`
// runs (goose and River each migrate idempotently, but not concurrently).
const lockID int64 = 0x68616c766f6d6967 // "halvomig"

// Apply runs the goose migrations and then River's migrations, under one
// session-level advisory lock.
func Apply(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) (err error) {
	if logger == nil {
		logger = slog.Default()
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("migrations: acquire connection: %w", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockID); err != nil {
		return fmt.Errorf("migrations: advisory lock: %w", err)
	}
	defer func() {
		// Use a fresh context: the caller's may be canceled already.
		if _, uerr := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", lockID); uerr != nil {
			err = errors.Join(err, fmt.Errorf("migrations: advisory unlock: %w", uerr))
		}
	}()

	db := stdlib.OpenDBFromPool(pool)
	defer func() { err = errors.Join(err, db.Close()) }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, files,
		goose.WithTableName("platform_goose_version"),
		goose.WithDisableGlobalRegistry(true),
	)
	if err != nil {
		return fmt.Errorf("migrations: goose: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("migrations: goose up: %w", err)
	}
	for _, r := range results {
		logger.Info("migration applied", "source", r.Source.Path, "version", r.Source.Version)
	}

	migrator, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return fmt.Errorf("migrations: river: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("migrations: river up: %w", err)
	}
	return nil
}
