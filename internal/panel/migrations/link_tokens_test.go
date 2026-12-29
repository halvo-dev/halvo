package migrations_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Migration 00141 is expand only: a new schema and triggers that leave the
// statements of the previous release working. The bounds of a link hold in the
// database, the links of a revoked or deleted user end and keep their rows, and
// down and up again are safe.
//
// Task: TASK-0615 AC-04 AC-05
func TestLinkTokensMigration(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	const version = 141
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	must := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	user := func(id string) {
		t.Helper()
		must(`INSERT INTO auth.users (id, username, email, root_admin, created_at) VALUES ($1, $1, $1 || '@example.test', false, now())`, id)
	}
	link := func(id, user string) {
		t.Helper()
		must(`INSERT INTO linktokens.link_tokens (command_id, token_sha256, node_id, epoch, server_id, user_id, owner_id, operation, path, replace, backup_id, download_jti, auth_version, grant_generation, created_at, expires_at)
 VALUES ($1, sha256($1::text::bytea), 'node_1', 1, 'srv_1', $2, 'usr_owner', 'file_upload', '.', true, '', '', 1, 1, now(), now() + interval '15 minutes')`, id, user)
	}
	links := func(want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT coalesce(string_agg(command_id || ' ' || state, ' ' ORDER BY command_id), '') FROM linktokens.link_tokens`).Scan(&got); err != nil || got != want {
			t.Fatalf("%q, %v; want %q", got, err, want)
		}
	}
	if _, err := p.UpTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	user("usr_1")
	if _, err := p.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	user("usr_2")
	link("cmd_1", "usr_1")
	link("cmd_2", "usr_2")

	const ok = ""
	for set, code := range map[string]string{
		"token_sha256 = 'short'":                          "23514",
		"token_sha256 = NULL":                             "23502",
		"token_sha256 = sha256('cmd_2')":                  "23505",
		"operation = 'file_delete'":                       "23514",
		"operation = 'file_download'":                     "23514", // may not replace
		"operation = 'file_download', replace = false":    ok,
		"operation = 'backup_download'":                   "23514",
		"path = ''":                                       "23514",
		"path = repeat('a', 4096)":                        ok,
		"path = repeat('a', 4097)":                        "23514",
		"backup_id = 'bkp_1'":                             "23514",
		"download_jti = 'jti'":                            "23514",
		"auth_version = 0":                                "23514",
		"grant_generation = 0":                            "23514",
		"state = 'used'":                                  "23514",
		"state = 'active'":                                ok,
		"state = 'ended'":                                 ok,
		"state = 'ended', error_code = 'not_found'":       "23514",
		"owner_id = NULL":                                 "23502",
		"state = 'refused'":                               "23514",
		"state = 'refused', error_code = 'not_found'":     ok,
		"error_code = 'not_found'":                        "23514",
		"expires_at = created_at":                         "23514",
		"expires_at = created_at + interval '16 minutes'": "23514",
		"operation = 'backup_download', path = '', replace = false, backup_id = 'bkp_1'":                       "23514",
		"operation = 'backup_download', path = '', replace = false, backup_id = 'bkp_1', download_jti = 'jti'": ok,
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, `UPDATE linktokens.link_tokens SET `+set+` WHERE command_id = 'cmd_1'`)
		got := ok
		if pgErr, is := errors.AsType[*pgconn.PgError](err); is {
			got = pgErr.Code
		}
		if got != code || err != nil && got == ok {
			t.Errorf("%s: got %v, want SQLSTATE %q", set, err, code)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}

	must(`UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = 'usr_1'`)
	links("cmd_1 ended cmd_2 pending")
	must(`DELETE FROM auth.users WHERE id = 'usr_2'`)
	links("cmd_1 ended cmd_2 ended")

	if _, err := p.DownTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	must(`UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = 'usr_1'`)
	must(`DELETE FROM auth.users WHERE id = 'usr_1'`)
	if _, err := p.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	links("")
}

// With two logins the previous release still serves with the runtime login
// between the migrations and the grants: a revocation and a deletion work the
// whole time. The functions behind the triggers that make this possible look
// only into their own schema, and nobody but their owner may call them.
//
// Task: TASK-0615 AC-04
func TestLinkTokensTriggersWorkBeforeTheGrants(t *testing.T) {
	ctx := t.Context()
	runtimeURL, ownerURL := paneltest.TwoLoginDatabaseURL(t)
	runtime, owner := paneltest.PoolFor(t, runtimeURL), paneltest.PoolFor(t, ownerURL)
	sqlDB := stdlib.OpenDBFromPool(owner)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	const version = 141
	if _, err := p.DownTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"usr_1", "usr_2"} {
		if _, err := owner.Exec(ctx, `INSERT INTO auth.users (id, username, email, root_admin, created_at) VALUES ($1, $1, $1 || '@example.test', false, now())`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(ctx, `INSERT INTO linktokens.link_tokens (command_id, token_sha256, node_id, epoch, server_id, user_id, owner_id, operation, path, replace, backup_id, download_jti, auth_version, grant_generation, created_at, expires_at)
 VALUES ('cmd_' || $1, sha256($1::text::bytea), 'node_1', 1, 'srv_1', $1, 'usr_1', 'file_download', 'a', false, '', '', 1, 1, now(), now() + interval '15 minutes')`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := owner.Exec(ctx, `INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at) VALUES ('node_1', 'n', 'http://127.0.0.1:18102', 0, 0, now());
 INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation, provisioning, runtime_state, observed_generation, created_at)
 VALUES ('srv_1', 's', 'node_1', 'usr_1', 'halvo-test-server', 512, 50, 1024, 1, 'ready', 'offline', 1, now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Exec(ctx, `SELECT 1 FROM linktokens.link_tokens`); err == nil {
		t.Fatal("the runtime login has rights on the new schema: the test looks at the wrong moment")
	}
	for _, sql := range []string{
		`UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = 'usr_1'`,
		`DELETE FROM auth.users WHERE id = 'usr_2'`,
		`UPDATE servers.servers SET grant_generation = grant_generation + 1`,
		`DELETE FROM servers.servers`,
	} {
		if _, err := runtime.Exec(ctx, sql); err != nil {
			t.Errorf("before the grants: %s: %v", sql, err)
		}
	}
	var live, open int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM linktokens.link_tokens WHERE state <> 'ended'`).Scan(&live); err != nil || live != 0 {
		t.Errorf("%d links stayed open, %v", live, err)
	}
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
 WHERE n.nspname = 'linktokens' AND NOT (p.prosecdef AND p.pronargs = 0 AND p.prorettype = 'trigger'::regtype
   AND p.proconfig = ARRAY['search_path=pg_catalog, pg_temp'] AND NOT has_function_privilege('public', p.oid, 'EXECUTE'))`).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d functions are open, %v", open, err)
	}
	if err := migrations.GrantRuntime(ctx, owner, paneltest.RuntimeLogin); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Exec(ctx, `UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = 'usr_1'`); err != nil {
		t.Errorf("after the grants: %v", err)
	}
}
