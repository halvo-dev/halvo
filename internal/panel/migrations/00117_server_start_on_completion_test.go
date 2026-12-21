package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0533 AC-03
func TestMigrationServerStartOnCompletion(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	database := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = database.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, database, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 115); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO auth.users (id,username,email,password_hash,root_admin,created_at)
		VALUES ('usr_initial','initial','initial@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now());
		INSERT INTO infra.nodes (id,name,public_url,enrollment_epoch,hello_session,created_at)
		VALUES ('node_initial','initial','http://127.0.0.1:18100',0,0,now());
		INSERT INTO servers.servers (id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,
			provisioning,runtime_state,observed_generation,created_at)
		VALUES ('srv_initial','initial','node_initial','usr_initial','halvo-test-server',512,50,1024,1,'ready','offline',1,now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 117); err != nil {
		t.Fatal(err)
	}
	var flag bool
	if err := pool.QueryRow(ctx, `SELECT start_on_completion FROM servers.servers WHERE id='srv_initial'`).Scan(&flag); err != nil || flag {
		t.Fatalf("existing servers must default to manual start: %v, %v", flag, err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO servers.servers (id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,
			provisioning,runtime_state,observed_generation,created_at)
		VALUES ('srv_legacy','legacy','node_initial','usr_initial','halvo-test-server',512,50,1024,1,'ready','offline',1,now())
		RETURNING start_on_completion`).Scan(&flag); err != nil || flag {
		t.Fatalf("legacy insert must default to manual start: %v, %v", flag, err)
	}
}
