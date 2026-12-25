package migrations_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0544 AC-01
func TestUserExternalIDMigrationDefaults(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 115); err != nil {
		t.Fatal(err)
	}
	insert := func(name string) {
		t.Helper()
		if _, err := pool.Exec(ctx, "INSERT INTO auth.users (id, username, email, root_admin, created_at) VALUES ($1, $2, $3, false, now())",
			ids.New(ids.User), name, name+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	insert("before-migration")
	if _, err := provider.UpTo(ctx, 118); err != nil {
		t.Fatal(err)
	}
	insert("after-migration")
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM auth.users WHERE external_id IS NULL AND NOT is_managed_externally AND first_name = '' AND last_name = ''").
		Scan(&count); err != nil || count != 2 {
		t.Fatalf("old rows and inserts with the old schema: got %d default rows, %v", count, err)
	}
	if _, err := provider.DownTo(ctx, 115); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM auth.users").Scan(&count); err != nil || count != 2 {
		t.Fatalf("down migration: got %d accounts, %v", count, err)
	}
}

// Task: TASK-0544 AC-01
func TestExternalIDsUniqueUnderConcurrentWrites(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("unique-root", true)
	first, second := p.CreateUser("unique-first", false), p.CreateUser("unique-second", false)
	node := p.EnrollNode("external-id-node")
	node.MustHello(t)
	cookie := p.Login(root)
	serverA, _ := p.CreateServer(cookie, node.NodeID, first.ID)
	serverB, _ := p.CreateServer(cookie, node.NodeID, second.ID)
	const externalID = "billing-42"

	for _, tc := range []struct {
		name, update, constraint string
		idA, idB                 string
	}{
		{"users", "UPDATE auth.users SET external_id = $2 WHERE id = $1", "users_external_id", first.ID, second.ID},
		{"servers", "UPDATE servers.servers SET external_id = $2 WHERE id = $1", "servers_external_id", serverA, serverB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := make(chan struct{})
			results := make(chan error, 2)
			for _, id := range []string{tc.idA, tc.idB} {
				go func() {
					<-start
					_, err := p.Pool.Exec(t.Context(), tc.update, id, externalID)
					results <- err
				}()
			}
			close(start)
			var committed, conflicts int
			for range 2 {
				err := <-results
				var pg *pgconn.PgError
				switch {
				case err == nil:
					committed++
				case errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == tc.constraint:
					conflicts++
				default:
					t.Errorf("unexpected write error: %v", err)
				}
			}
			if committed != 1 || conflicts != 1 {
				t.Fatalf("got %d commits and %d conflicts, want one of each", committed, conflicts)
			}
		})
	}
	for _, resource := range []string{"users", "servers"} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Cookie: cookie,
			Path: "/api/application/" + resource + "/by-external-id/" + externalID + "/lookup"})
		if res.Status != http.StatusOK {
			t.Fatalf("same external ID across entity types, %s: %d %s", resource, res.Status, res.Body)
		}
	}
}
