package cli

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Two starts at the same time do not change the membership in
// halvo_activity_owner at the same time: the grant before the dump waits for
// the lock that migrations.Apply holds, and Apply for the one of the grant.
// Task: TASK-0711 AC-02
func TestDumpGrantAndMigrationsTakeTurns(t *testing.T) {
	url := paneltest.AppDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	for name, start := range map[string]func(context.Context) error{
		"grant":      func(ctx context.Context) error { return grantActivityRead(ctx, url) },
		"migrations": func(ctx context.Context) error { return migrations.Apply(ctx, pool, slog.New(slog.DiscardHandler)) },
	} {
		t.Run(name, func(t *testing.T) {
			held, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := held.Exec(t.Context(), "SELECT pg_advisory_xact_lock($1)", migrationLock); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- start(t.Context()) }()
			paneltest.Eventually(t, 30*time.Second, "a session that waits for the lock", func() bool {
				var waits bool
				if err := pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
					AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
					AND (classid::bigint << 32 | objid::bigint) = $1)`, migrationLock).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits
			})
			if err := held.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
