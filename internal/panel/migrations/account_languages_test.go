package migrations_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The migration keeps the stored languages, accepts exactly i18n.Locales
// afterwards, and its way back works with rows the old CHECKs refuse.
//
// Task: TASK-0672 AC-03 AC-04
func TestAccountLanguagesMigrationUpDown(t *testing.T) {
	const version = 140
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// One account and one queued mail per name; nil is "no language chosen".
	accounts := map[string]string{
		"english": "usr_01m834d12we2e8b2v8d8353hc1",
		"german":  "usr_01m834d12we2e8b2v8d8353hc2",
		"none":    "usr_01m834d12we2e8b2v8d8353hc3",
	}
	for name, id := range accounts {
		exec(`INSERT INTO auth.users (id, username, email, root_admin, created_at) VALUES ($1, $2, $2 || '@example.test', false, now())`, id, name)
		exec(`INSERT INTO auth.account_preferences (user_id, language, updated_at) VALUES ($1, $2, now())`, id,
			map[string]any{"english": "en", "german": "de", "none": nil}[name])
	}
	for name, locale := range map[string]string{"english": "en", "german": "de"} {
		exec(`INSERT INTO mail.outbox (template, recipient_address, locale, data, next_attempt_at, created_at)
			VALUES ('test', $1, $2, '{}', now(), now())`, name+"@example.test", locale)
	}
	const setAccount = `UPDATE auth.account_preferences SET language = $2 WHERE user_id = $1`
	const setMail = `UPDATE mail.outbox SET locale = $2 WHERE recipient_address = $1`
	refused := func(sql, target, value string) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, target, value)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%s with %q: got %v, want a check constraint violation", sql, value, err)
		}
	}
	stored := func(want map[string]string) {
		t.Helper()
		for name, id := range accounts {
			var account, locale string
			if err := pool.QueryRow(ctx, `SELECT coalesce((SELECT language FROM auth.account_preferences WHERE user_id = $1), '-'),
				coalesce((SELECT locale FROM mail.outbox WHERE recipient_address = $2), '-')`, id, name+"@example.test").Scan(&account, &locale); err != nil {
				t.Fatal(err)
			}
			if got := account + " " + locale; got != want[name] {
				t.Errorf("%s: account and mail %q, want %q", name, got, want[name])
			}
		}
	}

	refused(setAccount, accounts["german"], "fr")
	refused(setMail, "german@example.test", "fr")
	if _, err := p.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	stored(map[string]string{"english": "en en", "german": "de de", "none": "- -"})
	for _, l := range i18n.Locales {
		exec(setAccount, accounts["none"], l)
		exec(setMail, "english@example.test", l)
	}
	for _, l := range []string{"", "xx", "FR", "pt_BR", "pt-br", "de-AT"} {
		refused(setAccount, accounts["none"], l)
		refused(setMail, "english@example.test", l)
	}

	exec(setAccount, accounts["none"], "fr")
	exec(setMail, "english@example.test", "pt-BR")
	if _, err := p.DownTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	stored(map[string]string{"english": "en en", "german": "de de", "none": "- -"})
	refused(setAccount, accounts["german"], "fr")
	refused(setMail, "german@example.test", "fr")
	if _, err := p.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	stored(map[string]string{"english": "en en", "german": "de de", "none": "- -"})
}
