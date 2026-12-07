package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0014 D24, D64, D71: 00103 widens the activity event-name CHECK by
// the node: namespace. Down keeps every node:maintenance.* row (append-only
// activity, SPEC-0008 D46) and refuses new node: rows again; Up runs again
// on a database that holds such a row.
func TestActivityNodeEventsMigrationUpDownUp(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 102); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `SELECT activity.ensure_partition(date_trunc('month', now())::date)`); err != nil {
		t.Fatal(err)
	}
	insert := func(event string) error {
		_, err := pool.Exec(ctx, `INSERT INTO activity.events (occurred_at, event, scope, actor_kind, actor_id, properties, reported_by_node)
			VALUES (now(), $1, 'admin', 'node', 'node_01m834d12we2e8b2v8d8353hcz', '{"images_removed":1,"bytes_reclaimed":2,"dry_run":false}', true)`, event)
		return err
	}
	count := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity.events WHERE event LIKE 'node:%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := insert("node:maintenance.image-prune"); err == nil {
		t.Fatal("the CHECK before 00103 accepted a node: event")
	}
	if _, err := provider.UpTo(ctx, 103); err != nil {
		t.Fatal(err)
	}
	if err := insert("node:maintenance.image-prune"); err != nil {
		t.Fatalf("00103 refused a node: event: %v", err)
	}
	for _, bad := range []string{"daemon:maintenance.cleanup", "node:Maintenance", "node:"} {
		if err := insert(bad); err == nil {
			t.Fatalf("00103 accepted %q", bad)
		}
	}
	if _, err := provider.DownTo(ctx, 102); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("%d node: rows after down, want 1", n)
	}
	if err := insert("node:maintenance.cleanup"); err == nil {
		t.Fatal("down kept node: in the CHECK")
	}
	if _, err := provider.UpTo(ctx, 103); err != nil {
		t.Fatalf("up again with a node: row: %v", err)
	}
	if err := insert("node:maintenance.cleanup"); err != nil {
		t.Fatalf("up again refused a node: event: %v", err)
	}
	if n := count(); n != 2 {
		t.Fatalf("%d node: rows after up again, want 2", n)
	}
}
