package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func TestRestoreWarningsMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 51); err != nil {
		t.Fatal(err)
	}
	// Legacy rows deliberately omit every new D112 column.
	if _, err := pool.Exec(ctx, `INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_warning','warning','warning@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now());
 INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at)
 VALUES('node_warning','warning','http://127.0.0.1:18100',0,0,now());
 INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at)
 VALUES('srv_warning','warning','node_warning','usr_warning','halvo-test-server',512,50,1024,1,'ready','offline',1,now());
 INSERT INTO backups.targets(id,name,kind,created_at) VALUES('btgt_warning','warning','node_local',now());
 INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES('brepo_warning','srv_warning','srv_warning','warning','btgt_warning','node_warning','brepo_warning','fixture','fixture','fixture','ready',1073741824,now());
 INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,attempt_id,created_at)
 VALUES('bak_warning','brepo_warning','srv_warning','warning','succeeded',repeat('a',64),'bat_warning',now());
 INSERT INTO backups.restores(id,server_id,backup_id,mode,state,created_at)
 VALUES('rst_active','srv_warning','bak_warning','replace','running',now()-interval '2 minutes'),
       ('rst_latest','srv_warning','bak_warning','replace','succeeded',now()-interval '1 minute');
 UPDATE servers.servers SET restore_id='rst_active',restore_state='running' WHERE id='srv_warning'`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 52); err != nil {
		t.Fatal(err)
	}
	var latest string
	var unknown bool
	if err := pool.QueryRow(ctx, `SELECT latest_restore_id FROM servers.servers WHERE id='srv_warning'`).Scan(&latest); err != nil || latest != "rst_active" {
		t.Fatalf("active restore backfill: %s %v", latest, err)
	}
	if err := pool.QueryRow(ctx, `SELECT bool_and(skipped_absolute_symlinks IS NULL AND skipped_sample IS NULL) FROM backups.restores`).Scan(&unknown); err != nil || !unknown {
		t.Fatalf("legacy warnings changed: %t %v", unknown, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE backups.restores SET skipped_absolute_symlinks=4294967295,skipped_sample=ARRAY['world/link'] WHERE id='rst_latest'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE backups.restores SET skipped_absolute_symlinks=1,skipped_sample=ARRAY['one','two'] WHERE id='rst_latest'`); err == nil {
		t.Fatal("migration accepted a sample larger than the count")
	}
	if _, err := provider.DownTo(ctx, 51); err != nil {
		t.Fatal(err)
	}
	var columns, restores int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE (table_schema='backups' AND table_name='restores' AND column_name IN ('skipped_absolute_symlinks','skipped_sample')) OR (table_schema='servers' AND table_name='servers' AND column_name='latest_restore_id')`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("down left warning columns: %d %v", columns, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM backups.restores`).Scan(&restores); err != nil || restores != 2 {
		t.Fatalf("rollback lost restore history: %d %v", restores, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE servers.servers SET restore_id=NULL,restore_state=NULL WHERE id='srv_warning'`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 52); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT latest_restore_id FROM servers.servers WHERE id='srv_warning'`).Scan(&latest); err != nil || latest != "rst_latest" {
		t.Fatalf("completed restore backfill: %s %v", latest, err)
	}
	// The retained reference must not block the established server purge order.
	if _, err := pool.Exec(ctx, `DELETE FROM backups.restores WHERE server_id='srv_warning'`); err != nil {
		t.Fatal(err)
	}
	var cleared bool
	if err := pool.QueryRow(ctx, `SELECT latest_restore_id IS NULL FROM servers.servers WHERE id='srv_warning'`).Scan(&cleared); err != nil || !cleared {
		t.Fatalf("deleted history left a retained reference: %t %v", cleared, err)
	}
}
