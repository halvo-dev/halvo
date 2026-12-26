package migrations_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Migration 00124 is expand only: existing nodes stay public and use the CPU
// they report, the insert of the previous release keeps working, the bounds
// of the API hold in the database, and down and up again are safe.
//
// Task: TASK-0536 AC-01
func TestNodePublicCPUAliasMigration(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	migrate := func(version int64, down bool) {
		t.Helper()
		run := p.UpTo
		if down {
			run = p.DownTo
		}
		if _, err := run(ctx, version); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(id string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ($1, $1, 'https://node.example.test', 0, 0, now())`, id); err != nil {
			t.Fatal(err)
		}
	}
	defaults := func(want int) {
		t.Helper()
		var nodes, unchanged int
		if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE public AND description IS NULL AND sftp_alias IS NULL
AND cpu_capacity_percent = 0 AND cpu_overallocation_percent = 0) FROM infra.nodes`).Scan(&nodes, &unchanged); err != nil {
			t.Fatal(err)
		}
		if nodes != want || unchanged != want {
			t.Fatalf("%d of %d nodes with the defaults, want %d", unchanged, nodes, want)
		}
	}
	migrate(123, false)
	insert("nod_1")
	migrate(124, false)
	insert("nod_2")
	defaults(2)
	for _, set := range []string{"description = ''", "description = repeat('x', 501)", "sftp_alias = ''", "sftp_alias = repeat('x', 254)",
		"cpu_capacity_percent = -1", "cpu_capacity_percent = 25601", "cpu_overallocation_percent = -1", "cpu_overallocation_percent = 1001"} {
		_, err := pool.Exec(ctx, `UPDATE infra.nodes SET `+set)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%s: got %v, want SQLSTATE 23514", set, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET description = repeat('ü', 500), sftp_alias = repeat('x', 253), public = false,
cpu_capacity_percent = 25600, cpu_overallocation_percent = 1000`); err != nil {
		t.Fatal(err)
	}
	migrate(123, true)
	insert("nod_3")
	migrate(124, false)
	defaults(3)
}
