package migrations_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Migration 00129 only adds three nullable columns: existing eggs stay as they
// are and count as never checked, the statements of the previous release keep
// working on the new schema, and down and up again are safe.
//
// Task: TASK-0570 AC-01
func TestEggUpdateCheckMigration(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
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
		// The statements of the previous release (eggs/store/queries.sql,
		// InsertEgg, UpdateEgg and UpdateEggSource) name their columns.
		insert = `INSERT INTO eggs.eggs (id, version, definition, source_format, source_uuid, source_update_url, source_sha256,
			source_imported_at, created_at, updated_at) VALUES ($1, 1, '{"name":"x"}', 'PLCN_v3', NULL, 'https://example.com/egg.json',
			repeat('a', 64), now(), now(), now())`
		update = `UPDATE eggs.eggs SET version = version + 1, definition = '{"name":"y"}', updated_at = now() WHERE id = $1`
		source = `UPDATE eggs.eggs SET source_format = 'PTDL_v2', source_uuid = NULL, source_update_url = NULL, source_sha256 = repeat('b', 64),
			source_imported_at = now() WHERE id = $1`
		rows    = `SELECT jsonb_agg(to_jsonb(e) - 'update_checked_at' - 'update_available' - 'source_definition_sha256' ORDER BY id)::text FROM eggs.eggs e`
		checked = `SELECT count(*)::text FROM eggs.eggs WHERE update_checked_at IS NOT NULL OR update_available IS NOT NULL OR source_definition_sha256 IS NOT NULL`
		first   = "egg_01m834d12we2e8b2v8d8353hcz"
		second  = "egg_01m834d12we2e8b2v8d8353hd0"
	)
	if _, err := p.UpTo(ctx, 128); err != nil {
		t.Fatal(err)
	}
	exec(insert, first)
	before := text(rows)
	if _, err := p.UpTo(ctx, 129); err != nil {
		t.Fatal(err)
	}
	if after := text(rows); after != before || text(checked) != "0" {
		t.Errorf("existing eggs changed:\n%s\n%s", before, after)
	}
	exec(insert, second)
	exec(`UPDATE eggs.eggs SET update_checked_at = now(), update_available = true, source_definition_sha256 = repeat('c', 64) WHERE id = $1`, first)
	exec(update, first)
	exec(source, first)

	before = text(rows)
	if _, err := p.DownTo(ctx, 128); err != nil {
		t.Fatal(err)
	}
	if after := text(rows); after != before {
		t.Errorf("down changed an egg:\n%s\n%s", before, after)
	}
	_, err = pool.Exec(ctx, "SELECT update_available, source_definition_sha256 FROM eggs.eggs")
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42703" {
		t.Errorf("the column is still there: %v", err)
	}
	exec(update, second)
	if _, err := p.UpTo(ctx, 129); err != nil {
		t.Fatal(err)
	}
	if n := text(checked); n != "0" {
		t.Errorf("after down and up %s eggs are checked", n)
	}
}
