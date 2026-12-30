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

// Migration 00147 is expand only: there is no row until telemetry is switched
// on for the first time, the table holds one row at most, an instance ID never
// stands without its minute and its time, and down and up again are safe.
//
// Task: TASK-0543 AC-03
func TestTelemetryMigration(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 147); err != nil {
		t.Fatal(err)
	}
	rows := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM platform.telemetry`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d rows, want %d (%v)", got, want, err)
		}
	}
	rows(0)
	const enabled = `INSERT INTO platform.telemetry (instance_id, send_minute, enabled_at) VALUES (gen_random_uuid(), 1439, now())`
	if _, err := pool.Exec(ctx, enabled); err != nil {
		t.Fatal(err)
	}
	refused := func(statement, code string) {
		t.Helper()
		_, err := pool.Exec(ctx, statement)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", statement, err, code)
		}
	}
	refused(enabled, "23505")
	refused(`INSERT INTO platform.telemetry (singleton) VALUES (false)`, "23514")
	for _, set := range []string{
		"send_minute = -1", "send_minute = 1440", "send_minute = NULL", "instance_id = NULL", "enabled_at = NULL",
		"last_sent_at = now()", "last_status = 'failed'", "last_sent_at = now(), last_status = 'sent'",
	} {
		refused(`UPDATE platform.telemetry SET `+set, "23514")
	}
	for _, set := range []string{
		"send_minute = 0, last_sent_at = now(), last_status = 'failed'", "last_status = 'succeeded'",
		"instance_id = NULL, send_minute = NULL, enabled_at = NULL",
	} {
		if _, err := pool.Exec(ctx, `UPDATE platform.telemetry SET `+set); err != nil {
			t.Fatalf("%s: %v", set, err)
		}
	}
	rows(1)
	if _, err := p.DownTo(ctx, 146); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 147); err != nil {
		t.Fatal(err)
	}
	rows(0)
}
