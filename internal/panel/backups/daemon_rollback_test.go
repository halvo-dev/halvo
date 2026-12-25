package backups_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A daemon rolled back from v1.13 keeps its journal, so the result of a backup
// that finished before the rollback still carries tree_id. The older contract
// must not cost the backup: the field is stripped, the result is applied.
//
// Task: TASK-0511
func TestTASK0511BackupResultAfterADaemonRollback(t *testing.T) {
	for _, path := range []string{"hello", "stream"} {
		for _, tree := range []string{"", strings.Repeat("b", 64)} {
			t.Run(fmt.Sprintf("%s, tree_id of %d bytes", path, len(tree)), func(t *testing.T) {
				w := opsWorld(t, 5)
				d := w.p.EnrollNode("rolled-back")
				d.MustHello(t)
				w.node = d.NodeID
				w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
				if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=5 WHERE id=$1`, w.server); err != nil {
					t.Fatal(err)
				}
				b := w.createBackup(t, false)
				cmd := w.deliverBackup(t, b)
				attempt, snapshot := cmd.GetBackupServer().GetAttemptId(), strings.Repeat("a", 64)
				result := paneltest.ResultMsg(cmd.GetCommandId(), "")
				result.CompletedAt = timestamppb.New(w.p.Clock.Now())
				result.Backup = &daemonv1.BackupOutcome{SnapshotId: snapshot, BytesAdded: 10, TotalBytes: 100, Files: 2, TreeId: tree, Receipt: &daemonv1.BackupReceipt{
					AttemptId: attempt, SnapshotId: snapshot, Summary: fmt.Appendf(nil, `{"message_type":"summary","snapshot_id":%q}`, snapshot)}}
				settled := func() bool {
					t.Helper()
					var state, stored string
					if err := w.p.Pool.QueryRow(t.Context(), `SELECT state, coalesce(snapshot_id,'') FROM backups.backups WHERE id=$1`, b.Id).Scan(&state, &stored); err != nil {
						t.Fatal(err)
					}
					return state == "succeeded" && stored == snapshot
				}
				if path == "hello" {
					if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmd.GetCommandId(), AttemptId: attempt, Result: result}}); err != nil {
						t.Fatal(err)
					}
					if !settled() {
						t.Error("the finished backup was not settled")
					}
					return
				}
				s := d.Connect(t)
				if err := s.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
					t.Fatal(err)
				}
				paneltest.Eventually(t, 10*time.Second, "the finished backup to be settled", settled)
			})
		}
	}
}
