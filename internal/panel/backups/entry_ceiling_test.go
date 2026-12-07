package backups_test

import (
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0006 D111 (T-K06): the panel persists the node's entry count and
// restorable-entry ceiling with the receipt, exposes both on the backup at the
// boundary (ceiling, ceiling + 1), stores an older daemon's 0/0 as unknown and
// rejects inconsistent counts instead of trusting them.
func TestBackupEntryCeilingPersistedAndRevalidated(t *testing.T) {
	const ceiling = 2_097_152
	w := opsWorld(t, 10)
	w.s.ThrottleLimit = 1000
	for i, tc := range []struct {
		name             string
		entries, ceiling uint64
		files            uint64
		state            string
		want             *int64
	}{
		{"at-ceiling", ceiling, ceiling, 2, "succeeded", ptr(int64(ceiling))},
		{"ceiling-plus-one", ceiling + 1, ceiling, 2, "succeeded", ptr(int64(ceiling + 1))},
		{"older-daemon", 0, 0, 2, "succeeded", nil},
		{"entries-without-ceiling", 5, 0, 2, "failed", nil},
		{"fewer-entries-than-files", 1, ceiling, 2, "failed", nil},
		{"entries-overflow", 1 << 63, ceiling, 2, "failed", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			snapshot := strings.Repeat(string("0123456789abcdef"[i]), 64)
			result := paneltest.ResultMsg(cmd.CommandId, "")
			result.CompletedAt = timestamppb.New(w.p.Clock.Now())
			result.Backup = &daemonv1.BackupOutcome{SnapshotId: snapshot, TotalBytes: 100, Files: tc.files, Entries: tc.entries, RestorableEntryCeiling: tc.ceiling, Receipt: &daemonv1.BackupReceipt{AttemptId: cmd.GetBackupServer().AttemptId, SnapshotId: snapshot, Summary: []byte(fmt.Sprintf(`{"message_type":"summary","snapshot_id":%q}`, snapshot))}}
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
				t.Fatal(err)
			}
			got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id)
			if err != nil || string(got.State) != tc.state {
				t.Fatalf("state %s %v", got.State, err)
			}
			if (got.Entries == nil) != (tc.want == nil) || got.Entries != nil && *got.Entries != *tc.want {
				t.Fatalf("entries %v want %v", got.Entries, tc.want)
			}
			if (got.RestorableEntryCeiling == nil) != (tc.want == nil) || got.RestorableEntryCeiling != nil && *got.RestorableEntryCeiling != ceiling {
				t.Fatalf("ceiling %v", got.RestorableEntryCeiling)
			}
		})
	}
}
