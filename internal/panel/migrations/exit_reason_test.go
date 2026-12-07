package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0013 D6, D32(1) (TASK-0121): 00098 widens the last_exit_reason CHECK
// by network_guard_failed; Down maps such rows back to 'exited' and restores
// the old list, keeping every server row and every other reason.
func TestExitReasonNetworkGuardMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	// Every migration below 00098 first (a database already at 00091 or a
	// later reserved M6 number), so 00098 is applied in order, never as a
	// missing earlier migration.
	if _, err := provider.UpTo(ctx, 97); err != nil {
		t.Fatal(err)
	}
	if v, err := provider.GetDBVersion(ctx); err != nil || v >= 98 {
		t.Fatalf("version before 00098: %d %v", v, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_exit','exit','exit@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now());
 INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at)
 VALUES('node_exit','exit','http://127.0.0.1:18102',0,0,now());
 INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at,last_exit_reason)
 VALUES('srv_guard','guard','node_exit','usr_exit','halvo-test-server',512,50,1024,1,'ready','offline',1,now(),'killed'),
       ('srv_killed','killed','node_exit','usr_exit','halvo-test-server',512,50,1024,1,'ready','offline',1,now(),'killed')`); err != nil {
		t.Fatal(err)
	}
	const setGuard = `UPDATE servers.servers SET last_exit_reason='network_guard_failed' WHERE id='srv_guard'`
	if _, err := pool.Exec(ctx, setGuard); err == nil {
		t.Fatal("the CHECK before 00098 accepted network_guard_failed")
	}
	if _, err := provider.UpTo(ctx, 98); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, setGuard); err != nil {
		t.Fatalf("00098 refused network_guard_failed: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE servers.servers SET last_exit_reason='guard' WHERE id='srv_killed'`); err == nil {
		t.Fatal("00098 accepted an unknown reason")
	}
	if _, err := provider.DownTo(ctx, 97); err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	rows, err := pool.Query(ctx, `SELECT id, last_exit_reason FROM servers.servers WHERE node_id='node_exit'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, reason string
		if err := rows.Scan(&id, &reason); err != nil {
			t.Fatal(err)
		}
		reasons[id] = reason
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(reasons) != 2 || reasons["srv_guard"] != "exited" || reasons["srv_killed"] != "killed" {
		t.Fatalf("after down: %v", reasons)
	}
	if _, err := pool.Exec(ctx, setGuard); err == nil {
		t.Fatal("down kept network_guard_failed in the CHECK")
	}
	if _, err := provider.UpTo(ctx, 98); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
