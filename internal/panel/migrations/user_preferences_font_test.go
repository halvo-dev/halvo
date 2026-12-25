package migrations_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0546 AC-01 AC-02
func TestUserPreferencesFontMigrationUpDown(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 118); err != nil {
		t.Fatal(err)
	}
	const user = "usr_01m834d12we2e8b2v8d8353hcz"
	if _, err := pool.Exec(ctx, `INSERT INTO auth.users (id, username, email, root_admin, created_at)
		VALUES ($1, 'previous-panel', 'previous-panel@example.test', false, now())`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.account_preferences (user_id, navigation, console_font_family, language, updated_at)
		VALUES ($1, 'top', 'fira_code', 'de', now())`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 119); err != nil {
		t.Fatal(err)
	}
	var navigation, language string
	var family string
	var redirect, use bool
	if err := pool.QueryRow(ctx, `SELECT navigation, console_font_family, language, redirect_to_admin, use_custom_console_font
		FROM auth.account_preferences WHERE user_id = $1`, user).Scan(&navigation, &family, &language, &redirect, &use); err != nil ||
		navigation != "top" || family != "fira_code" || language != "de" || redirect || use {
		t.Fatalf("expanded preferences: %q %q %q %t %t, %v", navigation, family, language, redirect, use, err)
	}
	for _, update := range []string{
		"UPDATE auth.account_preferences SET navigation = 'left' WHERE user_id = $1",
		"UPDATE auth.account_preferences SET servers_per_page = 101 WHERE user_id = $1",
		"UPDATE auth.account_preferences SET use_custom_console_font = true WHERE user_id = $1",
		"UPDATE auth.account_preferences SET console_font = decode('0001', 'hex') WHERE user_id = $1",
		"UPDATE auth.account_preferences SET console_font_mime = 'font/ttf' WHERE user_id = $1",
	} {
		_, err := pool.Exec(ctx, update, user)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%s: got %v, want a check constraint violation", update, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE auth.account_preferences SET navigation = 'mixed', use_custom_console_font = true,
		console_font = decode('0001', 'hex'), console_font_mime = 'font/ttf' WHERE user_id = $1`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 118); err != nil {
		t.Fatal(err)
	}
	var legacyNav *string
	if err := pool.QueryRow(ctx, `SELECT navigation, console_font_family, language FROM auth.account_preferences WHERE user_id = $1`, user).
		Scan(&legacyNav, &family, &language); err != nil || legacyNav != nil || family != "fira_code" || language != "de" {
		t.Fatalf("rolled-back preferences: %v %q %q, %v", legacyNav, family, language, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE auth.account_preferences SET navigation = 'mixed' WHERE user_id = $1", user); err == nil {
		t.Fatal("legacy navigation constraint allowed mixed")
	}
}
