package migrations_test

import (
	"errors"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// pendingStartMigrationVersion derives the version from the file name, so a
// renumbering at merge time needs no test change.
func pendingStartMigrationVersion(t *testing.T) int64 {
	t.Helper()
	names, err := fs.Glob(migrations.FS(), "*_server_pending_start.sql")
	if err != nil || len(names) != 1 {
		t.Fatalf("pending start migration: %v %v", names, err)
	}
	v, err := strconv.ParseInt(strings.SplitN(path.Base(names[0]), "_", 2)[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The waiting start of a server is two nullable columns. No server has one
// after the migration, a running panel of the previous version keeps writing
// servers without them, and going back keeps every server.
//
// Task: TASK-0653 AC-01
func TestMigrationServerPendingStart(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	database := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = database.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, database, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	version := pendingStartMigrationVersion(t)
	before := version - 1
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	insert := func(id string) {
		t.Helper()
		must(exec(`INSERT INTO servers.servers (id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,
	provisioning,runtime_state,observed_generation,created_at)
VALUES ($1,'s','node_a','usr_a','halvo-test-server',512,50,1024,1,'ready','offline',1,now())`, id))
	}
	_, err = provider.UpTo(ctx, before)
	must(err)
	must(exec(`INSERT INTO auth.users (id,username,email,password_hash,root_admin,created_at)
VALUES ('usr_a','owner','owner@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now())`))
	must(exec(`INSERT INTO infra.nodes (id,name,public_url,enrollment_epoch,hello_session,created_at)
VALUES ('node_a','a','http://127.0.0.1:18100',0,0,now())`))
	insert("srv_1")
	_, err = provider.UpTo(ctx, version)
	must(err)
	insert("srv_2") // as the previous version does
	var none int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM servers.servers WHERE pending_start IS NULL AND pending_start_at IS NULL`).Scan(&none))
	if none != 2 {
		t.Fatalf("%d servers without a waiting start, want 2", none)
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](exec(`UPDATE servers.servers SET pending_start='schedule'`)); !ok || pgErr.Code != "23514" {
		t.Errorf("an unknown reason: %v, want a check violation", pgErr)
	}
	must(exec(`UPDATE servers.servers SET pending_start='crash_backoff', pending_start_at=now() WHERE id='srv_1'`))
	must(exec(`UPDATE servers.servers SET pending_start='host_restart' WHERE id='srv_2'`))
	// The previous version changes the state and does not know the columns.
	must(exec(`UPDATE servers.servers SET runtime_state='running'`))
	_, err = provider.DownTo(ctx, before)
	must(err)
	var servers, columns int
	must(pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM servers.servers),
	(SELECT count(*) FROM information_schema.columns WHERE table_schema='servers' AND table_name='servers' AND column_name LIKE 'pending_start%')`).Scan(&servers, &columns))
	if servers != 2 || columns != 0 {
		t.Fatalf("after the way back: %d servers, %d columns", servers, columns)
	}
	_, err = provider.UpTo(ctx, version)
	must(err)
}
