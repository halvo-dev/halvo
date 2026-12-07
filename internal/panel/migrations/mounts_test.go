package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0011 D20, D32, D42 (TASK-0106 AC-4): 00091 is expand-only. It adds
// the mount tables with their byte and /mnt/ bounds and widens the activity
// subject types by mount; down removes the tables and keeps the widened
// CHECK (append-only activity).
func TestMountsMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 91); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO infra.mounts (id, name, source_path, target_path, created_at)
		VALUES ('mnt_00000000000000000000000001', 'maps', '/srv/maps', '/mnt/maps', now())`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`INSERT INTO infra.mounts (id, name, source_path, target_path, created_at) VALUES ('mnt_00000000000000000000000002', 'a', '/srv/a', '/home/container/a', now())`,
		`INSERT INTO infra.mounts (id, name, source_path, target_path, created_at) VALUES ('mnt_00000000000000000000000003', 'b', 'srv', '/mnt/b', now())`,
		`INSERT INTO infra.mounts (id, name, source_path, target_path, created_at) VALUES ('mnt_00000000000000000000000004', 'maps', '/srv/c', '/mnt/c', now())`,
		`INSERT INTO infra.mount_eggs (mount_id, egg_id) VALUES ('mnt_00000000000000000000000001', 'not-an-egg')`,
	} {
		if _, err := pool.Exec(ctx, bad); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
	var widened bool
	if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) LIKE '%''mount''%' FROM pg_constraint
		WHERE conname = 'event_subjects_subject_type_check'`).Scan(&widened); err != nil || !widened {
		t.Fatalf("subject type mount: %v %v", widened, err)
	}
	if _, err := provider.DownTo(ctx, 90); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE (table_schema, table_name) IN (('infra', 'mounts'), ('infra', 'mount_nodes'), ('infra', 'mount_eggs'), ('servers', 'server_mounts'))`).
		Scan(&left); err != nil || left != 0 {
		t.Fatalf("down left %d tables: %v", left, err)
	}
	if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) LIKE '%''mount''%' FROM pg_constraint
		WHERE conname = 'event_subjects_subject_type_check'`).Scan(&widened); err != nil || !widened {
		t.Fatalf("down narrowed the subject types: %v %v", widened, err)
	}
	if _, err := provider.UpTo(ctx, 91); err != nil {
		t.Fatal(err)
	}
}
