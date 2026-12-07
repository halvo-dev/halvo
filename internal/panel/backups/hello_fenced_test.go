package backups_test

import (
	"testing"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// TASK-0110 E2E: the daemon fences every finished restore and reports its
// receipt with fenced=true. The panel refused that entry as invalid and with
// it the whole Hello; the receipt now settles the restore with its own
// outcome, not as interrupted, on every replay.
func TestFencedRestoreReceiptReplayedThroughHello(t *testing.T) {
	w := opsWorld(t, 30)
	d := w.p.EnrollNode("fenced-restore-replay")
	d.MustHello(t)
	w.node = d.NodeID
	w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=30 WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	source := w.createBackup(t, false)
	w.succeedBackup(t, source, w.deliverBackup(t, source), false)
	r, err := w.s.Restore(t.Context(), w.subj, w.server, source.Id, "replace", true)
	if err != nil {
		t.Fatal(err)
	}
	id := operationID(t, w, r.Id)
	_ = w.s.DeliverOperation(t.Context(), id)
	result := paneltest.ResultMsg(id, "restore_verification_failed")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_EXTRACTING}
	for i := range 2 {
		if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: id, AttemptId: r.Id, Fenced: true, Result: result}}); err != nil {
			t.Fatalf("Hello %d with a fenced restore receipt: %v", i, err)
		}
	}
	var state, code, commandState string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT r.state,r.error_code,c.state FROM backups.restores r JOIN backups.operation_commands c ON c.operation_id=r.id WHERE r.id=$1`, r.Id).Scan(&state, &code, &commandState); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || code != "restore_verification_failed" || commandState != "failed" {
		t.Fatalf("fenced receipt settled the restore as %s/%s (command %s), want failed/restore_verification_failed", state, code, commandState)
	}
}
