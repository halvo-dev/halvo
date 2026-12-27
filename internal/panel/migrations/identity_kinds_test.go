package migrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The three kinds are accepted after the migration and refused before it. A
// rollback of the schema keeps the providers and the links for the next update,
// switched off, and every session.
//
// Task: TASK-0547 AC-01 AC-02
func TestIdentityKindsMigrationUpDown(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 132); err != nil {
		t.Fatal(err)
	}
	const user = "usr_01m834d12we2e8b2v8d8353hcz"
	if _, err := pool.Exec(ctx, `INSERT INTO auth.users (id, username, email, root_admin, created_at)
		VALUES ($1, 'previous-panel', 'previous-panel@example.test', false, now())`, user); err != nil {
		t.Fatal(err)
	}
	id := func(prefix, kind string) string { return prefix + "_" + strings.Repeat("0", 26-len(kind)) + kind }
	provider := func(kind string, createUsers, linkByEmail bool) error {
		_, err := pool.Exec(ctx, `INSERT INTO auth.identity_providers (id, kind, name, client_id, create_users, link_by_email, enabled, created_at, updated_at)
			VALUES ($1, $2, $2, 'client', $3, $4, true, now(), now())`, id("idp", kind), kind, createUsers, linkByEmail)
		return err
	}
	identity := func(kind string) error {
		_, err := pool.Exec(ctx, `INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, created_at)
			VALUES ($1, $2, $3, $4, '1', now())`, id("ido", kind), user, id("idp", kind), kind)
		return err
	}
	session := func(method string) error {
		_, err := pool.Exec(ctx, `INSERT INTO auth.sessions (token_sha256, user_id, state, authenticated_factors, created_at, last_seen_at,
			idle_expires_at, absolute_expires_at, ip, user_agent, auth_version, auth_method)
			VALUES (sha256(convert_to($1, 'UTF8')), $2, 'authenticated', '{}', now(), now(), now(), now(), '192.0.2.1', '', 1, $1)`, method, user)
		return err
	}
	refused := func(what string, err error) {
		t.Helper()
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%s: got %v, want a check constraint violation", what, err)
		}
	}
	accepted := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	kinds := []string{"facebook", "x", "bitbucket"}

	accepted("github before", errors.Join(provider("github", true, true), identity("github"), session("github")))
	for _, kind := range kinds {
		refused(kind+" provider before", provider(kind, false, false))
		refused(kind+" session before", session(kind))
	}
	if _, err := p.UpTo(ctx, 133); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"facebook", "x"} {
		refused(kind+" with create_users", provider(kind, true, false))
		refused(kind+" with link_by_email", provider(kind, false, true))
	}
	refused("an unknown kind", provider("saml", false, false))
	refused("an unknown method", session("saml"))
	for _, kind := range kinds {
		accepted(kind, errors.Join(provider(kind, kind == "bitbucket", kind == "bitbucket"), identity(kind), session(kind)))
	}

	if _, err := p.DownTo(ctx, 132); err != nil {
		t.Fatal(err)
	}
	var enabled, methods string
	var identities int
	if err := pool.QueryRow(ctx, `SELECT (SELECT string_agg(kind || ':' || enabled, ' ' ORDER BY kind) FROM auth.identity_providers),
		(SELECT string_agg(auth_method, ' ' ORDER BY auth_method) FROM auth.sessions), (SELECT count(*) FROM auth.identities)`).
		Scan(&enabled, &methods, &identities); err != nil {
		t.Fatal(err)
	}
	if enabled != "bitbucket:false facebook:false github:true x:false" || methods != "github oidc oidc oidc" || identities != 4 {
		t.Fatalf("after the rollback: providers %q, sessions %q, %d identities", enabled, methods, identities)
	}
	refused("a second x provider after the rollback", func() error {
		_, err := pool.Exec(ctx, `INSERT INTO auth.identity_providers (id, kind, name, created_at, updated_at) VALUES ($1, 'x', 'X', now(), now())`, id("idp", "again"))
		return err
	}())
	refused("an x session after the rollback", session("x"))
	if _, err := pool.Exec(ctx, "DELETE FROM auth.identity_providers WHERE kind = 'facebook'"); err != nil {
		t.Fatalf("deleting a provider after the rollback: %v", err)
	}
	if _, err := p.UpTo(ctx, 133); err != nil {
		t.Fatalf("the next update: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE auth.identity_providers SET enabled = true WHERE kind = 'x'"); err != nil {
		t.Fatalf("switching the provider on again: %v", err)
	}
}
