package auth_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Review L6: 00070 goes down and up again after an event with one of its
// new subject types (activity is append-only, so the widened CHECK stays).
func TestAuthStatesMigrationDownAfterNewSubjects(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	u := p.CreateUser("downmigrator", false)
	acting := mustAuthenticate(t, p, enterSudo(t, p, mustAuthenticate(t, p, loginAs(t, p, u, false).Token), u.Password).Token)
	victim := mustAuthenticate(t, p, loginAs(t, p, u, false).Token)
	if _, err := p.App.Auth.RevokeSession(ctx, acting, victim.PublicID, testClient); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM activity.event_subjects WHERE subject_type = 'session'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d session subjects (%v)", n, err)
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 69); err != nil {
		t.Fatalf("down to 00069: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// Cross-review rv0082: 00072 goes down (dropping the passkey tables and the
// handle column) and up again with passkey data present.
func TestPasskeyMigrationRoundtrip(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	u := p.CreateUser("pk-migrator", false)
	if _, err := pool.Exec(ctx, `UPDATE auth.users SET webauthn_handle = $2 WHERE id = $1`, u.ID, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.passkeys (id, user_id, credential_id, public_key, sign_count, backup_eligible, backup_state, aaguid, name, created_at)
		VALUES ($1, $2, '\x01', '\x01', 0, false, false, $3, 'Key', now())`, ids.New(ids.Passkey), u.ID, make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 71); err != nil {
		t.Fatalf("down to 00071: %v", err)
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('auth.passkeys') IS NULL AND to_regclass('auth.webauthn_challenges') IS NULL
		AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'auth' AND table_name = 'users' AND column_name = 'webauthn_handle')`).Scan(&gone); err != nil || !gone {
		t.Fatalf("down left passkey schema: %v %v", gone, err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// TASK-0083: 00073 goes down (dropping the identity tables and restoring
// the setup_pending CHECK, an identity-created account becomes
// setup_pending) and up again with identity data present.
func TestIdentityMigrationRoundtrip(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	u := p.CreateUser("idp-migrator", false)
	idp := ids.New(ids.IdentityProvider)
	if _, err := pool.Exec(ctx, `INSERT INTO auth.identity_providers (id, kind, name, created_at, updated_at) VALUES ($1, 'steam', 'Steam', now(), now())`, idp); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, created_at)
		VALUES ($1, $2, $3, 'steamcommunity.com', '76561197960287930', now())`, ids.New(ids.Identity), u.ID, idp); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at, setup_pending)
		VALUES ($1, 'idp-only', 'idp-only@example.test', NULL, false, now(), false)`, ids.New(ids.User)); err != nil {
		t.Fatalf("an identity account without setup_pending: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.steam_nonces (nonce, expires_at) VALUES ('2026-11-26T00:00:00Zabcdef', now())`); err != nil {
		t.Fatal(err)
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 72); err != nil {
		t.Fatalf("down to 00072: %v", err)
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('auth.identity_providers') IS NULL AND to_regclass('auth.identities') IS NULL
		AND to_regclass('auth.oauth_states') IS NULL AND to_regclass('auth.steam_nonces') IS NULL
		AND (SELECT setup_pending FROM auth.users WHERE username = 'idp-only')`).Scan(&gone); err != nil || !gone {
		t.Fatalf("down left identity schema or a passwordless non-pending account: %v %v", gone, err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// TASK-0085 (D96): 00075 goes down (the preferences, change windows and
// email-change tickets go, the two foreign keys lose ON DELETE CASCADE)
// and up again with account data present.
func TestAccountMigrationRoundtrip(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	u := p.CreateUser("account-migrator", false)
	for _, q := range []string{
		`INSERT INTO auth.account_preferences (user_id, timezone, security_notices, updated_at) VALUES ($1, 'Europe/Berlin', false, now())`,
		`INSERT INTO auth.account_changes (user_id, kind, created_at) VALUES ($1, 'username', now())`,
		`INSERT INTO auth.tickets (id, purpose, user_id, auth_version, token_sha256, target_email, created_at, expires_at)
			VALUES ('tkt_00000000000000000000000000', 'email_change', $1, 1, sha256('t'::bytea), 'new@example.test', now(), now() + interval '1 day')`,
	} {
		if _, err := pool.Exec(ctx, q, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.tickets (id, purpose, user_id, auth_version, token_sha256, created_at, expires_at)
		VALUES ('tkt_00000000000000000000000001', 'email_change', $1, 1, sha256('u'::bytea), now(), now() + interval '1 day')`, u.ID); err == nil {
		t.Fatal("an email_change ticket without a target was stored")
	}
	deleteRules := func() string {
		t.Helper()
		var rules string
		if err := pool.QueryRow(ctx, `SELECT string_agg(conname || '=' || confdeltype::text, ',' ORDER BY conname) FROM pg_constraint
			WHERE conname IN ('idempotency_keys_caller_id_fkey', 'downloads_user_id_fkey')`).Scan(&rules); err != nil {
			t.Fatal(err)
		}
		return rules
	}
	if got := deleteRules(); got != "downloads_user_id_fkey=c,idempotency_keys_caller_id_fkey=c" {
		t.Fatalf("delete rules %s", got)
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 74); err != nil {
		t.Fatalf("down to 00074: %v", err)
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('auth.account_preferences') IS NULL AND to_regclass('auth.account_changes') IS NULL
		AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'auth' AND table_name = 'tickets' AND column_name = 'target_email')
		AND NOT EXISTS (SELECT 1 FROM auth.tickets WHERE purpose = 'email_change')`).Scan(&gone); err != nil || !gone {
		t.Fatalf("00075 left state behind (%v)", err)
	}
	if got := deleteRules(); got != "downloads_user_id_fkey=a,idempotency_keys_caller_id_fkey=a" {
		t.Fatalf("delete rules after down %s", got)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := deleteRules(); got != "downloads_user_id_fkey=c,idempotency_keys_caller_id_fkey=c" {
		t.Fatalf("delete rules after up %s", got)
	}
}

// TASK-0155 (SPEC-0010 D47): 00080 goes down (the suspension columns and
// their CHECK go) and up again with a suspended user present; the CHECK
// refuses a suspension without an actor and an actor of another form.
func TestUserAdminMigrationRoundtrip(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	u := p.CreateUser("suspension-migrator", false)
	for _, bad := range []string{
		`UPDATE auth.users SET suspended_at = now() WHERE id = $1`,
		`UPDATE auth.users SET suspended_by = 'system' WHERE id = $1`,
		`UPDATE auth.users SET suspended_at = now(), suspended_by = 'somebody' WHERE id = $1`,
	} {
		if _, err := pool.Exec(ctx, bad, u.ID); err == nil {
			t.Fatalf("stored: %s", bad)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 79); err != nil {
		t.Fatalf("down to 00079: %v", err)
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'auth' AND table_name = 'users'
		AND column_name IN ('suspended_at', 'suspended_by'))`).Scan(&gone); err != nil || !gone {
		t.Fatalf("00080 left state behind (%v)", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE auth.users SET suspended_at = now(), suspended_by = $2 WHERE id = $1`, u.ID, u.ID); err != nil {
		t.Fatal(err)
	}
}
