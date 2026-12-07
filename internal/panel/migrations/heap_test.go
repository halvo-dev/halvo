package migrations_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0004 AC-31 (D18): migration 00026 rewrites {{server.memory_mib}} to
// {{server.heap_mib}} in imported eggs (PTDL_v1, PTDL_v2, PLCN_v3), bumps
// their version and the generation of their servers, leaves native eggs
// unchanged, and changes nothing more when it runs again (expand-only:
// nothing is dropped, 00025 only adds).
// AC: SPEC-0004 AC-31
func TestEggHeapMigration(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 25); err != nil {
		t.Fatal(err)
	}
	def := format.TestServer()
	def.Startup[0].Argv = []string{"/halvo-test-server", "-Xmx{{server.memory_mib}}M"}
	canon, err := format.Canonical(def)
	if err != nil {
		t.Fatal(err)
	}
	lit := "'" + strings.ReplaceAll(string(canon), "'", "''") + "'"
	seed := `
INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at)
VALUES ('usr_01m834d12we2e8b2v8d8353hcz', 'heapowner', 'o@example.test', '$argon2id$v=19$m=65536,t=3,p=4$x$y', false, now());
INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ('node_01m834d12we2e8b2v8d8353hcz', 'heapnode', 'http://127.0.0.1:18100', 0, 0, now());
INSERT INTO eggs.eggs (id, version, definition, source_format, source_sha256, source_imported_at, created_at, updated_at) VALUES
 ('egg_01m834d12we2e8b2v8d8353hc1', 1, ` + lit + `, 'PTDL_v2', repeat('a', 64), now(), now(), now()),
 ('egg_01m834d12we2e8b2v8d8353hc2', 3, ` + lit + `, 'PLCN_v3', repeat('b', 64), now(), now(), now()),
 ('egg_01m834d12we2e8b2v8d8353hc3', 1, ` + lit + `, 'halvo.egg/v1', repeat('c', 64), now(), now(), now());
INSERT INTO eggs.eggs (id, version, definition, created_at, updated_at) VALUES ('egg_01m834d12we2e8b2v8d8353hc4', 1, ` + lit + `, now(), now());
INSERT INTO servers.servers (id, name, node_id, owner_id, egg, egg_id, memory_mib, cpu_percent, disk_mib, generation,
                             provisioning, runtime_state, observed_generation, created_at) VALUES
 ('srv_01m834d12we2e8b2v8d8353hc1', 'a', 'node_01m834d12we2e8b2v8d8353hcz', 'usr_01m834d12we2e8b2v8d8353hcz', 'egg_id', 'egg_01m834d12we2e8b2v8d8353hc1', 1024, 100, 1024, 4, 'ready', 'offline', 1, now()),
 ('srv_01m834d12we2e8b2v8d8353hc3', 'c', 'node_01m834d12we2e8b2v8d8353hcz', 'usr_01m834d12we2e8b2v8d8353hcz', 'egg_id', 'egg_01m834d12we2e8b2v8d8353hc3', 1024, 100, 1024, 4, 'ready', 'offline', 1, now());`
	if _, err := pool.Exec(ctx, seed); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		var out strings.Builder
		rows, err := pool.Query(ctx, `SELECT id || ':' || version || ':' || (definition::text LIKE '%server.heap_mib%')::text FROM eggs.eggs
			UNION ALL SELECT id || ':' || generation FROM servers.servers ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out.WriteString(s + " ")
		}
		return out.String()
	}
	if _, err := provider.UpTo(ctx, 26); err != nil {
		t.Fatal(err)
	}
	want := "egg_01m834d12we2e8b2v8d8353hc1:2:true egg_01m834d12we2e8b2v8d8353hc2:4:true egg_01m834d12we2e8b2v8d8353hc3:1:false " +
		"egg_01m834d12we2e8b2v8d8353hc4:1:false srv_01m834d12we2e8b2v8d8353hc1:5 srv_01m834d12we2e8b2v8d8353hc3:4 "
	if got := state(); got != want {
		t.Fatalf("after 00026:\n got %s\nwant %s", got, want)
	}
	var stored []byte
	_ = pool.QueryRow(ctx, "SELECT definition FROM eggs.eggs WHERE id = 'egg_01m834d12we2e8b2v8d8353hc1'").Scan(&stored)
	back, errs, err := format.DecodeJSON(stored)
	if err != nil || len(errs) > 0 || back.Startup[0].Argv[1] != "-Xmx{{server.heap_mib}}M" || len(format.Validate(back)) > 0 {
		t.Fatalf("rewritten egg: %v %v %v", err, errs, back.Startup[0].Argv)
	}
	// Running it again changes nothing more.
	if _, err := provider.DownTo(ctx, 25); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 26); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != want {
		t.Fatalf("second run changed it:\n got %s\nwant %s", got, want)
	}
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
}
