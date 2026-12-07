package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0012 D26, D47(5) (TASK-0114 AC-8): 00092 is expand-only. It adds the
// updates schema (index state, runs with one open panel run and one open run
// per node) and widens the activity subject types by update_run; down
// removes the schema and keeps the widened CHECK (append-only activity).
func TestUpdatesMigrationUpDown(t *testing.T) {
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
	run := `INSERT INTO updates.runs (id, target, to_version, channel, state, created_at, updated_at) VALUES ($1, 'panel', '1.2.0', 'stable', 'requested', now(), now())`
	if _, err := pool.Exec(ctx, run, "upd_00000000000000000000000001"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		// a second open panel run
		`INSERT INTO updates.runs (id, target, to_version, channel, state, created_at, updated_at) VALUES ('upd_00000000000000000000000002', 'panel', '1.2.0', 'stable', 'running', now(), now())`,
		// a node run without a node, a panel run with one
		`INSERT INTO updates.runs (id, target, to_version, channel, state, created_at, updated_at, finished_at) VALUES ('upd_00000000000000000000000003', 'node', '1.2.0', 'stable', 'failed', now(), now(), now())`,
		// a finished run without finished_at
		`INSERT INTO updates.runs (id, target, to_version, channel, state, created_at, updated_at) VALUES ('upd_00000000000000000000000004', 'panel', '1.2.0', 'stable', 'failed', now(), now())`,
		`INSERT INTO updates.runs (id, target, to_version, channel, state, created_at, updated_at, finished_at) VALUES ('upd_00000000000000000000000005', 'panel', '1.2.0', 'nightly', 'failed', now(), now(), now())`,
		`INSERT INTO updates.runs (id, target, to_version, channel, state, created_at, updated_at, finished_at) VALUES ('run_00000000000000000000000006', 'panel', '1.2.0', 'stable', 'failed', now(), now(), now())`,
		`INSERT INTO updates.runs (id, target, to_version, channel, state, error_code, created_at, updated_at, finished_at) VALUES ('upd_00000000000000000000000007', 'panel', '1.2.0', 'stable', 'failed', 'Bad Code', now(), now(), now())`,
		`INSERT INTO updates.index_state (channel, state, checked_at, index_json) VALUES ('stable', 'fresh', now(), '\x00')`,
		`INSERT INTO updates.index_state (singleton, channel, state, checked_at) VALUES (false, 'stable', 'fresh', now())`,
	} {
		if _, err := pool.Exec(ctx, bad); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
	var widened bool
	if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) LIKE '%''update_run''%' FROM pg_constraint
		WHERE conname = 'event_subjects_subject_type_check'`).Scan(&widened); err != nil || !widened {
		t.Fatalf("subject type update_run: %v %v", widened, err)
	}
	if _, err := provider.DownTo(ctx, 91); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'updates'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("down left the updates schema: %d %v", left, err)
	}
	if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) LIKE '%''update_run''%' FROM pg_constraint
		WHERE conname = 'event_subjects_subject_type_check'`).Scan(&widened); err != nil || !widened {
		t.Fatalf("down narrowed the subject types: %v %v", widened, err)
	}
}
