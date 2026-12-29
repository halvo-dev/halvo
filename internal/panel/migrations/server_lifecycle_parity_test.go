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

// Migration 00138 is expand only: existing servers, updates and nodes keep
// today's behavior, the statements of the previous release keep working on
// the new schema, the bounds of the API hold in the database, and down and up
// again are safe, also with the values that only the new release writes.
//
// Task: TASK-0535 AC-01, AC-02
func TestServerLifecycleParityMigration(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	const before, version = 137, 138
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
	refused := func(sql string) {
		t.Helper()
		_, err := pool.Exec(ctx, sql)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%s: got %v, want SQLSTATE 23514", sql, err)
		}
	}
	const (
		serverColumns = `'crash_enabled_own', 'crash_clean_exit_own', 'crash_lock_seconds', 'crash_excerpt_lines', 'oom_killer', 'timezone',
 'autostart', 'startup_command', 'skip_install', 'spec_sync_pending', 'config_generation', 'network_name'`
		nodeColumns = `'crash_default_enabled', 'crash_default_clean_exit', 'crash_default_lock_seconds', 'crash_default_excerpt_lines',
 'default_network_mode', 'default_network_name', 'host_network_allowed', 'custom_networks', 'data_mount_targets_allowed'`
		// The rows without the new columns.
		rows = `SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(s) - ARRAY[` + serverColumns + `] ORDER BY id) FROM servers.servers s),
 (SELECT jsonb_agg(to_jsonb(u) - 'spec_sync' ORDER BY command_id) FROM servers.resource_updates u),
 (SELECT jsonb_agg(to_jsonb(n) - ARRAY[` + nodeColumns + `] ORDER BY id) FROM infra.nodes n),
 (SELECT jsonb_agg(to_jsonb(m) ORDER BY id) FROM infra.mounts m))::text`
		servers = `SELECT jsonb_agg(jsonb_build_array(id, crash_policy_enabled, crash_clean_exit_is_crash, crash_enabled_own, crash_clean_exit_own,
 crash_lock_seconds, crash_excerpt_lines, oom_killer, timezone, autostart, startup_command, skip_install, spec_sync_pending, network_mode,
 network_name, generation, config_generation) ORDER BY id)::text FROM servers.servers`
		nodes = `SELECT jsonb_agg(jsonb_build_array(crash_default_enabled, crash_default_clean_exit, crash_default_lock_seconds,
 crash_default_excerpt_lines, default_network_mode, default_network_name, host_network_allowed, custom_networks, data_mount_targets_allowed)
 ORDER BY id)::text FROM infra.nodes`
		wantNodes = `[[true, true, 60, 2, "bridge", null, null, null, null]]`
		syncs     = `SELECT coalesce(jsonb_agg(spec_sync), '[]')::text FROM servers.resource_updates`
	)
	wantServer := func(id, generations string) string {
		return `["srv_` + id + `", false, true, false, false, null, null, true, null, true, null, false, false, "bridge", null, ` + generations + `]`
	}
	// The statements of the previous release: a create, a changed crash
	// policy, a resource update that raises the generation, and a mount.
	old := func(n, mount string) {
		t.Helper()
		exec(`INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at)
 VALUES($1,'s','node_1','usr_1','halvo-test-server',512,50,1024,1,'ready','offline',1,now())`, "srv_"+n)
		exec(`UPDATE servers.servers SET crash_policy_enabled = false, crash_clean_exit_is_crash = true WHERE id = $1`, "srv_"+n)
		exec(`INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at)
 VALUES ($1, $2, 'node_1', 'update_resources', 2, 'pending', now(), now())`, "cmd_"+n, "srv_"+n)
		exec(`UPDATE servers.servers SET generation = generation + 1 WHERE id = $1`, "srv_"+n)
		exec(`INSERT INTO servers.resource_updates (command_id, server_id, node_id, state, base_generation, new_generation,
 memory_mib, cpu_percent, disk_mib, unlimited_disk, unlimited_cpu, cpu_mode, dedicated_cores, jvm_mode, jvm_profile, jvm_extra_flags, requested_at)
 VALUES ($1, $2, 'node_1', 'applied', 1, 2, 1024, 50, 1024, false, false, 'shared', NULL, 'auto', NULL, '[]', now())`, "cmd_"+n, "srv_"+n)
		exec(`INSERT INTO infra.mounts (id, name, source_path, target_path, created_at) VALUES ($1, $1, '/srv/maps', '/mnt/maps', now())`, mount)
	}
	if _, err := p.UpTo(ctx, before); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_1','owner','owner@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now())`)
	exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES('node_1','n','http://127.0.0.1:18102',0,0,now())`)
	old("1", "mnt_00000000000000000000000001")
	was := text(rows)

	if _, err := p.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != was {
		t.Errorf("up changed existing rows:\n%s\n%s", was, got)
	}
	// The shown generation goes on where it was. The previous release does not
	// raise it on a server that it creates or changes.
	old("2", "mnt_00000000000000000000000002")
	if got, want := text(servers), `[`+wantServer("1", "2, 2")+`, `+wantServer("2", "2, 1")+`]`; got != want {
		t.Errorf("servers\n%s, want\n%s", got, want)
	}
	if got := text(nodes); got != wantNodes {
		t.Errorf("node defaults %s, want %s", got, wantNodes)
	}
	if got, want := text(syncs), `[false, false]`; got != want {
		t.Errorf("updates %s, want %s", got, want)
	}

	for _, set := range []string{"crash_lock_seconds = -1", "crash_lock_seconds = 3601", "crash_excerpt_lines = -1", "crash_excerpt_lines = 51",
		"timezone = ''", "timezone = repeat('A', 65)", "startup_command = ''", "startup_command = repeat('ä', 2049)", "network_mode = 'none'",
		"network_mode = 'custom'", "network_name = ''", "network_name = repeat('a', 65)", "config_generation = 0",
		"last_exit_reason = 'unknown'"} {
		refused(`UPDATE servers.servers SET ` + set)
	}
	for _, set := range []string{"crash_default_lock_seconds = -1", "crash_default_lock_seconds = 3601", "crash_default_excerpt_lines = -1",
		"crash_default_excerpt_lines = 51", "default_network_mode = 'none'", "default_network_mode = 'custom'", "default_network_name = 'games'",
		"custom_networks = '{}'", "custom_networks = (SELECT jsonb_agg(n) FROM generate_series(1, 33) n)"} {
		refused(`UPDATE infra.nodes SET ` + set)
	}
	for _, target := range []string{"/", "srv/maps", ""} {
		refused(`UPDATE infra.mounts SET target_path = '` + target + `'`)
	}
	exec(`UPDATE servers.servers SET crash_enabled_own = true, crash_clean_exit_own = true, crash_lock_seconds = 3600, crash_excerpt_lines = 50,
 oom_killer = false, timezone = repeat('A', 64), autostart = false, startup_command = repeat('ä', 2048), skip_install = true, spec_sync_pending = true,
 config_generation = 7, last_exit_reason = 'exited'`)
	exec(`UPDATE infra.nodes SET crash_default_enabled = false, crash_default_clean_exit = false, crash_default_lock_seconds = 0,
 crash_default_excerpt_lines = 0, default_network_mode = 'custom', default_network_name = 'games', host_network_allowed = true,
 custom_networks = (SELECT jsonb_agg(n) FROM generate_series(1, 32) n), data_mount_targets_allowed = true`)
	kept := text(rows)

	// Down keeps every server, also in a mode that the previous release does
	// not know; its address in the custom network and the mount outside /mnt/
	// cannot stay. An exit reason that it does not know becomes exited.
	exec(`UPDATE servers.servers SET network_mode = 'host', last_exit_reason = 'port_conflict' WHERE id = 'srv_1'`)
	exec(`INSERT INTO infra.allocations (id, node_id, ip, port, kind, server_id, created_at) VALUES
 ('alloc_1', 'node_1', '10.9.0.2', 25565, 'macvlan', 'srv_2', now()), ('alloc_2', 'node_1', '10.8.0.2', 25565, 'macvlan', NULL, now())`)
	exec(`UPDATE servers.servers SET network_mode = 'custom', network_name = 'games', primary_allocation_id = 'alloc_1' WHERE id = 'srv_2'`)
	exec(`INSERT INTO infra.mounts (id, name, source_path, target_path, created_at) VALUES ('mnt_00000000000000000000000009', 'x', '/srv/x', '/opt/x', now())`)
	if _, err := p.DownTo(ctx, before); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != kept {
		t.Errorf("down changed the rows:\n%s\n%s", kept, got)
	}
	if got, want := text(`SELECT jsonb_agg(id)::text FROM infra.allocations`), `["alloc_2"]`; got != want {
		t.Errorf("allocations %s, want %s", got, want)
	}
	old("3", "mnt_00000000000000000000000003")

	if _, err := p.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	if got, want := text(servers), `[`+wantServer("1", "2, 2")+`, `+wantServer("2", "2, 2")+`, `+wantServer("3", "2, 2")+`]`; got != want {
		t.Errorf("servers after up again\n%s, want\n%s", got, want)
	}
	if got := text(nodes); got != wantNodes {
		t.Errorf("node defaults after up again %s, want %s", got, wantNodes)
	}
}
