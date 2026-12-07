package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// R1/R4: preserve the exact identity the pre-D58 url.Parse + Scheme/Host
// response gave an enrolled daemon, while separately binding legacy passkeys.
func TestPublicOriginMigrationPreservesLegacyIdentity(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 107); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO platform.settings(key,value,updated_at) VALUES('app.public_url','"HTTPS://Panel.Example.com:443/"',now());
 INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,public_key,enrolled_at,created_at) VALUES('node_01m834d12we2e8b2v8d8353hcz','legacy','https://node.example.com',1,0,decode(repeat('01',32),'hex'),now(),now());
 INSERT INTO auth.users(id,username,email,root_admin,setup_pending,created_at) VALUES('usr_01m834d12we2e8b2v8d8353hcz','legacy','legacy@example.com',true,true,now());
 INSERT INTO auth.passkeys(id,user_id,credential_id,public_key,sign_count,backup_eligible,backup_state,aaguid,name,created_at) VALUES('pk_01m834d12we2e8b2v8d8353hcz','usr_01m834d12we2e8b2v8d8353hcz','\x01','\x01',0,false,false,decode(repeat('00',16),'hex'),'Legacy',now())`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := provider.UpTo(ctx, 108); err != nil {
			t.Fatal(err)
		}
		var identity, rp string
		var capable bool
		if err := pool.QueryRow(ctx, `SELECT enrolled_panel_origin,supports_panel_origins FROM infra.nodes WHERE name='legacy'`).Scan(&identity, &capable); err != nil {
			t.Fatal(err)
		}
		if identity != "https://Panel.Example.com:443" || capable {
			t.Fatalf("legacy Hello identity/capability = %q/%v", identity, capable)
		}
		if err := pool.QueryRow(ctx, `SELECT rp_id FROM auth.passkeys`).Scan(&rp); err != nil || rp != "panel.example.com" {
			t.Fatalf("legacy RP ID = %q, %v", rp, err)
		}
		if i == 0 {
			if _, err := provider.DownTo(ctx, 107); err != nil {
				t.Fatal(err)
			}
		}
	}
}
