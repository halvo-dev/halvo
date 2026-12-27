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

// Migration 00134 is expand only: existing nodes keep their values and have
// the defaults, the statements of the previous release keep working, a deleted
// backup takes its digest build with it, the checks refuse malformed values,
// and down and up again are safe.
//
// Task: TASK-0637 AC-01
func TestBackupExportSettingsMigration(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	text := func(sql string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql).Scan(&s); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return s
	}
	const (
		nodes    = `SELECT jsonb_agg(to_jsonb(n) - 'backup_export_max_bytes' - 'backup_archive_digest' ORDER BY id)::text FROM infra.nodes n`
		defaults = `SELECT count(*)::text FROM infra.nodes WHERE backup_export_max_bytes IS NULL AND backup_archive_digest='on_download'`
	)
	old := func(id string) { // the previous release names its columns
		t.Helper()
		exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES($1,$1,'http://127.0.0.1:18102',0,0,now())`, id)
	}
	if _, err := p.UpTo(ctx, 133); err != nil {
		t.Fatal(err)
	}
	old("node_1")
	exec(`INSERT INTO backups.targets(id,name,kind,created_at) VALUES('btg_1','t','node_local',now())`)
	exec(`INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES('brp_1','srv_1','s','btg_1','node_1','brp_1','\x00','brp_1','\x00','ready',1,now())`)
	exec(`INSERT INTO backups.backups(id,repository_id,name,state,locked,scheduled,ignored,attempt_id,created_at) VALUES('bkp_1','brp_1','b','pending',false,false,'{}','bat_1',now())`)
	before := text(nodes)
	if _, err := p.UpTo(ctx, 134); err != nil {
		t.Fatal(err)
	}
	if got := text(nodes); got != before {
		t.Errorf("up changed existing nodes:\n%s\n%s", before, got)
	}
	old("node_2")
	if got := text(defaults); got != "2" {
		t.Errorf("%s nodes have the defaults, want 2", got)
	}
	build := `INSERT INTO backups.digest_builds(backup_id,created_at,next_at,attempts,download_id) VALUES('bkp_1',now(),now(),`
	for sql, code := range map[string]string{
		`UPDATE infra.nodes SET backup_export_max_bytes=-1`:     "23514",
		`UPDATE infra.nodes SET backup_archive_digest='always'`: "23514",
		`UPDATE infra.nodes SET backup_archive_digest=NULL`:     "23502",
		build + `-1,NULL)`: "23514",
		`INSERT INTO backups.digest_builds VALUES('bkp_2',now(),now())`: "23503",
	} {
		_, err := pool.Exec(ctx, sql)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", sql, err, code)
		}
	}
	exec(`UPDATE infra.nodes SET backup_export_max_bytes=0,backup_archive_digest='after_backup'`)
	exec(build + `1,'bdl_1')`)
	exec(`DELETE FROM backups.backups WHERE id='bkp_1'`)
	if got := text(`SELECT count(*)::text FROM backups.digest_builds`); got != "0" {
		t.Errorf("%s digest builds of a deleted backup", got)
	}
	kept := text(nodes)
	if _, err := p.DownTo(ctx, 133); err != nil {
		t.Fatal(err)
	}
	if got := text(nodes); got != kept {
		t.Errorf("down changed other columns:\n%s\n%s", kept, got)
	}
	old("node_3")
	if _, err := p.UpTo(ctx, 134); err != nil {
		t.Fatal(err)
	}
	if got := text(defaults); got != "3" {
		t.Errorf("%s nodes have the defaults after down and up, want 3", got)
	}
}
