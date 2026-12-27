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
	"github.com/halvo/halvo/internal/shared/ids"
)

// transferSelectionMigrationVersion derives the version from the file name, so
// a renumbering at merge time needs no test change.
func transferSelectionMigrationVersion(t *testing.T) int64 {
	t.Helper()
	names, err := fs.Glob(migrations.FS(), "*_transfer_backup_selection.sql")
	if err != nil || len(names) != 1 {
		t.Fatalf("transfer backup selection migration: %v %v", names, err)
	}
	v, err := strconv.ParseInt(strings.SplitN(path.Base(names[0]), "_", 2)[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The selection of a transfer is two nullable columns that belong together. A
// running panel of the previous version keeps inserting transfers without
// them, and going back keeps every transfer.
//
// Task: TASK-0552 AC-01
func TestMigrationTransferBackupSelection(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	database := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = database.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, database, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	version := transferSelectionMigrationVersion(t)
	before := version - 1
	if _, err := provider.UpTo(ctx, before); err != nil {
		t.Fatal(err)
	}
	insert := func() string {
		t.Helper()
		id := ids.New(ids.Transfer)
		if _, err := pool.Exec(ctx, `INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, created_at, finished_at)
 VALUES ($1, 'srv_initial', 'node_a', 'node_b', 'done', true, false, now(), now())`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO auth.users (id,username,email,password_hash,root_admin,created_at)
		VALUES ('usr_initial','initial','initial@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now());
		INSERT INTO infra.nodes (id,name,public_url,enrollment_epoch,hello_session,created_at)
		VALUES ('node_a','a','http://127.0.0.1:18100',0,0,now()), ('node_b','b','http://127.0.0.1:18101',0,0,now());
		INSERT INTO servers.servers (id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,
			provisioning,runtime_state,observed_generation,created_at)
		VALUES ('srv_initial','initial','node_b','usr_initial','halvo-test-server',512,50,1024,1,'ready','offline',1,now())`); err != nil {
		t.Fatal(err)
	}
	first := insert()
	if _, err := provider.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	insert() // as the previous version does
	var plain int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM servers.transfers WHERE take_backup_ids IS NULL AND drop_backup_ids IS NULL`).Scan(&plain); err != nil || plain != 2 {
		t.Fatalf("%d transfers without a selection: %v", plain, err)
	}
	for _, half := range []string{`take_backup_ids='{}'`, `drop_backup_ids='{}'`, `drop_backup_ids='{}', take_backup_ids=array_fill('x'::text, ARRAY[1001])`} {
		if _, err := pool.Exec(ctx, `UPDATE servers.transfers SET `+half); err == nil {
			t.Errorf("%s was accepted", half)
		} else if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%s: %v, want a check violation", half, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE servers.transfers SET take_backup_ids='{bkp_a}', drop_backup_ids='{bkp_b,bkp_c}' WHERE id=$1`, first); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, before); err != nil {
		t.Fatal(err)
	}
	var transfers, columns int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM servers.transfers),
 (SELECT count(*) FROM information_schema.columns WHERE table_schema='servers' AND table_name='transfers' AND column_name LIKE '%backup_ids')`).Scan(&transfers, &columns); err != nil || transfers != 2 || columns != 0 {
		t.Fatalf("after the way back: %d transfers, %d columns: %v", transfers, columns, err)
	}
	if _, err := provider.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
}
