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

// Migration 00149 is expand only: existing nodes have reported nothing, the
// statements of the previous release keep working and leave the column alone,
// only the values of the API fit, and down and up again are safe.
//
// Task: TASK-0725 AC-03
func TestNodeDockerModeMigration(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	up := func(version int64) {
		t.Helper()
		if _, err := p.UpTo(ctx, version); err != nil {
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
	unreported := func(want int) {
		t.Helper()
		var nodes int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM infra.nodes WHERE docker_mode IS NULL`).Scan(&nodes); err != nil || nodes != want {
			t.Fatalf("%d nodes without a report, want %d (%v)", nodes, want, err)
		}
	}
	// How the release before stores the facts of a Hello.
	previousHello := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET data_tls_spki_sha256=$1,supports_panel_origins=$2,supports_backup_exports=$3,deployment=nullif($4,'')`, nil, true, true, "native"); err != nil {
			t.Fatal(err)
		}
	}
	up(148)
	insert("nod_1")
	up(149)
	insert("nod_2")
	previousHello()
	unreported(2)
	for _, value := range []string{"root", "rootless"} {
		if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET docker_mode = $1`, value); err != nil {
			t.Errorf("%s: %v", value, err)
		}
	}
	for _, value := range []string{"", "unspecified"} {
		_, err := pool.Exec(ctx, `UPDATE infra.nodes SET docker_mode = $1`, value)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%q: got %v, want a check violation", value, err)
		}
	}
	if _, err := p.DownTo(ctx, 148); err != nil {
		t.Fatal(err)
	}
	insert("nod_3")
	previousHello()
	up(149)
	unreported(3)
}
