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

// Migration 00131 is expand only: no existing row changes, the insert and the
// delete of a node by the previous release keep working, the bounds of a report
// hold in the database, and down and up again are safe.
//
// Task: TASK-0539 AC-01
func TestRemoteDaemonSettingsMigration(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	const version = 131
	up := func() {
		t.Helper()
		if _, err := p.UpTo(ctx, version); err != nil {
			t.Fatal(err)
		}
	}
	down := func() {
		t.Helper()
		if _, err := p.DownTo(ctx, version-1); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	insert := func(id string) {
		t.Helper()
		if err := exec(`INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ($1, $1, 'https://node.example.test', 0, 0, now())`, id); err != nil {
			t.Fatal(err)
		}
	}
	count := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM infra.node_daemon_settings`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d rows, %v; want %d", got, err, want)
		}
	}
	if _, err := p.UpTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	insert("nod_1")
	up()
	insert("nod_2")
	count(0)

	if err := exec(`INSERT INTO infra.node_daemon_settings (node_id) SELECT id FROM infra.nodes`); err != nil {
		t.Fatal(err)
	}
	for set, code := range map[string]string{
		"configured = '[]'":    "23514",
		"configured = NULL":    "23502",
		"changed_revision = 0": "23514",
		"status = 'pending', outcome_revision = 1, outcome_epoch = 1": "23514",
		"status = 'applied'":                      "23514",
		"outcome_revision = 1, outcome_epoch = 1": "23514",
		"rejected_fields = '{}'":                  "23514",
		"rejected_fields = (SELECT jsonb_agg(n) FROM generate_series(1, 33) n)": "23514",
		"listeners = '[]'":      "23514",
		"open_listeners = '{}'": "23514",
		"open_listeners = (SELECT jsonb_agg(n) FROM generate_series(1, 9) n)": "23514",
		"effective = '{}'": "23514",
		"effective = (SELECT jsonb_agg(n) FROM generate_series(1, 129) n)": "23514",
		"locked_fields = array_fill('listen'::text, ARRAY[65])":            "23514",
		"node_id = 'nod_missing' || node_id":                               "23503",
	} {
		err := exec(`UPDATE infra.node_daemon_settings SET ` + set)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", set, err, code)
		}
	}
	if err := exec(`UPDATE infra.node_daemon_settings SET configured = '{"listen": ":9443"}', changed_revision = 3, status = 'rejected',
outcome_revision = 3, outcome_epoch = 1, rejected_fields = (SELECT jsonb_agg(n) FROM generate_series(1, 32) n),
open_listeners = (SELECT jsonb_agg(n) FROM generate_series(1, 8) n), effective = (SELECT jsonb_agg(n) FROM generate_series(1, 128) n),
locked_fields = array_fill('listen'::text, ARRAY[64])`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`DELETE FROM infra.nodes WHERE id = 'nod_2'`); err != nil {
		t.Fatal(err)
	}
	count(1)

	down()
	insert("nod_3")
	up()
	count(0)
}
