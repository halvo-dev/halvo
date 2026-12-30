package migrations_test

import (
	"context"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The mounts of a server stay in both directions, without a reason after each
// up; only the three codes can be stored, and a row that the previous release
// writes has none.
//
// Task: TASK-0677 AC-01
func TestMigrationServerMountSkipped(t *testing.T) {
	ctx := context.Background()
	names, err := fs.Glob(migrations.FS(), "*_server_mount_skipped.sql")
	if err != nil || len(names) != 1 {
		t.Fatal(names, err)
	}
	version, err := strconv.ParseInt(strings.SplitN(names[0], "_", 2)[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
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
	// The foreign keys and the other checks are not the subject.
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	insert := func(mount string) {
		t.Helper()
		if err := exec(`INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ('srv_1', $1, 'admin', now())`, mount); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"server_mounts_server_id_fkey", "server_mounts_mount_id_fkey"} {
		if err := exec(`ALTER TABLE servers.server_mounts DROP CONSTRAINT ` + name); err != nil {
			t.Fatal(err)
		}
	}
	insert("mnt_1")
	for range 2 {
		if _, err := p.UpTo(ctx, version); err != nil {
			t.Fatal(err)
		}
		insert("mnt_2")
		var total, noted int
		if err := pool.QueryRow(ctx, `SELECT count(*), count(skipped_reason) FROM servers.server_mounts`).Scan(&total, &noted); err != nil || total != 2 || noted != 0 {
			t.Fatalf("%d rows, %d with a reason (%v)", total, noted, err)
		}
		for _, reason := range []string{"mount_invalid", "mount_not_allowed", "mount_shares_filesystem"} {
			if err := exec(`UPDATE servers.server_mounts SET skipped_reason = $1`, reason); err != nil {
				t.Fatal(err)
			}
		}
		for _, reason := range []string{"", "other", "/srv/halvo/mounts/maps"} {
			if exec(`UPDATE servers.server_mounts SET skipped_reason = $1`, reason) == nil {
				t.Fatalf("%q is accepted", reason)
			}
		}
		if _, err := p.DownTo(ctx, version-1); err != nil {
			t.Fatal(err)
		}
		if err := exec(`DELETE FROM servers.server_mounts WHERE mount_id = 'mnt_2'`); err != nil {
			t.Fatal(err)
		}
	}
}
