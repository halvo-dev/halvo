package migrations_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Migration 00122 is expand only: existing eggs and servers stay as they
// are, the previous release can delete one that has an icon, the bounds of
// the API hold in the database, and down and up again are safe.
//
// Task: TASK-0571
func TestIconsMigration(t *testing.T) {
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
	const insertEgg = `INSERT INTO eggs.eggs(id,version,definition,created_at,updated_at) VALUES($1,1,'{"name":"x"}',now(),now())`
	const rows = `SELECT jsonb_build_array((SELECT jsonb_agg(to_jsonb(e)) FROM eggs.eggs e), (SELECT jsonb_agg(to_jsonb(s)) FROM servers.servers s))::text`
	if _, err := p.UpTo(ctx, 121); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_1','owner','owner@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now())`)
	exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES('node_1','n','http://127.0.0.1:18102',0,0,now())`)
	exec(insertEgg, "egg_1")
	exec(`INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at)
 VALUES('srv_1','s','node_1','usr_1','halvo-test-server',512,50,1024,1,'ready','offline',1,now())`)
	before := text(rows)

	if _, err := p.UpTo(ctx, 122); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != before {
		t.Errorf("up changed existing rows:\n%s\n%s", before, got)
	}
	const (
		eggIcon    = `INSERT INTO eggs.egg_icons(egg_id,png,sha256,width,height,updated_at) VALUES($1,$2,$3,$4,$5,now())`
		serverIcon = `INSERT INTO servers.server_icons(server_id,png,sha256,width,height,updated_at) VALUES($1,$2,$3,$4,$5,now())`
	)
	png, sum := make([]byte, 1<<20), make([]byte, 32)
	for sql, id := range map[string]string{eggIcon: "egg_1", serverIcon: "srv_1"} {
		for name, bad := range map[string]struct {
			code string
			args []any
		}{
			"over 1 MiB":    {"23514", []any{id, append(bytes.Clone(png), 0), sum, 1, 1}},
			"empty":         {"23514", []any{id, []byte{}, sum, 1, 1}},
			"short sha256":  {"23514", []any{id, png, sum[:31], 1, 1}},
			"too wide":      {"23514", []any{id, png, sum, 513, 1}},
			"no height":     {"23514", []any{id, png, sum, 1, 0}},
			"unknown owner": {"23503", []any{id + "x", png, sum, 1, 1}},
		} {
			_, err := pool.Exec(ctx, sql, bad.args...)
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != bad.code {
				t.Errorf("%s %s: got %v, want SQLSTATE %s", id, name, err, bad.code)
			}
		}
		exec(sql, id, png, sum, 512, 512)
	}
	// The statements of the previous release know no icon.
	exec(`DELETE FROM servers.servers WHERE id = 'srv_1'`)
	exec(`DELETE FROM eggs.eggs WHERE id = 'egg_1'`)
	const left = `SELECT ((SELECT count(*) FROM eggs.egg_icons) + (SELECT count(*) FROM servers.server_icons))::text`
	if n := text(left); n != "0" {
		t.Errorf("%s icons without their egg or server", n)
	}

	exec(insertEgg, "egg_2")
	exec(eggIcon, "egg_2", png, sum, 1, 1)
	kept := text(rows)
	if _, err := p.DownTo(ctx, 121); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != kept {
		t.Errorf("down changed the eggs:\n%s\n%s", kept, got)
	}
	if n := text(`SELECT count(*)::text FROM information_schema.tables WHERE table_name IN ('egg_icons', 'server_icons')`); n != "0" {
		t.Errorf("down left %s tables", n)
	}
	if _, err := p.UpTo(ctx, 122); err != nil {
		t.Fatal(err)
	}
	if n := text(left); n != "0" {
		t.Errorf("%s icons after up again", n)
	}
}
