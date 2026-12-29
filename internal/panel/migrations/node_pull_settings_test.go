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

// Migration 00143 is expand only: existing nodes keep their values and have the
// defaults, the statements of the previous release keep working, the checks
// refuse malformed values, and down and up again are safe.
//
// Task: TASK-0692 AC-01
func TestNodePullSettingsMigration(t *testing.T) {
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
		nodes = `SELECT jsonb_agg(to_jsonb(n) - 'pull_private_allowlist' - 'pull_plain_http' - 'pull_max_redirects' ORDER BY id)::text FROM infra.nodes n`

		defaults = `SELECT count(*)::text FROM infra.nodes WHERE pull_private_allowlist='[]' AND pull_plain_http='off' AND pull_max_redirects=5`
	)
	old := func(id string) { // the previous release names its columns
		t.Helper()
		exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES($1,$1,'http://127.0.0.1:18102',0,0,now())`, id)
	}
	if _, err := p.UpTo(ctx, 142); err != nil {
		t.Fatal(err)
	}
	old("node_1")
	before := text(nodes)
	if _, err := p.UpTo(ctx, 143); err != nil {
		t.Fatal(err)
	}
	if got := text(nodes); got != before {
		t.Errorf("up changed existing nodes:\n%s\n%s", before, got)
	}
	old("node_2")
	if got := text(defaults); got != "2" {
		t.Errorf("%s nodes have the defaults, want 2", got)
	}
	const entries = `(SELECT jsonb_agg(jsonb_build_object('host','10.0.0.'||n,'ports','[443]'::jsonb)) FROM generate_series(1,`
	for sql, code := range map[string]string{
		`UPDATE infra.nodes SET pull_private_allowlist='{}'`:                  "23514",
		`UPDATE infra.nodes SET pull_private_allowlist=NULL`:                  "23502",
		`UPDATE infra.nodes SET pull_private_allowlist=` + entries + `33) n)`: "23514",
		`UPDATE infra.nodes SET pull_plain_http='always'`:                     "23514",
		`UPDATE infra.nodes SET pull_plain_http=NULL`:                         "23502",
		`UPDATE infra.nodes SET pull_max_redirects=11`:                        "23514",
		`UPDATE infra.nodes SET pull_max_redirects=-1`:                        "23514",
	} {
		_, err := pool.Exec(ctx, sql)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", sql, err, code)
		}
	}
	exec(`UPDATE infra.nodes SET pull_plain_http='all',pull_max_redirects=0,pull_private_allowlist=` + entries + `32) n)`)
	kept := text(nodes)
	if _, err := p.DownTo(ctx, 142); err != nil {
		t.Fatal(err)
	}
	if got := text(nodes); got != kept {
		t.Errorf("down changed other columns:\n%s\n%s", kept, got)
	}
	old("node_3")
	if _, err := p.UpTo(ctx, 143); err != nil {
		t.Fatal(err)
	}
	if got := text(defaults); got != "3" {
		t.Errorf("%s nodes have the defaults after down and up, want 3", got)
	}
}
