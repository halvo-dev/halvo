package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0010 D47, D49, D55 (TASK-0093): 00082 is expand-only. A node of the
// previous release keeps its row (sftp_read_only false, never changed),
// the health tables accept only their bounded rows, and down removes
// everything it added without touching the node.
func TestLogsMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 80); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at)
		VALUES('node_legacy','legacy','http://127.0.0.1:18101',0,0,now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 82); err != nil {
		t.Fatal(err)
	}
	var ro bool
	var rev *int64
	if err := pool.QueryRow(ctx, `SELECT sftp_read_only, sftp_read_only_revision FROM infra.nodes WHERE id='node_legacy'`).Scan(&ro, &rev); err != nil || ro || rev != nil {
		t.Fatalf("legacy node: %v %v %v", ro, rev, err)
	}
	for _, bad := range []string{
		`INSERT INTO platform.health_results(check_id,status,message_key,checked_at) VALUES('database','fine','health.database.ok',now())`,
		`INSERT INTO platform.health_results(check_id,status,message_key,checked_at) VALUES('database','ok','Free text!',now())`,
		`INSERT INTO platform.health_results(check_id,status,message_key,details,checked_at) VALUES('database','ok','health.database.ok','{}',now())`,
		`INSERT INTO platform.health_token(token_sha256,created_at) VALUES('\x00',now())`,
		`INSERT INTO platform.health_token(singleton,token_sha256,created_at) VALUES(false,decode(repeat('00',32),'hex'),now())`,
	} {
		if _, err := pool.Exec(ctx, bad); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO platform.health_token(token_sha256,created_at) VALUES(decode(repeat('00',32),'hex'),now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 80); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM information_schema.tables WHERE table_schema='platform' AND table_name IN ('health_results','health_token'))
		+ (SELECT count(*) FROM information_schema.columns WHERE table_schema='infra' AND column_name IN ('sftp_read_only','sftp_read_only_revision','acked_revision','acked_epoch'))
		+ (SELECT count(*) FROM pg_indexes WHERE indexname='servers_dashboard')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("down left %d objects: %v", left, err)
	}
	var nodes int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM infra.nodes WHERE id='node_legacy'`).Scan(&nodes); err != nil || nodes != 1 {
		t.Fatalf("rollback lost the node: %d %v", nodes, err)
	}
}
