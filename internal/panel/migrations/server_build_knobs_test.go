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

// Migration 00123 is expand only: existing servers and updates get today's
// behavior (no swap, node defaults), the statements of the previous release
// keep working on the new schema, the bounds of the API hold in the
// database, and down and up again are safe.
//
// Task: TASK-0534
func TestServerBuildKnobsMigration(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	text := func(sql string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql).Scan(&s); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return s
	}
	// The statements of the previous release name their columns
	// (servers/store/queries.sql: InsertServer, InsertResourceUpdate,
	// ApplyResources).
	const (
		insertServer = `INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at)
 VALUES($1,'s','node_1','usr_1','halvo-test-server',512,50,1024,1,'ready','offline',1,now())`
		insertCommand = `INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at) VALUES ($1, $2, 'node_1', 'update_resources', 2, 'pending', now(), now())`
		insertUpdate  = `INSERT INTO servers.resource_updates (command_id, server_id, node_id, state, base_generation, new_generation,
 memory_mib, cpu_percent, disk_mib, unlimited_disk, unlimited_cpu, cpu_mode, dedicated_cores, jvm_mode, jvm_profile, jvm_extra_flags, requested_at)
 VALUES ($1, $2, 'node_1', 'pending', 1, 2, 1024, 50, 1024, false, false, 'shared', NULL, 'auto', NULL, '[]', now())`
		applyUpdate = `UPDATE servers.servers SET memory_mib = 1024, generation = 2 WHERE id = $1`
		rows        = `SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(s) - 'swap_mib' - 'pids' - 'container_settings' ORDER BY id) FROM servers.servers s),
 (SELECT jsonb_agg(to_jsonb(u) - 'swap_mib' - 'pids' - 'container_settings' ORDER BY command_id) FROM servers.resource_updates u))::text`
		knobs = `SELECT jsonb_build_array(
 (SELECT jsonb_agg(jsonb_build_array(swap_mib, pids, container_settings) ORDER BY id) FROM servers.servers),
 (SELECT jsonb_agg(jsonb_build_array(swap_mib, pids, container_settings) ORDER BY command_id) FROM servers.resource_updates))::text`
	)
	const (
		nodeDefaults = `SELECT jsonb_agg(jsonb_build_array(tmpfs_size_mib, tmpfs_exec, pids, dns_servers, bridge_mtu, chown_on_start,
 console_lines_per_second, console_backlog_lines))::text FROM infra.nodes`
		wantNodeDefaults = `[[100, false, 512, [], null, false, 2000, 500]]`
	)
	old := func(n string) {
		t.Helper()
		exec(insertServer, "srv_"+n)
		exec(insertCommand, "cmd_"+n, "srv_"+n)
		exec(insertUpdate, "cmd_"+n, "srv_"+n)
		exec(applyUpdate, "srv_"+n)
	}
	if _, err := p.UpTo(ctx, 122); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_1','owner','owner@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now())`)
	exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES('node_1','n','http://127.0.0.1:18102',0,0,now())`)
	old("1")
	before := text(rows)

	if _, err := p.UpTo(ctx, 123); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != before {
		t.Errorf("up changed existing rows:\n%s\n%s", before, got)
	}
	old("2")
	if got, want := text(knobs), `[[[0, null, {}], [0, null, {}]], [[null, null, null], [null, null, null]]]`; got != want {
		t.Errorf("defaults %s, want %s", got, want)
	}
	if got := text(nodeDefaults); got != wantNodeDefaults {
		t.Errorf("node defaults %s, want %s", got, wantNodeDefaults)
	}
	for _, set := range []string{"tmpfs_size_mib = 0", "tmpfs_size_mib = 4097", "pids = 0", "pids = 32769", "bridge_mtu = 1279", "bridge_mtu = 65536",
		"console_lines_per_second = 0", "console_lines_per_second = 20001", "console_backlog_lines = 0", "console_backlog_lines = 5001",
		"dns_servers = '{192.0.2.1,192.0.2.2,192.0.2.3,192.0.2.4}'"} {
		_, err := pool.Exec(ctx, `UPDATE infra.nodes SET `+set)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("infra.nodes %s: got %v, want SQLSTATE 23514", set, err)
		}
	}
	exec(`UPDATE infra.nodes SET tmpfs_size_mib = 4096, tmpfs_exec = true, pids = 32768, bridge_mtu = 65535, chown_on_start = true,
 console_lines_per_second = 20000, console_backlog_lines = 5000, dns_servers = '{192.0.2.1,192.0.2.2,192.0.2.3}'`)
	for _, table := range []string{"servers.servers", "servers.resource_updates"} {
		for _, set := range []string{"swap_mib = -2", "swap_mib = 65537", "pids = 0", "pids = 32769", "container_settings = '[]'", "container_settings = 'null'"} {
			_, err := pool.Exec(ctx, `UPDATE `+table+` SET `+set)
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
				t.Errorf("%s %s: got %v, want SQLSTATE 23514", table, set, err)
			}
		}
		for _, set := range []string{"swap_mib = -1, pids = 1", "swap_mib = 65536, pids = 32768", `container_settings = '{"tmpfs_exec":true}'`} {
			exec(`UPDATE ` + table + ` SET ` + set)
		}
	}

	kept := text(rows)
	if _, err := p.DownTo(ctx, 122); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != kept {
		t.Errorf("down changed the rows:\n%s\n%s", kept, got)
	}
	old("3")
	if _, err := p.UpTo(ctx, 123); err != nil {
		t.Fatal(err)
	}
	if got := text(nodeDefaults); got != wantNodeDefaults {
		t.Errorf("node defaults after up again %s, want %s", got, wantNodeDefaults)
	}
	if got, want := text(knobs), `[[[0, null, {}], [0, null, {}], [0, null, {}]], [[null, null, null], [null, null, null], [null, null, null]]]`; got != want {
		t.Errorf("after up again %s, want %s", got, want)
	}
}
