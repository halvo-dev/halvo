package nodelink_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A Hello reaches the repositories of several servers in the order of its
// entries. Saving the recovery settings locks every repository in ID order and
// holds no node row, so it waits for the whole Hello instead
// (internal/panel/doc.go).
// Task: TASK-0656 AC-01
func TestHelloVersusRecoverySettingsLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// prepare returns an entry for each server, and what they lead to.
		prepare func(t *testing.T, w *orderWorld, repos []string) (entries []*daemonv1.CommandStatus, check func())
	}{
		{"backup operations", func(t *testing.T, w *orderWorld, repos []string) ([]*daemonv1.CommandStatus, func()) {
			var entries []*daemonv1.CommandStatus
			for _, repo := range repos {
				var id string
				if err := w.p.Pool.QueryRow(t.Context(), `UPDATE backups.operation_commands SET state='uncertain' WHERE repository_id=$1 RETURNING id`, repo).Scan(&id); err != nil {
					t.Fatal(err)
				}
				entries = append(entries, &daemonv1.CommandStatus{CommandId: id, Result: paneltest.ResultMsg(id, "backup_failed")})
			}
			return entries, func() {
				if n := w.count(t, `SELECT count(*) FROM backups.operation_commands WHERE state = 'failed'`); n != 2 {
					t.Errorf("%d operations settled, want 2", n)
				}
			}
		}},
		// No entry names a backup operation.
		{"deleted servers", func(t *testing.T, w *orderWorld, repos []string) ([]*daemonv1.CommandStatus, func()) {
			var entries []*daemonv1.CommandStatus
			for _, repo := range repos {
				var srv, id string
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT server_id FROM backups.repositories WHERE id=$1`, repo).Scan(&srv); err != nil {
					t.Fatal(err)
				}
				w.exec(t, `UPDATE servers.servers SET provisioning='ready', runtime_state='offline' WHERE id=$1`, srv)
				if _, err := w.p.App.Servers.DeleteServer(t.Context(), w.subj, srv, false, nil, func(string) ([]byte, error) { return []byte("{}"), nil }); err != nil {
					t.Fatal(err)
				}
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM servers.commands WHERE server_id=$1 AND action='delete'`, srv).Scan(&id); err != nil {
					t.Fatal(err)
				}
				entries = append(entries, &daemonv1.CommandStatus{CommandId: id, Result: paneltest.ResultMsg(id, "")})
			}
			return entries, func() {
				if n := w.count(t, `SELECT count(*) FROM servers.servers`); n != 0 {
					t.Errorf("%d servers left, want 0", n)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newOrderWorld(t)
			for _, srv := range w.srvs {
				w.operation(t, srv, w.d.NodeID, "succeeded")
			}
			rows, err := w.p.Pool.Query(t.Context(), `SELECT id FROM backups.repositories ORDER BY id`)
			if err != nil {
				t.Fatal(err)
			}
			repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || len(repos) != 2 {
				t.Fatalf("%d repositories: %v", len(repos), err)
			}
			slices.Reverse(repos)
			entries, check := tc.prepare(t, w, repos)

			// Both transactions wait for the higher repository, the Hello first.
			ctx := context.Background()
			hold, err := w.p.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer hold.Rollback(ctx) //nolint:errcheck // rolled back below
			if _, err := hold.Exec(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repos[0]); err != nil {
				t.Fatal(err)
			}
			hello, settings := make(chan error, 1), make(chan error, 1)
			go func() {
				_, err := w.d.Hello(nil, entries)
				hello <- err
			}()
			w.waiting(t, 1)
			go func() {
				settings <- w.p.App.Backups.ConfigureRecovery(ctx, slices.Repeat([]byte{7}, 32), false)
			}()
			w.waiting(t, 2)
			if err := hold.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := paneltest.Outcome(t, hello); err != nil {
				t.Errorf("Hello: %v (deadlock logged: %t)", err, strings.Contains(w.p.Logs.String(), "deadlock detected"))
			}
			if err := paneltest.Outcome(t, settings); err != nil {
				t.Errorf("recovery settings: %v", err)
			}
			check()
			if n := w.count(t, `SELECT count(DISTINCT repository_id) FROM backups.recovery_rotations`); n != 2 {
				t.Errorf("%d repositories with the recovery key, want 2", n)
			}
		})
	}
}

// waiting waits until n transactions wait for a lock.
func (w *orderWorld) waiting(t *testing.T, n int) {
	t.Helper()
	paneltest.Eventually(t, 10*time.Second, "lock waits", func() bool {
		return w.count(t, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) >= n
	})
}
