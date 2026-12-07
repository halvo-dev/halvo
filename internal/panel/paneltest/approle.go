package paneltest

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/shared/secret"
)

// AppLogin is the non-superuser login with CREATEROLE of the SPEC-0008 D55
// tests (AC-18): it owns its databases, runs their migrations and is the
// application role there, so privilege checks apply to it (a superuser
// bypasses them). It is created once per cluster.
const AppLogin = "halvo_app_test"

// RuntimeLogin is the runtime login of the two-login mode of D62: no
// CREATEROLE, owns nothing, and gets only what migrations.GrantRuntime
// grants it. It is created once per cluster.
const RuntimeLogin = "halvo_runtime_test"

const twoLoginTemplate = "halvo_template_2l"

var (
	appOnce sync.Once
	appErr  error
	twoOnce sync.Once
	twoErr  error
)

// startAppLogin creates AppLogin. The template database was migrated by the
// superuser, so the cluster-wide roles of 00066 already exist and were
// created by it; AppLogin gets the ADMIN option on them (what a CREATEROLE
// login that creates the roles itself holds implicitly), never INHERIT or
// SET, so 00066 can grant it the memberships it needs.
func startAppLogin() {
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		appErr = err
		return
	}
	defer admin.Close()
	for _, stmt := range []string{
		`DO $$ BEGIN
			IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = '` + AppLogin + `') THEN
				CREATE ROLE ` + AppLogin + ` LOGIN CREATEROLE NOSUPERUSER NOINHERIT PASSWORD 'halvo-app-test';
			END IF;
		END $$`,
		`GRANT halvo_activity_owner TO ` + AppLogin + ` WITH ADMIN TRUE, INHERIT FALSE, SET FALSE`,
		`GRANT halvo_maintenance TO ` + AppLogin + ` WITH ADMIN TRUE, INHERIT FALSE, SET FALSE`,
	} {
		if _, err := admin.Exec(ctx, stmt); err != nil {
			appErr = fmt.Errorf("paneltest: app login: %w", err)
			return
		}
	}
}

// AppDatabaseURL returns the URL of a fresh database owned by AppLogin and
// migrated as AppLogin, connecting as AppLogin (SPEC-0008 D55, AC-18): the
// single-login mode of D62, with its residual (AppLogin holds the ADMIN
// option on halvo_activity_owner).
func AppDatabaseURL(t testing.TB) secret.Secret {
	t.Helper()
	once.Do(start)
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	appOnce.Do(startAppLogin)
	if appErr != nil {
		t.Fatal(appErr)
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("a_%d_%d", os.Getpid(), counter.Add(1))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER "+AppLogin); err != nil {
		t.Fatalf("paneltest: create database: %v", err)
	}
	cleanupDatabase(t, name)
	dsn, err := loginURL(name, AppLogin, "halvo-app-test")
	if err != nil {
		t.Fatal(err)
	}
	pool := PoolFor(t, dsn)
	if err := migrations.Apply(ctx, pool, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("paneltest: migrate as %s: %v", AppLogin, err)
	}
	return dsn
}

// SuperuserPool returns a superuser pool on the database of url (tests that
// prepare state the application role may not create, such as a foreign table
// in the activity schema).
func SuperuserPool(t testing.TB, dsn secret.Secret) *pgxpool.Pool {
	t.Helper()
	u, err := url.Parse(dsn.Reveal())
	if err != nil {
		t.Fatal(err)
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = base.User
	return PoolFor(t, secret.New(u.String()))
}

func loginURL(name, login, password string) (secret.Secret, error) {
	u, err := url.Parse(withDB(baseURL, name))
	if err != nil {
		return secret.Secret{}, err
	}
	u.User = url.UserPassword(login, password)
	return secret.New(u.String()), nil
}

// startTwoLogin creates RuntimeLogin and a template database owned and
// migrated by AppLogin with the runtime grants of D62 applied.
func startTwoLogin() {
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		twoErr = err
		return
	}
	defer admin.Close()
	for _, stmt := range []string{
		`DO $$ BEGIN
			IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = '` + RuntimeLogin + `') THEN
				CREATE ROLE ` + RuntimeLogin + ` LOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB NOINHERIT PASSWORD 'halvo-runtime-test';
			END IF;
		END $$`,
		"CREATE DATABASE " + twoLoginTemplate + " OWNER " + AppLogin,
	} {
		if _, err := admin.Exec(ctx, stmt); err != nil {
			twoErr = fmt.Errorf("paneltest: two-login setup: %w", err)
			return
		}
	}
	dsn, err := loginURL(twoLoginTemplate, AppLogin, "halvo-app-test")
	if err != nil {
		twoErr = err
		return
	}
	owner, err := pgxpool.New(ctx, dsn.Reveal())
	if err != nil {
		twoErr = err
		return
	}
	defer owner.Close()
	if err := migrations.Apply(ctx, owner, slog.New(slog.DiscardHandler)); err != nil {
		twoErr = fmt.Errorf("paneltest: migrate as %s: %w", AppLogin, err)
		return
	}
	if err := migrations.GrantRuntime(ctx, owner, RuntimeLogin); err != nil {
		twoErr = err
	}
}

// TwoLoginEmptyDatabaseURL returns a fresh, unmigrated database owned by
// AppLogin and the runtime and owner URLs of the two-login mode of D62
// (`halvo migrate` with HALVO_DATABASE_OWNER_URL migrates it).
func TwoLoginEmptyDatabaseURL(t testing.TB) (runtime, owner secret.Secret) {
	t.Helper()
	return twoLoginDatabase(t, "")
}

// TwoLoginDatabaseURL returns a fresh database in the two-login mode of
// SPEC-0008 D62: owned and migrated by AppLogin (owner), used through the
// returned runtime URL as RuntimeLogin; owner is AppLogin's URL of it.
func TwoLoginDatabaseURL(t testing.TB) (runtime, owner secret.Secret) {
	t.Helper()
	return twoLoginDatabase(t, twoLoginTemplate)
}

func twoLoginDatabase(t testing.TB, template string) (runtime, owner secret.Secret) {
	t.Helper()
	once.Do(start)
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	appOnce.Do(startAppLogin)
	if appErr != nil {
		t.Fatal(appErr)
	}
	twoOnce.Do(startTwoLogin)
	if twoErr != nil {
		t.Fatal(twoErr)
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("r_%d_%d", os.Getpid(), counter.Add(1))
	stmt := "CREATE DATABASE " + name + " OWNER " + AppLogin
	if template != "" {
		stmt += " TEMPLATE " + template
	}
	if _, err := admin.Exec(ctx, stmt); err != nil {
		t.Fatalf("paneltest: create database: %v", err)
	}
	cleanupDatabase(t, name)
	if runtime, err = loginURL(name, RuntimeLogin, "halvo-runtime-test"); err != nil {
		t.Fatal(err)
	}
	if owner, err = loginURL(name, AppLogin, "halvo-app-test"); err != nil {
		t.Fatal(err)
	}
	return runtime, owner
}
