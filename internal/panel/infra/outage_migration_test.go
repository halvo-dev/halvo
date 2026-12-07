package infra_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0451 AC-01
func TestNodeOutageMigration(t *testing.T) {
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 112); err != nil {
		t.Fatal(err)
	}
	const node = "node_01m834d12we2e8b2v8d8353hcz"
	if _, err := pool.Exec(t.Context(), `INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at)
VALUES ($1,'pre-outage','https://node.example.com',0,0,$2)`, node, paneltest.Epoch); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := provider.UpTo(t.Context(), 113); err != nil {
			t.Fatal(err)
		}
		var start, end *time.Time
		var name string
		if err := pool.QueryRow(t.Context(), `SELECT name,last_outage_started_at,last_outage_ended_at FROM infra.nodes WHERE id=$1`, node).Scan(&name, &start, &end); err != nil {
			t.Fatal(err)
		}
		if name != "pre-outage" || start != nil || end != nil {
			t.Fatalf("migration changed old node: %q %v / %v", name, start, end)
		}
		// Old writers omit the additive columns; new writers may store a pair.
		if _, err := pool.Exec(t.Context(), `UPDATE infra.nodes SET name=name WHERE id=$1`, node); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `UPDATE infra.nodes SET last_outage_started_at=$2,last_outage_ended_at=$3 WHERE id=$1`, node, paneltest.Epoch, paneltest.Epoch.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := provider.DownTo(t.Context(), 112); err != nil {
			t.Fatal(err)
		}
		var columns int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM information_schema.columns WHERE table_schema='infra' AND table_name='nodes'
AND column_name IN ('last_outage_started_at','last_outage_ended_at')`).Scan(&columns); err != nil || columns != 0 {
			t.Fatalf("down retained %d outage columns: %v", columns, err)
		}
	}
}
