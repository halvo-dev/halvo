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

// Migration 00126 is expand only: existing backups have no digest, the
// statements of the previous release keep working on the new schema, only
// well-formed digests are stored, and down and up again are safe.
//
// Task: TASK-0550 AC-01
func TestBackupChecksumMigration(t *testing.T) {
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
		// The statements of the previous release (backups/operations.go and
		// backups/operation_results.go) name their columns.
		insert = `INSERT INTO backups.backups(id,repository_id,server_id,name,state,locked,scheduled,ignored,attempt_id,created_at,execution_deadline,overall_deadline)
 VALUES($1,'brp_1',NULL,'b','pending',false,false,'{}',$2,now(),now(),now())`
		succeed = `UPDATE backups.backups SET state='succeeded',safety_receipt=true,error_code=NULL,snapshot_id=$3,bytes_added=1,total_bytes=1,files=1,incomplete=false,
 unreadable_files=0,warning=NULL,finished_at=now(),progress=NULL,entries=2,restorable_entry_ceiling=3 WHERE id=$1 AND attempt_id=$2 AND state IN ('pending','running','uncertain')`
		rows    = `SELECT jsonb_agg(to_jsonb(b) - 'content_digest' - 'archive_sha256' - 'archive_sha256_at' ORDER BY id)::text FROM backups.backups b`
		digests = `SELECT count(*)::text FROM backups.backups WHERE content_digest IS NOT NULL OR archive_sha256 IS NOT NULL OR archive_sha256_at IS NOT NULL`
	)
	old := func(n string) {
		t.Helper()
		exec(insert, "bkp_"+n, "bat_"+n)
		exec(succeed, "bkp_"+n, "bat_"+n, strings.Repeat(n, 64))
	}
	if _, err := p.UpTo(ctx, 125); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES('node_1','n','http://127.0.0.1:18102',0,0,now())`)
	exec(`INSERT INTO backups.targets(id,name,kind,created_at) VALUES('btg_1','t','node_local',now())`)
	exec(`INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES('brp_1','srv_1','s','btg_1','node_1','brp_1','\x00','brp_1','\x00','ready',1,now())`)
	old("1")
	before := text(rows)

	if _, err := p.UpTo(ctx, 126); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != before {
		t.Errorf("up changed existing rows:\n%s\n%s", before, got)
	}
	old("2")
	if got := text(digests); got != "0" {
		t.Errorf("%s backups of the previous release have a digest", got)
	}
	hex := strings.Repeat("0123456789abcdef", 4)
	for _, set := range []string{
		"content_digest='" + hex + "'", "content_digest='restic-tree:" + strings.ToUpper(hex) + "'", "content_digest='restic-tree:" + hex + "0'", "content_digest=''",
		"archive_sha256='" + hex[:63] + "',archive_sha256_at=now()", "archive_sha256='" + strings.ToUpper(hex) + "',archive_sha256_at=now()",
		"archive_sha256='" + hex + "'", "archive_sha256_at=now()",
	} {
		_, err := pool.Exec(ctx, `UPDATE backups.backups SET `+set)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
			t.Errorf("%s: got %v, want SQLSTATE 23514", set, err)
		}
	}
	exec(`UPDATE backups.backups SET content_digest='restic-tree:` + hex + `',archive_sha256='` + hex + `',archive_sha256_at=now()`)

	kept := text(rows)
	if _, err := p.DownTo(ctx, 125); err != nil {
		t.Fatal(err)
	}
	if got := text(rows); got != kept {
		t.Errorf("down changed other columns:\n%s\n%s", kept, got)
	}
	old("3")
	if _, err := p.UpTo(ctx, 126); err != nil {
		t.Fatal(err)
	}
	if got := text(digests); got != "0" {
		t.Errorf("%s backups have a digest after down and up", got)
	}
}
