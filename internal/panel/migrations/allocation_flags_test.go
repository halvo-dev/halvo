package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Migration 00125 is expand only: existing allocations show their port and
// are not locked, the insert of the previous release keeps working, and down
// and up again are safe.
//
// Task: TASK-0537 AC-01
func TestAllocationFlagsMigration(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	defaults := func(want int) {
		t.Helper()
		var rows, unchanged int
		if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE show_port AND NOT is_locked) FROM infra.allocations`).Scan(&rows, &unchanged); err != nil {
			t.Fatal(err)
		}
		if rows != want || unchanged != want {
			t.Fatalf("%d of %d allocations with the defaults, want %d", unchanged, rows, want)
		}
	}
	if _, err := p.UpTo(ctx, 124); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ('nod_1', 'nod_1', 'https://node.example.test', 0, 0, now())`)
	exec(`INSERT INTO infra.allocations (id, node_id, ip, port, created_at) VALUES ('alloc_1', 'nod_1', '10.0.0.1', 25565, now())`)
	if _, err := p.UpTo(ctx, 125); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO infra.allocations (id, node_id, ip, port, created_at) VALUES ('alloc_2', 'nod_1', '10.0.0.1', 25566, now())`)
	defaults(2)
	exec(`UPDATE infra.allocations SET show_port = false, is_locked = true`)
	if _, err := p.DownTo(ctx, 124); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 125); err != nil {
		t.Fatal(err)
	}
	defaults(2)
}
