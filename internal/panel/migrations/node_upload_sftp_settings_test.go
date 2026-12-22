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

// Task: TASK-0538 AC-02
func TestNodeUploadSFTPMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 115); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ($1, $2, 'https://node.example.test', 0, 0, now())`
	const existing = "nod_01m834d12we2e8b2v8d8353hcz"
	const after = "nod_01m834d12we2e8b2v8d8353hda"
	if _, err := pool.Exec(ctx, insert, existing, "before-upgrade"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 116); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, after, "after-upgrade"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{existing, after} {
		var upload, sessions, preAuth int32
		var keyOnly bool
		err := pool.QueryRow(ctx, `SELECT upload_limit_mib, sftp_max_sessions_per_user_server,
sftp_max_authenticating_connections_per_ip, sftp_key_only FROM infra.nodes WHERE id = $1`, id).
			Scan(&upload, &sessions, &preAuth, &keyOnly)
		if err != nil || upload != 0 || sessions != 4 || preAuth != 8 || keyOnly {
			t.Fatalf("migration defaults for %s: %d %d %d %v (%v)", id, upload, sessions, preAuth, keyOnly, err)
		}
	}
	for _, query := range []string{
		"UPDATE infra.nodes SET upload_limit_mib = -1 WHERE id = $1",
		"UPDATE infra.nodes SET upload_limit_mib = 1048577 WHERE id = $1",
		"UPDATE infra.nodes SET sftp_max_sessions_per_user_server = 0 WHERE id = $1",
		"UPDATE infra.nodes SET sftp_max_sessions_per_user_server = 129 WHERE id = $1",
		"UPDATE infra.nodes SET sftp_max_authenticating_connections_per_ip = 0 WHERE id = $1",
		"UPDATE infra.nodes SET sftp_max_authenticating_connections_per_ip = 257 WHERE id = $1",
	} {
		_, err := pool.Exec(ctx, query, existing)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("%s: expected check violation, got %v", query, err)
		}
	}
	if _, err := p.DownTo(ctx, 115); err != nil {
		t.Fatal(err)
	}
	var nodes int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM infra.nodes WHERE id IN ($1, $2)`, existing, after).Scan(&nodes); err != nil || nodes != 2 {
		t.Fatalf("node rows after rollback: %d (%v)", nodes, err)
	}
	if _, err := p.UpTo(ctx, 116); err != nil {
		t.Fatal(err)
	}
}
