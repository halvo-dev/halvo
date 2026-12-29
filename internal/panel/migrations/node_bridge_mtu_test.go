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

// Migration 00136 is expand only: every node keeps Docker's default, no other
// column changes, the insert of a node by the previous release keeps working,
// the bounds of the API hold in the database, and down and up again are safe.
//
// Task: TASK-0675 AC-01
func TestNodeBridgeMTUMigration(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	const version = 136
	up := func(to int64) {
		t.Helper()
		if _, err := p.UpTo(ctx, to); err != nil {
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
	text := func(sql string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql).Scan(&s); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return s
	}
	const (
		rows = `SELECT jsonb_agg(to_jsonb(n) - 'bridge_mtu' ORDER BY id)::text FROM infra.nodes n`
		mtus = `SELECT jsonb_agg(bridge_mtu ORDER BY id)::text FROM infra.nodes`
	)
	up(version - 1)
	insert("nod_1")
	before := text(rows)
	up(version)
	if got := text(rows); got != before {
		t.Errorf("up changed existing rows:\n%s\n%s", before, got)
	}
	insert("nod_2")
	if got := text(mtus); got != "[0, 0]" {
		t.Errorf("defaults %s, want [0, 0]", got)
	}

	for value, code := range map[string]string{"-1": "23514", "1": "23514", "1279": "23514", "65536": "23514", "NULL": "23502"} {
		_, err := pool.Exec(ctx, `UPDATE infra.nodes SET bridge_mtu = `+value)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("bridge_mtu = %s: got %v, want SQLSTATE %s", value, err, code)
		}
	}
	for _, value := range []string{"65535", "0", "1280"} {
		if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET bridge_mtu = `+value); err != nil {
			t.Errorf("bridge_mtu = %s: %v", value, err)
		}
	}

	kept := text(rows)
	if _, err := p.DownTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != kept {
		t.Errorf("down changed the rows:\n%s\n%s", kept, got)
	}
	insert("nod_3")
	up(version)
	if got := text(mtus); got != "[0, 0, 0]" {
		t.Errorf("after up again %s, want [0, 0, 0]", got)
	}
}
