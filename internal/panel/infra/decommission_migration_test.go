package infra_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// TASK-0218 (SPEC-0006 D114): 00109 on a populated database keeps every
// existing node as it was, allows a keyless enrolled node only while it is
// decommissioned, accepts the node_lost cleanup result, and goes down and
// up again.
// TASK-0218 AC-04
func TestNodeDecommissionMigration(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 108); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,public_key,enrolled_at,created_at)
 VALUES('node_01m834d12we2e8b2v8d8353hcz','enrolled','https://a.example.com',3,7,decode(repeat('01',32),'hex'),now(),now());
 INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at)
 VALUES('node_01m834d12we2e8b2v8d8353hd0','pending','https://b.example.com',0,0,now())`); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, err := provider.UpTo(ctx, 109); err != nil {
			t.Fatal(err)
		}
		var epoch, hello int64
		var keyed, decommissioned bool
		if err := pool.QueryRow(ctx, `SELECT enrollment_epoch, hello_session, public_key IS NOT NULL, decommissioned_at IS NOT NULL FROM infra.nodes WHERE name='enrolled'`).
			Scan(&epoch, &hello, &keyed, &decommissioned); err != nil {
			t.Fatal(err)
		}
		if epoch != 3 || hello != 7 || !keyed || decommissioned {
			t.Fatalf("enrolled node changed: epoch %d hello %d keyed %v decommissioned %v", epoch, hello, keyed, decommissioned)
		}
		if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET public_key=NULL WHERE name='enrolled'`); err == nil {
			t.Fatal("a keyless enrolled node without decommission was accepted")
		}
		if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET public_key=decode(repeat('02',32),'hex') WHERE name='pending'`); err == nil {
			t.Fatal("a keyed node in epoch 0 was accepted")
		}
		var def string
		if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname='transfer_cleanups_result_check'`).Scan(&def); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(def, "node_lost") {
			t.Fatalf("result check %s", def)
		}
		if i == 0 {
			if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET enrollment_epoch=4, public_key=NULL, decommissioned_at=now() WHERE name='enrolled'`); err != nil {
				t.Fatalf("decommission fence refused: %v", err)
			}
			if _, err := pool.Exec(ctx, `UPDATE infra.nodes SET enrollment_epoch=3, public_key=decode(repeat('01',32),'hex'), decommissioned_at=NULL WHERE name='enrolled'`); err != nil {
				t.Fatal(err)
			}
			if _, err := provider.DownTo(ctx, 108); err != nil {
				t.Fatal(err)
			}
		}
	}
}
