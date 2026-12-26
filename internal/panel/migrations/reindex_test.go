package migrations_test

import (
	"context"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// River's nightly reindexer runs as the runtime login, which does not own
// river_job in the two-login mode (SPEC-0008 D62). It must be able to
// rebuild every index River reindexes by default, and get no DDL with it.
func TestRuntimeLoginReindexesRiverJob(t *testing.T) {
	ctx := context.Background()
	runtimeURL, _ := paneltest.TwoLoginDatabaseURL(t)
	pool := paneltest.PoolFor(t, runtimeURL)
	exec := riverpgxv5.New(pool).GetExecutor()

	names := river.ReindexerIndexNamesDefault()
	exist, err := exec.IndexesExist(ctx, &riverdriver.IndexesExistParams{IndexNames: names})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if !exist[name] {
			t.Errorf("%s does not exist", name)
			continue
		}
		if err := exec.IndexReindex(ctx, &riverdriver.IndexReindexParams{Index: name}); err != nil {
			t.Errorf("reindex %s: %v", name, err)
		}
	}

	for _, stmt := range []string{
		"DROP INDEX river_job_kind",
		"ALTER TABLE river_job ADD COLUMN x int",
		"TRUNCATE river_job",
	} {
		if _, err := pool.Exec(ctx, stmt); err == nil {
			t.Errorf("the runtime login may run %q", stmt)
		}
	}
	var others int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p') AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
		AND c.oid <> 'public.river_job'::regclass AND has_table_privilege(c.oid, 'MAINTAIN')`).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if others != 0 {
		t.Errorf("the runtime login has MAINTAIN on %d other tables", others)
	}
}
