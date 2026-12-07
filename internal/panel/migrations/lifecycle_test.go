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

// afterAllocations is the integration state before 00042: 00041 applied.
const afterAllocations = 41

// SPEC-0005 AC-56 (D36, D61), TASK-0048 part: 00042 on a fresh database and
// as an upgrade from the integration state after 00041; expand only (the
// 00041-era INSERT of a server and command still works, existing servers
// get an empty description and no external ID, custom image or re-queue
// state); external_id is unique and checked; the new actions are allowed;
// down and up again (self-update rollback).
// AC: SPEC-0005 AC-56
func TestLifecycleMigration(t *testing.T) {
	ctx := context.Background()
	fresh := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	if err := migrations.Apply(ctx, fresh, nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := fresh.QueryRow(ctx, "SELECT count(*) FROM servers.servers WHERE description <> ''").Scan(&n); err != nil || n != 0 {
		t.Fatalf("fresh: %d %v", n, err)
	}

	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, afterAllocations); err != nil {
		t.Fatal(err)
	}
	const server = `
INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation, provisioning,
                             runtime_state, observed_generation, created_at, unlimited_disk, unlimited_cpu, cpu_mode, jvm_mode, jvm_extra_flags)
VALUES ($1, 's', 'node_01m834d12we2e8b2v8d8353hcz', 'usr_01m834d12we2e8b2v8d8353hcz', 'halvo-test-server', 512, 50, 1024, 1, 'ready',
        'offline', 1, now(), false, false, 'shared', 'auto', '[]')`
	if _, err := pool.Exec(ctx, `
INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at)
VALUES ('usr_01m834d12we2e8b2v8d8353hcz', 'owner', 'owner@example.test', '$argon2id$v=19$m=65536,t=3,p=4$x$y', false, now());
INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ('node_01m834d12we2e8b2v8d8353hcz', 'n', 'http://127.0.0.1:18100', 0, 0, now());`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, server, "srv_01m834d12we2e8b2v8d8353hcz"); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	var desc string
	var ext, custom *string
	var attempts int
	var retry *string
	if err := pool.QueryRow(ctx, `SELECT description, external_id, custom_image, deletion_attempts, deletion_retry_at::text
		FROM servers.servers`).Scan(&desc, &ext, &custom, &attempts, &retry); err != nil {
		t.Fatal(err)
	}
	if desc != "" || ext != nil || custom != nil || attempts != 0 || retry != nil {
		t.Fatal("an existing server got lifecycle state")
	}
	// Expand only: the 00041-era INSERT still works.
	if _, err := pool.Exec(ctx, server, "srv_01m834d12we2e8b2v8d8353hda"); err != nil {
		t.Fatal(err)
	}
	check := func(what, sql, code string) {
		t.Helper()
		_, err := pool.Exec(ctx, sql)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != code {
			t.Fatalf("%s: %v, want SQLSTATE %s", what, err, code)
		}
	}
	if _, err := pool.Exec(ctx, "UPDATE servers.servers SET external_id = 'billing:42' WHERE id = 'srv_01m834d12we2e8b2v8d8353hcz'"); err != nil {
		t.Fatal(err)
	}
	check("duplicate external_id", "UPDATE servers.servers SET external_id = 'billing:42' WHERE id = 'srv_01m834d12we2e8b2v8d8353hda'", "23505")
	check("external_id form", "UPDATE servers.servers SET external_id = 'a b' WHERE id = 'srv_01m834d12we2e8b2v8d8353hda'", "23514")
	check("description length", "UPDATE servers.servers SET description = repeat('d', 501) WHERE id = 'srv_01m834d12we2e8b2v8d8353hda'", "23514")
	check("unknown action", `INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at)
		VALUES ('cmd_01m834d12we2e8b2v8d8353hcz', 'srv_01m834d12we2e8b2v8d8353hcz', 'node_01m834d12we2e8b2v8d8353hcz', 'pause', 1, 'pending', now(), now())`, "23514")
	for i, action := range []string{"restart", "kill", "delete"} {
		if _, err := pool.Exec(ctx, `INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at)
			VALUES ($1, 'srv_01m834d12we2e8b2v8d8353hcz', 'node_01m834d12we2e8b2v8d8353hcz', $2, 1, 'pending', now(), now())`,
			"cmd_01m834d12we2e8b2v8d8353hd"+string(rune('a'+i)), action); err != nil {
			t.Fatalf("%s command: %v", action, err)
		}
	}
	// Down and up again (self-update rollback of 00042).
	if _, err := provider.DownTo(ctx, afterAllocations); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM servers.commands WHERE action IN ('restart', 'kill', 'delete')").Scan(&n); err != nil || n != 0 {
		t.Fatalf("down kept %d new-action commands (%v)", n, err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
}
