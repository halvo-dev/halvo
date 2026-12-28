package migrations_test

import (
	"context"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The migration only adds a reason: rows and the other reasons stay, an unknown
// reason is refused before and after. Down turns the new reason into
// check_failed and keeps the time.
//
// Task: TASK-0663 AC-02
func TestMigrationSnapshotDamaged(t *testing.T) {
	ctx := context.Background()
	names, err := fs.Glob(migrations.FS(), "*_snapshot_damaged.sql")
	if err != nil || len(names) != 1 {
		t.Fatal(names, err)
	}
	version, err := strconv.ParseInt(strings.SplitN(names[0], "_", 2)[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	set := func(id, reason string) error {
		_, err := pool.Exec(ctx, `UPDATE backups.repositories SET integrity_refused_at='2026-12-01T00:00:00Z',integrity_refusal=$2 WHERE id=$1`, id, reason)
		return err
	}
	state := func(want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT string_agg(id||'='||coalesce(integrity_refusal,'none')||coalesce('@'||extract(epoch FROM integrity_refused_at)::bigint,''),' ' ORDER BY id) FROM backups.repositories`).Scan(&got); err != nil || got != want {
			t.Fatalf("%q, want %q (%v)", got, want, err)
		}
	}
	if _, err := p.UpTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES('node_1','n','http://127.0.0.1:18102',0,0,now())`,
		`INSERT INTO backups.targets(id,name,kind,created_at) VALUES('btg_1','t','node_local',now())`,
		`INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 SELECT id,'srv_'||id,'s','btg_1','node_1',id,'\x00',id,'\x00','ready',1,now() FROM unnest(ARRAY['brp_1','brp_2']) AS id`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := set("brp_1", "read_data_failed"); err != nil {
		t.Fatal(err)
	}
	if set("brp_2", "snapshot_damaged") == nil {
		t.Fatal("the old schema takes the new reason")
	}
	state("brp_1=read_data_failed@1796083200 brp_2=none")
	for range 2 {
		if _, err := p.UpTo(ctx, version); err != nil {
			t.Fatal(err)
		}
		state("brp_1=read_data_failed@1796083200 brp_2=none")
		for _, reason := range []string{"snapshot_missing", "check_failed", "read_data_failed", "snapshot_damaged"} {
			if err := set("brp_2", reason); err != nil {
				t.Fatal(err)
			}
		}
		if set("brp_2", "other") == nil {
			t.Fatal("an unknown reason is accepted")
		}
		if _, err := p.DownTo(ctx, version-1); err != nil {
			t.Fatal(err)
		}
		state("brp_1=read_data_failed@1796083200 brp_2=check_failed@1796083200")
		if set("brp_2", "snapshot_damaged") == nil {
			t.Fatal("down keeps the new reason")
		}
		if _, err := pool.Exec(ctx, `UPDATE backups.repositories SET integrity_refused_at=NULL,integrity_refusal=NULL WHERE id='brp_2'`); err != nil {
			t.Fatal(err)
		}
	}
}
