package activity_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0008 D36, D58 (task AC 10): 00066 creates every outbox and inbox
// foundation, including the per-user server notification settings table;
// its Down runs as the non-superuser login that migrated (single-login:
// the panel login; two-login: the owner login of D62) and keeps the
// cluster-wide roles, and Up applies again (then the runtime grants).
func TestFoundationTablesAndDown(t *testing.T) {
	t.Run("single-login", func(t *testing.T) { foundationDownUp(t, false) })
	t.Run("two-login", func(t *testing.T) { foundationDownUp(t, true) })
}

func foundationDownUp(t *testing.T, two bool) {
	ctx := context.Background()
	var w *appWorld
	var migrator *pgxpool.Pool
	if two {
		runtime, owner := paneltest.TwoLoginDatabaseURL(t)
		w = worldOn(t, time.Now(), runtime, paneltest.RuntimeLogin, true)
		migrator = paneltest.PoolFor(t, owner)
	} else {
		w = newAppWorld(t, time.Now())
		migrator = w.pool
	}
	if _, err := w.m.EnsurePartitions(ctx); err != nil {
		t.Fatal(err)
	}
	w.record(w.clk.Now())
	tables := []string{
		"activity.events", "activity.event_subjects", "activity.node_inbox", "platform.settings",
		"mail.outbox", "mail.auth_payloads", "mail.server_notification_settings",
		"webhooks.webhooks", "webhooks.webhook_secrets", "webhooks.deliveries",
	}
	present := func() int {
		n := 0
		for _, tbl := range tables {
			var ok bool
			if err := w.super.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&ok); err != nil {
				t.Fatal(err)
			}
			if ok {
				n++
			}
		}
		return n
	}
	if n := present(); n != len(tables) {
		t.Fatalf("%d of %d foundation tables", n, len(tables))
	}
	sqlDB := stdlib.OpenDBFromPool(migrator)
	defer func() { _ = sqlDB.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	// Roll back to just below 00066, whatever later migrations exist.
	res, err := provider.DownTo(ctx, 65)
	if err != nil || len(res) == 0 || res[len(res)-1].Source.Version != 66 {
		t.Fatalf("down to 65: %v %v", res, err)
	}
	if n := present(); n != 0 {
		t.Fatalf("%d foundation tables after Down", n)
	}
	var roles int
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM pg_roles WHERE rolname IN ('halvo_activity_owner', 'halvo_maintenance')`).Scan(&roles); err != nil || roles != 2 {
		t.Fatalf("roles after Down: %d %v", roles, err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if n := present(); n != len(tables) {
		t.Fatalf("%d foundation tables after Up", n)
	}
	if two {
		if err := migrations.GrantRuntime(ctx, migrator, paneltest.RuntimeLogin); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.m.EnsurePartitions(ctx); err != nil {
		t.Fatal(err)
	}
	w.record(w.clk.Now())
}
