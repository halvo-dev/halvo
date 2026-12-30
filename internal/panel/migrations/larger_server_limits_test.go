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

// Migration 00151 is expand only: it changes no row, and the statements of the
// previous release keep working on the new schema, also on a server above its
// own bound. The new bounds hold in the database. Down brings the old bounds
// back and lowers what is above them, and up again is safe.
//
// Task: TASK-0745 AC-01
func TestLargerServerLimitsMigration(t *testing.T) {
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
	const (
		rows = `SELECT jsonb_build_array((SELECT jsonb_agg(to_jsonb(s) ORDER BY id) FROM servers.servers s),
 (SELECT jsonb_agg(to_jsonb(u) ORDER BY command_id) FROM servers.resource_updates u))::text`
		limits = `SELECT jsonb_build_array((SELECT jsonb_agg(jsonb_build_array(memory_mib, swap_mib) ORDER BY id) FROM servers.servers),
 (SELECT jsonb_agg(jsonb_build_array(memory_mib, swap_mib) ORDER BY command_id) FROM servers.resource_updates))::text`
	)
	tables := []string{"servers.servers", "servers.resource_updates"}
	bounds := func(when, highest, tooMuch string) {
		t.Helper()
		for _, table := range tables {
			for _, set := range []string{"memory_mib = 127", "memory_mib = " + tooMuch, "swap_mib = -2", "swap_mib = " + tooMuch} {
				_, err := pool.Exec(ctx, `UPDATE `+table+` SET `+set)
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
					t.Errorf("%s: %s %s: got %v, want SQLSTATE 23514", when, table, set, err)
				}
			}
			for _, set := range []string{"memory_mib = 128, swap_mib = -1", "memory_mib = " + highest + ", swap_mib = " + highest} {
				exec(`UPDATE ` + table + ` SET ` + set)
			}
		}
	}

	if _, err := p.UpTo(ctx, 150); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_1','owner','owner@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now())`)
	exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES('node_1','n','http://127.0.0.1:18102',0,0,now())`)
	for _, n := range []string{"1", "2"} {
		exec(`INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,swap_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at)
 VALUES($1,'s','node_1','usr_1','halvo-test-server',65536,65536,50,1024,1,'ready','offline',1,now())`, "srv_"+n)
		exec(`INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at) VALUES ($1, $2, 'node_1', 'update_resources', 2, 'pending', now(), now())`, "cmd_"+n, "srv_"+n)
		exec(`INSERT INTO servers.resource_updates (command_id, server_id, node_id, state, base_generation, new_generation,
 memory_mib, cpu_percent, disk_mib, unlimited_disk, unlimited_cpu, cpu_mode, dedicated_cores, jvm_mode, jvm_profile, jvm_extra_flags, requested_at)
 VALUES ($1, $2, 'node_1', 'pending', 1, 2, 1024, 50, 1024, false, false, 'shared', NULL, 'auto', NULL, '[]', now())`, "cmd_"+n, "srv_"+n)
	}
	bounds("before", "65536", "65537")
	before := text(rows)
	if _, err := p.UpTo(ctx, 151); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != before {
		t.Errorf("up changed existing rows:\n%s\n%s", before, got)
	}
	bounds("after up", "1048576", "1048577")
	// The previous release writes the state and other limits of such a server.
	exec(`UPDATE servers.servers SET runtime_state = 'running', observed_generation = 2 WHERE id = 'srv_1'`)
	exec(`UPDATE servers.servers SET memory_mib = 1024, swap_mib = 0, generation = 2 WHERE id = 'srv_2'`)

	if _, err := p.DownTo(ctx, 150); err != nil {
		t.Fatal(err)
	}
	if got, want := text(limits), `[[[65536, 65536], [1024, 0]], [[65536, 65536], [65536, 65536]]]`; got != want {
		t.Errorf("after down %s, want %s", got, want)
	}
	bounds("after down", "65536", "65537")
	if _, err := p.UpTo(ctx, 151); err != nil {
		t.Fatal(err)
	}
	bounds("after up again", "1048576", "1048577")
}
