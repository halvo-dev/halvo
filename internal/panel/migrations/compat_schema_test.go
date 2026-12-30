package migrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// compatSchemaVersion is the migration under test.
const compatSchemaVersion = 148

// The migration adds a schema and touches nothing else, so that an earlier
// release works with it. The tables refuse what the module must never write,
// every kind has its sequence, and a rollback leaves nothing behind.
//
// Task: TASK-0527 AC-03 (SPEC-0016 D13, D17)
func TestCompatSchemaMigrationUpDown(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	// schema describes every column, constraint and index of the modules.
	schema := func(compat bool) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, `SELECT string_agg(line, E'\n' ORDER BY line COLLATE "C") FROM (
			SELECT concat_ws(' ', table_schema, table_name, column_name, data_type, is_nullable, column_default) AS line, table_schema AS schema FROM information_schema.columns
			UNION ALL SELECT concat_ws(' ', n.nspname, c.conrelid::regclass, c.conname, pg_get_constraintdef(c.oid)), n.nspname FROM pg_constraint c JOIN pg_namespace n ON n.oid = c.connamespace
			UNION ALL SELECT concat_ws(' ', schemaname, indexdef), schemaname FROM pg_indexes
			UNION ALL SELECT concat_ws(' ', sequence_schema, sequence_name, start_value), sequence_schema FROM information_schema.sequences
			UNION ALL SELECT nspname, nspname FROM pg_namespace WHERE nspname !~ '^pg_'
		) s WHERE schema NOT IN ('pg_catalog', 'information_schema') AND ($1 OR schema <> 'compat')`, compat).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if _, err := p.UpTo(ctx, compatSchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	before := schema(true)
	if _, err := p.UpTo(ctx, compatSchemaVersion); err != nil {
		t.Fatal(err)
	}
	if schema(false) != before {
		t.Fatal("the migration changed the schema of another module")
	}

	insert := func(kind string, number int64, native string, short *string) error {
		_, err := pool.Exec(ctx, "INSERT INTO compat.legacy_ids (kind, legacy_id, native_id, short_id, created_at) VALUES ($1, $2, $3, $4, now())", kind, number, native, short)
		return err
	}
	text := func(s string) *string { return &s }
	for _, kind := range strings.Fields("user server node allocation location nest egg egg_variable database database_host schedule task subuser mount role webhook") {
		var next int64
		if err := pool.QueryRow(ctx, "SELECT nextval(('compat.legacy_ids_' || $1::text)::regclass)", kind).Scan(&next); err != nil || next != 1 {
			t.Errorf("the first number of a %s is %d (%v)", kind, next, err)
		}
		var short *string
		if kind == "server" || kind == "database" {
			short = text("0123abcd")
		}
		if err := insert(kind, next, "native", short); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	for _, long := range []any{nil, "Falkenstein, DE", strings.Repeat("ü", 191)} {
		if _, err := pool.Exec(ctx, "INSERT INTO compat.locations (tag, long, created_at) VALUES ('eu', $1, now()) ON CONFLICT (tag) DO UPDATE SET long = excluded.long", long); err != nil {
			t.Error(err)
		}
	}
	location := func(tag, long string) error {
		_, err := pool.Exec(ctx, "INSERT INTO compat.locations (tag, long, created_at) VALUES ($1, $2, now())", tag, long)
		return err
	}
	const check, unique, notNull = "23514", "23505", "23502"
	for what, c := range map[string]struct {
		code string
		err  error
	}{
		"an unknown kind":                     {check, insert("backup", 1, "a", nil)},
		"the number 0":                        {check, insert("user", 0, "a", nil)},
		"a long native ID":                    {check, insert("user", 2, strings.Repeat("a", 1025), nil)},
		"a server without an identifier":      {check, insert("server", 2, "a", nil)},
		"a server with another alphabet":      {check, insert("server", 2, "a", text("0123abcg"))},
		"a server with a long identifier":     {check, insert("server", 2, "a", text("0123abcde"))},
		"a database without an identifier":    {check, insert("database", 2, "a", nil)},
		"a database with upper-case letters":  {check, insert("database", 2, "a", text("0123ABCD"))},
		"a user with an identifier":           {check, insert("user", 2, "a", text("0123abcd"))},
		"the same number twice":               {unique, insert("user", 1, "a", nil)},
		"the same entity twice":               {unique, insert("user", 2, "native", nil)},
		"the same identifier twice":           {unique, insert("server", 2, "a", text("0123abcd"))},
		"a location that is no tag of a node": {check, location("EU", "")},
		"a location without a tag":            {check, location("", "")},
		"a long name of a location":           {check, location("us", strings.Repeat("a", 192))},
		"a number without a time": {notNull, func() error {
			_, err := pool.Exec(ctx, "INSERT INTO compat.legacy_ids (kind, legacy_id, native_id) VALUES ('user', 2, 'a')")
			return err
		}()},
	} {
		if pgErr, ok := errors.AsType[*pgconn.PgError](c.err); !ok || pgErr.Code != c.code {
			t.Errorf("%s: got %v, want SQLSTATE %s", what, c.err, c.code)
		}
	}

	if _, err := p.DownTo(ctx, compatSchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	if schema(true) != before {
		t.Fatal("the rollback left something behind")
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("the next update: %v", err)
	}
}
