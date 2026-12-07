package migrations_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0454 AC-01
func TestDashboardVisitMigrationUpDown(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 112); err != nil {
		t.Fatal(err)
	}
	const user = "usr_01m834d12we2e8b2v8d8353hcz"
	insert := `INSERT INTO auth.users (id, username, email, root_admin, created_at) VALUES ($1,'visit-migration','visit@example.test',false,now())`
	if _, err := pool.Exec(ctx, insert, user); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 115); err != nil {
		t.Fatal(err)
	}
	var last, seen *time.Time
	if err := pool.QueryRow(ctx, "SELECT last_visit_at,dashboard_seen_at FROM auth.users WHERE id=$1", user).Scan(&last, &seen); err != nil || last != nil || seen != nil {
		t.Fatalf("nullable expansion %v %v %v", last, seen, err)
	}
	// An old panel can still insert a user without either marker.
	if _, err := pool.Exec(ctx, `INSERT INTO auth.users (id, username, email, root_admin, created_at) VALUES ('usr_01m834d12we2e8b2v8d8353hda','old-panel','old@example.test',false,now())`); err != nil {
		t.Fatal(err)
	}
	var index bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('activity.events_summary') IS NOT NULL").Scan(&index); err != nil || !index {
		t.Fatalf("summary index %v %v", index, err)
	}
	if _, err := p.DownTo(ctx, 112); err != nil {
		t.Fatal(err)
	}
	var columns int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM information_schema.columns WHERE table_schema='auth' AND table_name='users' AND column_name IN ('last_visit_at','dashboard_seen_at')").Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("down columns %d %v", columns, err)
	}
	var users int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM auth.users").Scan(&users); err != nil || users != 2 {
		t.Fatalf("rollback removed old data %d %v", users, err)
	}
	if _, err := p.UpTo(ctx, 115); err != nil {
		t.Fatal(err)
	}
}
