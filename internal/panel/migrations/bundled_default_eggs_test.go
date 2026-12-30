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

// Migration 00145 only adds an empty table: existing eggs stay as they are, a
// key counts once and outlives its egg, and down and up again are safe.
//
// Task: TASK-0573 AC-01
func TestBundledDefaultEggsMigration(t *testing.T) {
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
	code := func(sql string, args ...any) string {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
			return pgErr.Code
		}
		return ""
	}
	const (
		rows   = `SELECT jsonb_agg(to_jsonb(e) ORDER BY id)::text FROM eggs.eggs e`
		seeded = `SELECT count(*)::text FROM eggs.bundled_eggs`
		settle = `INSERT INTO eggs.bundled_eggs (key, seeded_at) VALUES ($1, now())`
	)
	if _, err := p.UpTo(ctx, 144); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO eggs.eggs (id, version, definition, created_at, updated_at) VALUES ('egg_01m834d12we2e8b2v8d8353hcz', 1, '{"name":"Rust"}', now(), now())`)
	before := text(rows)
	if _, err := p.UpTo(ctx, 145); err != nil {
		t.Fatal(err)
	}
	if text(rows) != before || text(seeded) != "0" {
		t.Error("the migration changed an egg or settled one")
	}
	exec(settle, "rust")
	if got := code(settle, "rust"); got != "23505" {
		t.Errorf("a key counts twice: %q", got)
	}
	for _, key := range []string{"", "Rust", "-rust", "a b"} {
		if got := code(settle, key); got != "23514" {
			t.Errorf("key %q: %q", key, got)
		}
	}
	exec(`DELETE FROM eggs.eggs`)
	if text(seeded) != "1" {
		t.Error("the key went with an egg")
	}
	if _, err := p.DownTo(ctx, 144); err != nil {
		t.Fatal(err)
	}
	if got := code(seeded); got != "42P01" {
		t.Errorf("the table is still there: %q", got)
	}
	if _, err := p.UpTo(ctx, 145); err != nil {
		t.Fatal(err)
	}
	if text(seeded) != "0" {
		t.Error("down kept a key")
	}
}
