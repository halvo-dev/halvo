package migrations_test

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// preAllocations is the last migration before SPEC-0005's 00041 in this
// tree (00040 is TASK-0042's and lands first, D61).
const preAllocations = 27

// AC-56 (SPEC-0005 D36, D61): 00041 on a fresh database and as an upgrade
// from the integration state before it; expand only (the SPEC-0004 server
// INSERT still works, existing servers get no allocation, the read schema of
// suspension and deletion exists with its constraint); goose runs in order
// only.
// AC: SPEC-0005 AC-56
func TestAllocationsMigration(t *testing.T) {
	ctx := context.Background()
	// Fresh: every migration in one run.
	fresh := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	if err := migrations.Apply(ctx, fresh, nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := fresh.QueryRow(ctx, "SELECT count(*) FROM infra.allocations").Scan(&n); err != nil || n != 0 {
		t.Fatalf("fresh: %d %v", n, err)
	}

	// Upgrade from the state before 00041 with SPEC-0004 data.
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, preAllocations); err != nil {
		t.Fatal(err)
	}
	const before = `
INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at)
VALUES ('usr_01m834d12we2e8b2v8d8353hcz', 'owner', 'owner@example.test', '$argon2id$v=19$m=65536,t=3,p=4$x$y', false, now());
INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ('node_01m834d12we2e8b2v8d8353hcz', 'n', 'http://127.0.0.1:18100', 0, 0, now());
INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation, provisioning,
                             runtime_state, observed_generation, created_at)
VALUES ('srv_01m834d12we2e8b2v8d8353hcz', 's', 'node_01m834d12we2e8b2v8d8353hcz', 'usr_01m834d12we2e8b2v8d8353hcz',
        'halvo-test-server', 512, 50, 1024, 1, 'ready', 'offline', 1, now());`
	if _, err := pool.Exec(ctx, before); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	var primary *string
	var limit *int32
	var force bool
	var suspended, deletion *string
	if err := pool.QueryRow(ctx, `SELECT primary_allocation_id, allocation_limit, force_outgoing_ip, suspended_at::text, deletion_state
		FROM servers.servers`).Scan(&primary, &limit, &force, &suspended, &deletion); err != nil {
		t.Fatal(err)
	}
	if primary != nil || limit != nil || force || suspended != nil || deletion != nil {
		t.Fatal("an existing server got network or lifecycle state")
	}
	var enabled bool
	if err := pool.QueryRow(ctx, "SELECT auto_allocation_enabled FROM infra.nodes").Scan(&enabled); err != nil || enabled {
		t.Fatalf("auto allocation default: %v %v", enabled, err)
	}
	// Expand only: the SPEC-0004 INSERT of a server still works.
	if _, err := pool.Exec(ctx, `INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation,
		provisioning, runtime_state, observed_generation, created_at, unlimited_disk, unlimited_cpu, cpu_mode, jvm_mode, jvm_extra_flags)
		VALUES ('srv_01m834d12we2e8b2v8d8353hda', 'late', 'node_01m834d12we2e8b2v8d8353hcz', 'usr_01m834d12we2e8b2v8d8353hcz',
		'halvo-test-server', 512, 50, 1024, 1, 'ready', 'offline', 1, now(), false, false, 'shared', 'auto', '[]')`); err != nil {
		t.Fatal(err)
	}
	// The read schema's constraint: failed needs an error code.
	_, err = pool.Exec(ctx, "UPDATE servers.servers SET deletion_state = 'failed' WHERE id = 'srv_01m834d12we2e8b2v8d8353hcz'")
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23514" {
		t.Fatalf("deletion_state failed without a code: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE servers.servers SET deletion_state = 'failed', deletion_error_code = 'runtime_failed' WHERE id = 'srv_01m834d12we2e8b2v8d8353hcz'"); err != nil {
		t.Fatal(err)
	}
	// Down and up again (self-update rollback of 00041).
	if _, err := provider.DownTo(ctx, preAllocations); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
}

// AC-56 (D61): goose runs in order only: a migration with a lower version
// than the applied ones (00040 merged after 00041) fails instead of being
// applied out of order.
// AC: SPEC-0005 AC-56
func TestMigrationsInOrderOnly(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	mig := func(sql string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("-- +goose Up\n" + sql + "\n-- +goose Down\nSELECT 1;\n")}
	}
	later := fstest.MapFS{"00041_b.sql": mig("CREATE TABLE b (x int);")}
	open := func(f fs.FS) *goose.Provider {
		p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, f, goose.WithTableName("order_test_version"), goose.WithDisableGlobalRegistry(true))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, err := open(later).Up(ctx); err != nil {
		t.Fatal(err)
	}
	both := fstest.MapFS{"00040_a.sql": mig("CREATE TABLE a (x int);"), "00041_b.sql": later["00041_b.sql"]}
	_, err := open(both).Up(ctx)
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("an out-of-order migration was applied: %v", err)
	}
}
