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

// compatTicketsVersion is the migration under test.
const compatTicketsVersion = 149

// The migration adds one table and touches nothing else, so that an earlier
// release works with it. The table takes only what has the length of a hash,
// and each hash once; a rollback leaves nothing behind.
//
// Task: TASK-0530 AC-02 (SPEC-0016 D28)
func TestCompatWebsocketTicketsMigrationUpDown(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	// schema describes the columns, constraints and indexes of all tables but the new one.
	schema := func(tickets bool) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, `SELECT string_agg(line, E'\n' ORDER BY line COLLATE "C") FROM (
			SELECT concat_ws(' ', table_schema, table_name, column_name, data_type, is_nullable, column_default) AS line, table_schema AS schema, table_name AS name FROM information_schema.columns
			UNION ALL SELECT concat_ws(' ', n.nspname, r.relname, c.conname, pg_get_constraintdef(c.oid)), n.nspname, r.relname FROM pg_constraint c JOIN pg_class r ON r.oid = c.conrelid JOIN pg_namespace n ON n.oid = r.relnamespace
			UNION ALL SELECT concat_ws(' ', schemaname, indexdef), schemaname, tablename FROM pg_indexes
		) s WHERE schema NOT IN ('pg_catalog', 'information_schema') AND ($1 OR name <> 'websocket_tickets')`, tickets).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if _, err := p.UpTo(ctx, compatTicketsVersion-1); err != nil {
		t.Fatal(err)
	}
	before := schema(true)
	if _, err := p.UpTo(ctx, compatTicketsVersion); err != nil {
		t.Fatal(err)
	}
	if schema(true) == before || schema(false) != before {
		t.Fatal("the migration does not add one table alone")
	}

	insert := func(hash []byte) error {
		_, err := pool.Exec(ctx, `INSERT INTO compat.websocket_tickets (token_sha256, key_id, user_id, server_id, created_at, expires_at) VALUES ($1, 'key', 'user', 'server', now(), now())`, hash)
		return err
	}
	if err := insert(make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, code string
		hash       []byte
	}{
		{"a ticket that is no hash", "23514", []byte("a ticket in plain text")},
		{"the same ticket twice", "23505", make([]byte, 32)},
		{"a ticket without a hash", "23502", nil},
	} {
		if pgErr, ok := errors.AsType[*pgconn.PgError](insert(c.hash)); !ok || pgErr.Code != c.code {
			t.Errorf("%s: want SQLSTATE %s, got %v", c.what, c.code, pgErr)
		}
	}

	if _, err := p.DownTo(ctx, compatTicketsVersion-1); err != nil {
		t.Fatal(err)
	}
	if schema(true) != before {
		t.Fatal("the rollback left something behind")
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("the next update: %v", err)
	}
}
