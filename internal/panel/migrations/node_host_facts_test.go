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

// Migration 00127 is expand only: existing nodes advertise no address and
// have reported nothing, the insert of the previous release keeps working,
// the bounds of the API hold in the database, and down and up again are safe.
//
// Task: TASK-0580 AC-01
func TestNodeHostFactsMigration(t *testing.T) {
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
		if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE advertised_ips = '{}' AND interface_addresses IS NULL
AND swap_accounting IS NULL) FROM infra.nodes`).Scan(&nodes, &unchanged); err != nil {
			t.Fatal(err)
		}
		if nodes != want || unchanged != want {
			t.Fatalf("%d of %d nodes with the defaults, want %d", unchanged, nodes, want)
		}
	}
	migrate(126, false)
	insert("nod_1")
	migrate(127, false)
	insert("nod_2")
	defaults(2)
	for set, code := range map[string]string{
		"advertised_ips = array_fill('192.0.2.1'::text, ARRAY[33])": "23514",
		"advertised_ips = NULL":      "23502",
		"interface_addresses = '{}'": "23514",
		"interface_addresses = (SELECT jsonb_agg(n) FROM generate_series(1, 65) n)": "23514",
		"swap_accounting = 'unknown'": "23514",
	} {
		_, err := pool.Exec(ctx, `UPDATE infra.nodes SET `+set)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", set, err, code)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET advertised_ips = array_fill('192.0.2.1'::text, ARRAY[32]),
interface_addresses = (SELECT jsonb_agg(n) FROM generate_series(1, 64) n), swap_accounting = 'unsupported'`); err != nil {
		t.Fatal(err)
	}
	migrate(126, true)
	insert("nod_3")
	migrate(127, false)
	defaults(3)
}
