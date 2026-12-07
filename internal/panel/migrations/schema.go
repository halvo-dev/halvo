package migrations

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrSchemaTooNew is SPEC-0012 D45(3)'s schema_too_new: the database's
// goose version is above the binary's highest embedded migration (a newer
// release migrated it); serve and migrate refuse it (exit 1).
var ErrSchemaTooNew = errors.New("schema_too_new: the database schema is newer than this binary; install the matching release or restore the pre-update dump")

// Latest returns the highest embedded goose migration version.
func Latest() int64 {
	var latest int64
	entries, _ := fs.ReadDir(files, ".")
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		num, _, ok := strings.Cut(name, "_")
		if !ok {
			continue
		}
		if v, err := strconv.ParseInt(num, 10, 64); err == nil && v > latest {
			latest = v
		}
	}
	return latest
}

// Current returns the database's highest applied goose version (0 before
// the first migration).
func Current(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var v int64
	err := pool.QueryRow(ctx, `SELECT coalesce(max(version_id), 0) FROM platform_goose_version WHERE is_applied`).Scan(&v)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42P01" { // undefined_table: a fresh database
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("migrations: schema version: %w", err)
	}
	return v, nil
}

// CheckNotNewer refuses a database above Latest (ErrSchemaTooNew).
func CheckNotNewer(ctx context.Context, pool *pgxpool.Pool) error {
	v, err := Current(ctx, pool)
	if err != nil {
		return err
	}
	if v > Latest() {
		return fmt.Errorf("%w (database %d, binary %d)", ErrSchemaTooNew, v, Latest())
	}
	return nil
}
