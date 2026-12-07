package migrations_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0012 D26, D47(5), review F11: 00093 up, down and up again; an
// install that already has accounts starts with setup completed, a fresh one
// does not; the activity subject CHECK gains egg_index_source and update_run
// and stays widened after Down (append-only activity).
func TestSetupEggIndexMigrationUpDown(t *testing.T) {
	for _, withUsers := range []bool{false, true} {
		ctx := t.Context()
		pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
		sqlDB := stdlib.OpenDBFromPool(pool)
		t.Cleanup(func() { _ = sqlDB.Close() })
		provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
			goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.UpTo(ctx, 92); err != nil {
			t.Fatal(err)
		}
		if withUsers {
			if _, err := pool.Exec(ctx, `INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
				VALUES('usr_upgrade','upgrade','upgrade@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',true,now())`); err != nil {
				t.Fatal(err)
			}
		}
		check := func() string {
			var def string
			if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'event_subjects_subject_type_check'`).Scan(&def); err != nil {
				t.Fatal(err)
			}
			return def
		}
		for round := 0; round < 2; round++ {
			if _, err := provider.UpTo(ctx, 93); err != nil {
				t.Fatalf("up (round %d): %v", round, err)
			}
			var completed bool
			var sources int
			if err := pool.QueryRow(ctx, `SELECT completed_at IS NOT NULL, (SELECT count(*) FROM egg_index.sources) FROM setup.state`).Scan(&completed, &sources); err != nil {
				t.Fatal(err)
			}
			if completed != withUsers || sources != 1 {
				t.Fatalf("users %v: completed %v, sources %d", withUsers, completed, sources)
			}
			if def := check(); !strings.Contains(def, "egg_index_source") || !strings.Contains(def, "update_run") {
				t.Fatalf("subject CHECK after up: %s", def)
			}
			if _, err := provider.DownTo(ctx, 92); err != nil {
				t.Fatalf("down: %v", err)
			}
			var schemas int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname IN ('setup', 'egg_index')`).Scan(&schemas); err != nil || schemas != 0 {
				t.Fatalf("schemas after down: %d %v", schemas, err)
			}
			if def := check(); !strings.Contains(def, "egg_index_source") {
				t.Fatalf("subject CHECK narrowed by down: %s", def)
			}
		}
	}
}
