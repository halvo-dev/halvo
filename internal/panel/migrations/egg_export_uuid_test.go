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

// Migration 00120 only adds a nullable column: existing eggs stay as they
// are, the statements of the published v1.0.0-beta.1 panel (schema 00119)
// keep working on the new schema, and down and up again are safe.
//
// Task: TASK-0569 AC-01
func TestEggExportUUIDMigration(t *testing.T) {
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
	refused := func(code, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", sql, err, code)
		}
	}
	const (
		own, imported, later = "egg_01m834d12we2e8b2v8d8353hcz", "egg_01m834d12we2e8b2v8d8353hd0", "egg_01m834d12we2e8b2v8d8353hd1"
		uuid                 = "5da37ef6-58da-4169-90a6-e683e1721247"
		// The INSERT and UPDATE of beta.1 (eggs/store/queries.sql, InsertEgg
		// and UpdateEgg): they name their columns.
		insert = `INSERT INTO eggs.eggs (id, version, definition, source_format, source_uuid, source_update_url, source_sha256,
			source_imported_at, created_at, updated_at) VALUES ($1, 1, '{"name":"x"}', $2, $3, NULL, $4, $5::timestamptz, now(), now())`
		update = `UPDATE eggs.eggs SET version = version + 1, definition = '{"name":"y"}', updated_at = now() WHERE id = $1`
	)
	sha := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if _, err := p.UpTo(ctx, 119); err != nil {
		t.Fatal(err)
	}
	exec(insert, own, nil, nil, nil, nil)
	exec(insert, imported, "PLCN_v3", uuid, sha, "2026-12-24T10:00:00Z")
	rows := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, "SELECT jsonb_agg(to_jsonb(e) - 'export_uuid' ORDER BY id)::text FROM eggs.eggs e").Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := rows()

	if _, err := p.UpTo(ctx, 120); err != nil {
		t.Fatal(err)
	}
	var set int
	if err := pool.QueryRow(ctx, "SELECT count(export_uuid) FROM eggs.eggs").Scan(&set); err != nil || set != 0 || rows() != before {
		t.Errorf("existing eggs changed: %d export UUIDs, %v\n%s\n%s", set, err, before, rows())
	}
	exec(insert, later, nil, nil, nil, nil)
	exec(update, later)
	exec(update, own)

	exec("UPDATE eggs.eggs SET export_uuid = $2 WHERE id = $1", own, "0f5e7c1a-3b52-4c0e-9d55-6a1f0f3b7e21")
	exec(update, own) // beta.1 after a rollback keeps the stored UUID
	refused("23505", "UPDATE eggs.eggs SET export_uuid = $2 WHERE id = $1", later, "0f5e7c1a-3b52-4c0e-9d55-6a1f0f3b7e21")
	for _, bad := range []string{"", "x", "0F5E7C1A-3B52-4C0E-9D55-6A1F0F3B7E21", "0f5e7c1a-3b52-4c0e-9d55-6a1f0f3b7e21\n"} {
		refused("23514", "UPDATE eggs.eggs SET export_uuid = $2 WHERE id = $1", later, bad)
	}

	before = rows()
	if _, err := p.DownTo(ctx, 119); err != nil {
		t.Fatal(err)
	}
	if rows() != before {
		t.Error("down changed an egg")
	}
	refused("42703", "SELECT export_uuid FROM eggs.eggs")
	exec(update, own)
	if _, err := p.UpTo(ctx, 120); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(export_uuid) FROM eggs.eggs").Scan(&set); err != nil || set != 0 {
		t.Errorf("after down and up: %d export UUIDs, %v", set, err)
	}
}
