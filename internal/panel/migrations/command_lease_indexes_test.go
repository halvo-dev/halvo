package migrations_test

import (
	"context"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The migration only adds indexes: the look for the commands of a lease, which
// the foreign keys need for each removed lease, and the one for old rows use
// them. Down removes them.
//
// Task: TASK-0668 AC-01
func TestMigrationCommandLeaseIndexes(t *testing.T) {
	ctx := context.Background()
	files, err := fs.Glob(migrations.FS(), "*_command_lease_indexes.sql")
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	number, _, _ := strings.Cut(files[0], "_")
	version, err := strconv.ParseInt(number, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	indexed := func(want bool) {
		t.Helper()
		for index, table := range map[string]string{
			"operation_commands_lease":    "operation_commands WHERE lease_id='x'",
			"management_commands_lease":   "management_commands WHERE lease_id='x'",
			"management_commands_created": "management_commands WHERE created_at<now()",
			"repository_leases_created":   "repository_leases WHERE created_at<now()",
		} {
			// The tables are empty, where PostgreSQL would read them as a whole.
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck // it only reads
			if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan=off`); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(ctx, `EXPLAIN SELECT 1 FROM ONLY backups.`+table+` FOR KEY SHARE`)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(strings.Join(plan, "\n"), index); got != want {
				t.Errorf("%s uses %s: %t, want %t: %v", table, index, got, want, plan)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := p.UpTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	indexed(false)
	for range 2 {
		if _, err := p.UpTo(ctx, version); err != nil {
			t.Fatal(err)
		}
		indexed(true)
		if _, err := p.DownTo(ctx, version-1); err != nil {
			t.Fatal(err)
		}
		indexed(false)
	}
}
