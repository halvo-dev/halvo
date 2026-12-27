package backups_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// raceBehind lets first and then second wait for the row that the query hold
// locks, in this order, and then releases it. Without a common lock order, first
// gets the row and second already holds what first needs next.
func (w *world) raceBehind(t *testing.T, hold, id string, first, second func() error) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rolled back below
	if _, err := tx.Exec(ctx, hold, id); err != nil {
		t.Fatal(err)
	}
	outcomes := make([]chan error, 2)
	for i, run := range []func() error{first, second} {
		outcomes[i] = make(chan error, 1)
		go func() { outcomes[i] <- run() }()
		paneltest.Eventually(t, 10*time.Second, "lock waits", func() bool {
			if len(outcomes[i]) > 0 {
				t.Fatalf("transaction %d did not wait: %v", i, <-outcomes[i])
			}
			var n int
			if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n > i
		})
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for i, what := range []string{"first", "second"} {
		err := paneltest.Outcome(t, outcomes[i])
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "40P01" {
			t.Errorf("%s transaction: deadlock detected (%s): %s", what, pe.Where, pe.Detail)
		} else if err != nil {
			t.Errorf("%s transaction: %v (deadlock logged: %t)", what, err, strings.Contains(w.p.Logs.String(), "deadlock detected"))
		}
	}
}

func (w *world) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := w.p.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (w *world) saveRecovery() error {
	return w.s.ConfigureRecovery(context.Background(), slices.Repeat([]byte{7}, 32), false)
}

const (
	holdServer     = `SELECT id FROM servers.servers WHERE id=$1 FOR UPDATE`
	holdRepository = `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`
)

// The deletion of a repository deletes the restores of its backups, which
// clears the latest restore of the servers they went to. These servers are
// locked in ID order before that, like by an egg update
// (internal/panel/doc.go).
// Task: TASK-0656 AC-01
func TestRepositoryDeletionVersusEggUpdateLockOrder(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.succeedBackup(t, b, cmd, false)
	repo := cmd.GetBackupServer().Repository.RepositoryId
	other, _ := w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	if other <= w.server {
		t.Fatalf("server IDs are not in the order of their creation: %s, %s", w.server, other)
	}
	// The higher server was restored first.
	for _, srv := range []string{other, w.server} {
		restore := ids.New(ids.Restore)
		w.exec(t, `INSERT INTO backups.restores(id,server_id,backup_id,mode,state,created_at) VALUES($1,$2,$3,'merge','succeeded',now())`, restore, srv, b.Id)
		w.exec(t, `UPDATE servers.servers SET latest_restore_id=$2 WHERE id=$1`, srv, restore)
	}
	w.exec(t, `UPDATE backups.repositories SET server_id=NULL,delete_requested=true WHERE id=$1`, repo)
	if err := os.MkdirAll(filepath.Join(w.root, repo), 0o700); err != nil {
		t.Fatal(err)
	}

	var egg string
	var version int64
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT DISTINCT e.id,e.version FROM eggs.eggs e JOIN servers.servers s ON s.egg_id=e.id`).Scan(&egg, &version); err != nil {
		t.Fatal(err)
	}
	w.raceBehind(t, holdServer, other,
		func() error { return w.s.DeleteRepository(context.Background(), repo) },
		func() error {
			def := paneltest.EggDefinition()
			def.Name = "Renamed egg"
			_, err := w.p.App.Eggs.Update(context.Background(), w.subj, egg, version, def)
			return err
		})
	var repositories, linked int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM backups.repositories),(SELECT count(*) FROM servers.servers WHERE latest_restore_id IS NOT NULL)`).Scan(&repositories, &linked); err != nil {
		t.Fatal(err)
	}
	if repositories != 0 || linked != 0 {
		t.Errorf("%d repositories and %d servers with a latest restore left, want none", repositories, linked)
	}
}

// The result of a safety backup holds the repository of the node's current
// target and starts the restore, which needs the one of the restored backup.
// Task: TASK-0656 AC-01
func TestRecoverySettingsVersusSafetyBackupResultLockOrder(t *testing.T) {
	w := opsWorld(t, 5)
	restored := w.createBackup(t, false)
	w.succeedBackup(t, restored, w.deliverBackup(t, restored), false)
	root, gateway := t.TempDir(), "https://second.example.test"
	second, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "second", Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &gateway})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &second.Id); err != nil {
		t.Fatal(err)
	}
	out, err := w.s.RestoreWithSafetyBackup(t.Context(), w.subj, w.server, restored.Id, "merge", false)
	if err != nil {
		t.Fatal(err)
	}
	cmd := w.deliverBackup(t, out.PreBackup)
	snapshot := strings.Repeat("c", 64)
	result := paneltest.ResultMsg(cmd.CommandId, "")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.Backup = &daemonv1.BackupOutcome{SnapshotId: snapshot, BytesAdded: 10, TotalBytes: 100, Files: 2, Receipt: &daemonv1.BackupReceipt{
		AttemptId: cmd.GetBackupServer().AttemptId, SnapshotId: snapshot, Summary: []byte(`{"message_type":"summary","snapshot_id":"` + snapshot + `"}`)}}

	w.raceBehind(t, holdRepository, cmd.GetBackupServer().Repository.RepositoryId,
		func() error {
			_, err := w.p.App.NodeLink.Process(context.Background(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}})
			return err
		}, w.saveRecovery)
	if state, _, commands, failures := safetyState(t, w, out.Restore.Id); state != "pending" || commands != 1 || failures != 0 {
		t.Errorf("restore after the safety backup: %s, %d commands, %d failures, want a queued one", state, commands, failures)
	}
}

// These transactions write several repositories with one statement, in the
// order of the table.
// Task: TASK-0656 AC-01
func TestRecoverySettingsVersusRepositoryWritesLockOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(ctx context.Context, w *world, tx pgx.Tx) error
	}{
		{"server deletion", func(ctx context.Context, w *world, tx pgx.Tx) error {
			return w.s.DeleteServerBackupsTx(ctx, tx, w.server, true)
		}},
		{"enrollment", func(ctx context.Context, w *world, tx pgx.Tx) error {
			return w.s.RotateNodeCredentialsTx(ctx, tx, w.node, 99)
		}},
		{"cleaned transfer source", func(ctx context.Context, w *world, tx pgx.Tx) error {
			return w.s.TransferSourceCleanedTx(ctx, tx, w.server, w.node)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := opsWorld(t, 5)
			repos := []string{ids.New(ids.BackupRepository), ids.New(ids.BackupRepository)}
			slices.Sort(repos)
			for _, repo := range []string{repos[1], repos[0]} {
				target := ids.New(ids.BackupTarget)
				w.exec(t, `INSERT INTO backups.targets(id,name,kind,created_at) VALUES($1,$1,'node_local',now())`, target)
				w.exec(t, `INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES($1,$2,$2,'x',$3,$4,$1,'fixture',$1,'fixture','ready',1024,now())`, repo, w.server, target, w.node)
			}
			// Known to be small, the table is read as a whole and not in the
			// order of an index.
			w.exec(t, `ANALYZE backups.repositories`)
			w.raceBehind(t, holdRepository, repos[1], func() error {
				ctx := context.Background()
				return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return tc.run(ctx, w, tx) })
			}, w.saveRecovery)
		})
	}
}
