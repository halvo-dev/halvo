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

// AC: SPEC-0002 AC-07
// AC: SPEC-0002 AC-12
func TestLegacyPelicanFormatsMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 109); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_plcn','plcn','plcn@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now())`); err != nil {
		t.Fatal(err)
	}
	tables := []struct{ name, insert, constraint string }{
		{"eggs", `INSERT INTO eggs.eggs(id,version,definition,source_format,source_sha256,source_imported_at,created_at,updated_at)
 VALUES($1,1,'{}',$2,repeat('a',64),now(),now(),now())`, "eggs_source_format_check"},
		{"previews", `INSERT INTO eggs.import_previews(id,created_by,format,encoding,sha256,definition,issues,issues_truncated,error_count,warning_count,expires_at,created_at)
 VALUES($1,'usr_plcn',$2,'json',repeat('a',64),'{}','[]',false,0,0,now()+interval '1 hour',now())`, "import_previews_format_check"},
	}
	check := func(phase string, markers []string, allowed bool) {
		t.Helper()
		for _, table := range tables {
			for _, marker := range markers {
				_, err := pool.Exec(ctx, table.insert, "egg_plcn_"+table.name+"_"+phase+"_"+marker, marker)
				if allowed {
					if err != nil {
						t.Fatalf("%s %s rejects %s: %v", phase, table.name, marker, err)
					}
				} else {
					var pgErr *pgconn.PgError
					if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != table.constraint {
						t.Fatalf("%s %s: expected format CHECK rejection for %s, got %v", phase, table.name, marker, err)
					}
				}
			}
		}
	}
	old := []string{"PTDL_v1", "PTDL_v2", "PLCN_v3", "halvo.egg/v1"}
	legacy := []string{"PLCN_v1", "PLCN_v2"}
	unknown := []string{"PTDL_v3", "PLCN_v99", ""}
	check("before", old, true)
	check("before", legacy, false)
	if _, err := provider.UpTo(ctx, 110); err != nil {
		t.Fatal(err)
	}
	check("up", old, true)
	check("up", legacy, true)
	check("up", unknown, false)
	snapshot := func() [2]string {
		t.Helper()
		var result [2]string
		for i, query := range []string{
			`SELECT jsonb_agg(to_jsonb(e) ORDER BY id)::text FROM eggs.eggs e WHERE id LIKE 'egg_plcn_%'`,
			`SELECT jsonb_agg(to_jsonb(p) ORDER BY id)::text FROM eggs.import_previews p WHERE id LIKE 'egg_plcn_%'`,
		} {
			if err := pool.QueryRow(ctx, query).Scan(&result[i]); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	before := snapshot()
	if _, err := provider.DownTo(ctx, 109); err != nil {
		t.Fatalf("down with imported legacy rows: %v", err)
	}
	if version, err := provider.GetDBVersion(ctx); err != nil || version != 109 {
		t.Fatalf("down version: %d %v", version, err)
	}
	if snapshot() != before {
		t.Fatal("down rewrote or deleted imported eggs or previews")
	}
	// Down deliberately retains the expanded checks for rollback compatibility.
	check("down", old, true)
	check("down", legacy, true)
	check("down", unknown, false)
	before = snapshot()
	if _, err := provider.UpTo(ctx, 110); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if snapshot() != before {
		t.Fatal("reapplying the migration changed existing rows")
	}
}
