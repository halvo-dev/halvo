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

// Migration 00128 is expand only: existing grants and nodes keep their values
// and have no export, the statements of the previous release keep working, the
// checks refuse malformed values, and down and up again are safe.
//
// Task: TASK-0551 AC-01
func TestBackupExportsMigration(t *testing.T) {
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
		rows = `SELECT (SELECT jsonb_agg(to_jsonb(d) - 'resumable' - 'progress_bytes' - 'size_bytes' - 'sha256' ORDER BY id)::text FROM backups.downloads d)
 || (SELECT jsonb_agg(to_jsonb(n) - 'supports_backup_exports' ORDER BY id)::text FROM infra.nodes n)`
		exports = `SELECT ((SELECT count(*) FROM backups.downloads WHERE num_nonnulls(resumable,progress_bytes,size_bytes,sha256)>0)+(SELECT count(*) FROM infra.nodes WHERE supports_backup_exports))::text`
	)
	old := func(id string) { // backups/downloads.go of the previous release
		t.Helper()
		exec(`INSERT INTO backups.downloads(id,backup_id,user_id,token_jti,expires_at,state,created_at,token_envelope,issued_auth_version,issued_grant_generation) VALUES($1,'bkp_1','usr_1',$1,now(),'preparing',now(),'\x00',1,1)`, id)
	}
	if _, err := p.UpTo(ctx, 127); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO auth.users(id,username,email,root_admin,created_at) VALUES('usr_1','downloader','u@example.test',false,now())`)
	exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES('node_1','n','http://127.0.0.1:18102',0,0,now())`)
	exec(`INSERT INTO backups.targets(id,name,kind,created_at) VALUES('btg_1','t','node_local',now())`)
	exec(`INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES('brp_1','srv_1','s','btg_1','node_1','brp_1','\x00','brp_1','\x00','ready',1,now())`)
	exec(`INSERT INTO backups.backups(id,repository_id,name,state,locked,scheduled,ignored,attempt_id,created_at) VALUES('bkp_1','brp_1','b','pending',false,false,'{}','bat_1',now())`)
	old("bdl_1")
	before := text(rows)
	if _, err := p.UpTo(ctx, 128); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != before {
		t.Errorf("up changed existing rows:\n%s\n%s", before, got)
	}
	old("bdl_2")
	if got := text(exports); got != "0" {
		t.Errorf("%s rows of the previous release have an export", got)
	}
	hex := strings.Repeat("0123456789abcdef", 4)
	for _, set := range []string{"progress_bytes=-1", "size_bytes=-1", "sha256=''", "sha256='" + strings.ToUpper(hex) + "'", "sha256='" + hex + "0'"} {
		_, err := pool.Exec(ctx, `UPDATE backups.downloads SET `+set)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%s: got %v, want SQLSTATE 23514", set, err)
		}
	}
	exec(`UPDATE backups.downloads SET resumable=true,progress_bytes=0,size_bytes=1,sha256='` + hex + `'`)
	exec(`UPDATE infra.nodes SET supports_backup_exports=true`)
	exec(`INSERT INTO backups.export_drops(command_id,node_id,epoch,server_id,backup_id,created_at) VALUES('cmd_1','node_1',1,'srv_1','bkp_1',now())`)
	kept := text(rows)
	if _, err := p.DownTo(ctx, 127); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != kept {
		t.Errorf("down changed other columns:\n%s\n%s", kept, got)
	}
	old("bdl_3")
	if _, err := p.UpTo(ctx, 128); err != nil {
		t.Fatal(err)
	}
	if got := text(exports); got != "0" {
		t.Errorf("%s rows have an export after down and up", got)
	}
}
