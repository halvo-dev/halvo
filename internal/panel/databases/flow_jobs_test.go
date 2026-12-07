package databases_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Drive the shipped deletion transaction and confirmed-daemon purge, never
// the former synchronous, test-only database cleanup implementation.
func beginDatabaseServerDeletion(t *testing.T, w *databaseWorld) string {
	t.Helper()
	var command string
	_, err := w.p.App.Servers.DeleteServer(t.Context(), w.admin, w.server, false, nil, func(id string) ([]byte, error) { command = id; return []byte(`{}`), nil })
	if err != nil {
		t.Fatal(err)
	}
	return command
}

func finishDatabaseServerDeletion(t *testing.T, w *databaseWorld, command string) {
	t.Helper()
	err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if err := w.p.App.Infra.LockNode(t.Context(), tx, w.node); err != nil {
			return err
		}
		_, err := w.p.App.Servers.ApplyResult(t.Context(), tx, w.node, &daemonv1.CommandResult{CommandId: command, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM servers.servers WHERE id=$1`, w.server) != 0 {
		t.Fatal("confirmed server deletion did not purge the server")
	}
}

func TestSagaUsesBoundedPoolAndReleasesSessionLock(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil)
	d := w.reserve(h, "pool")
	cfg := w.p.Pool.Config()
	cfg.MaxConns, cfg.MinConns = 1, 0
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	w.s.Pool = pool
	w.s.Client.Protection = func(context.Context) (databases.Protection, error) {
		if pool.Stat().AcquiredConns() != 1 {
			t.Error("saga advisory lock uses an unbudgeted backend")
		}
		return databases.Protection{}, errors.New("fixture unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if wait, err := w.s.Advance(ctx, *d.CurrentOperationID); err != nil || wait != time.Minute {
		t.Fatalf("advance with one pooled connection: %s %v", wait, err)
	}
	var locks int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE pid=pg_backend_pid() AND locktype='advisory'`).Scan(&locks); err != nil || locks != 0 {
		t.Fatalf("pooled session retained advisory lock: %d %v", locks, err)
	}
}
