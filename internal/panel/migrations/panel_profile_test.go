package migrations_test

import (
	"io/fs"
	"path"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// profileMigrationVersion derives the version from the file name, so a
// renumbering at merge time needs no test change.
func profileMigrationVersion(t *testing.T) int64 {
	t.Helper()
	names, err := fs.Glob(migrations.FS(), "*_panel_profile.sql")
	if err != nil || len(names) != 1 {
		t.Fatalf("panel profile migration: %v %v", names, err)
	}
	v, err := strconv.ParseInt(strings.SplitN(path.Base(names[0]), "_", 2)[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// SPEC-0006 D119, D123 (TASK-0415): the panel profile tables apply, roll
// back without leftovers and apply again.
// Task: TASK-0415 AC-04
func TestPanelProfileMigrationUpDownUp(t *testing.T) {
	ctx := t.Context()
	version := profileMigrationVersion(t)
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	tables := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema='backups' AND table_name IN ('profile_instance','profile_locations','profile_files')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := provider.UpTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	if n := tables(); n != 0 {
		t.Fatalf("tables before the migration: %d", n)
	}
	for i := range 2 {
		if _, err := provider.UpTo(ctx, version); err != nil {
			t.Fatal(err)
		}
		if n := tables(); n != 3 {
			t.Fatalf("pass %d: %d tables", i, n)
		}
		var col int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema='backups' AND table_name='profile_locations' AND column_name='daemon_outdated'`).Scan(&col); err != nil || col != 1 {
			t.Fatalf("daemon_outdated column: %d %v", col, err)
		}
		if _, err := provider.DownTo(ctx, version-1); err != nil {
			t.Fatal(err)
		}
		if n := tables(); n != 0 {
			t.Fatalf("pass %d: %d tables after down", i, n)
		}
	}
}
