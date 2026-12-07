package mail_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0009 AC-19 (D77): 00078_auth_mail.sql lets the outbox hold the
// seven D77 templates (anything else is still refused), puts
// email_mfa_code and email_change_confirm in the auth lane next to
// account_setup and password_reset and the notices in the notify lane;
// down removes only the new templates' rows and restores both, up again
// re-applies them.
// AC: SPEC-0009 AC-19
func TestAuthMailMigrationRoundtrip(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.Pool(t)
	insert := func(template string) error {
		_, err := pool.Exec(ctx, `INSERT INTO mail.outbox (template, recipient_address, locale, data, next_attempt_at, created_at)
			VALUES ($1, 'x@example.test', 'en', '{}', now(), now())`, template)
		return err
	}
	lane := func(template string) string {
		t.Helper()
		var l string
		if err := pool.QueryRow(ctx, `SELECT lane FROM mail.outbox WHERE template = $1 ORDER BY id DESC LIMIT 1`, template).Scan(&l); err != nil {
			t.Fatal(template, err)
		}
		return l
	}
	want := map[string]string{
		"email_mfa_code": "auth", "email_change_confirm": "auth", "recovery_code_used": "notify", "passkey_suspect": "notify",
		"factor_added": "notify", "factor_removed": "notify", "email_change_notice": "notify", "password_reset": "auth", "test": "notify",
	}
	for template, l := range want {
		if err := insert(template); err != nil {
			t.Fatalf("%s: %v", template, err)
		}
		if got := lane(template); got != l {
			t.Fatalf("%s lane %s, want %s", template, got, l)
		}
	}
	if err := insert("sms_code"); err == nil {
		t.Fatal("an unknown template was stored")
	}

	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	// Down to 00077 (TASK-0152's captcha; before it lands, the last
	// version below 78) undoes 00078 and every later migration.
	if _, err := provider.DownTo(ctx, 77); err != nil {
		t.Fatalf("down past 00078: %v", err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mail.outbox WHERE template NOT IN ('password_reset', 'test')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows of the new templates after down: %d %v", left, err)
	}
	if lane("password_reset") != "auth" || lane("test") != "notify" {
		t.Fatal("down changed the old lanes")
	}
	if err := insert("email_mfa_code"); err == nil {
		t.Fatal("down kept the widened CHECK")
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if err := insert("email_mfa_code"); err != nil || lane("email_mfa_code") != "auth" {
		t.Fatalf("after up: %v", err)
	}
}
