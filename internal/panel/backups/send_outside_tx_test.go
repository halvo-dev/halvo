package backups_test

import (
	"context"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// guardedSender checks for an open transaction before every send (parity
// D2-06, FT-R2) and records the last command.
type guardedSender struct {
	guard *paneltest.TxGuard
	cmd   *daemonv1.Command
}

func (s *guardedSender) SendEpoch(ctx context.Context, _ string, _ int64, cmd *daemonv1.Command) error {
	s.guard.Check(ctx, "SendEpoch "+cmd.GetCommandId())
	s.cmd = proto.Clone(cmd).(*daemonv1.Command)
	return nil
}

// Parity D2-06 (FT-R2; SPEC-0006 D2): backup commands (the backup itself,
// a restore and the node management effects of the repository) are outbox
// rows; the delivery jobs send them with no transaction open.
func TestBackupCommandsAreNeverSentInsideATransaction(t *testing.T) {
	w := opsWorld(t, 5)
	ctx := t.Context()
	sender := &guardedSender{guard: &paneltest.TxGuard{Pool: w.p.Pool}}
	// Positive control: the guard sees an open transaction.
	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	sender.guard.Check(ctx, "positive control")
	_ = tx.Rollback(ctx)
	if v := sender.guard.Violations(); len(v) != 1 {
		t.Fatalf("the guard does not see an open transaction: %q", v)
	}
	operation := func(operationID string) {
		t.Helper()
		var id string
		if err := w.p.Pool.QueryRow(ctx, `SELECT id FROM backups.operation_commands WHERE operation_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, operationID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		sender.cmd = nil
		w.s.Sender = sender
		_ = w.s.DeliverOperation(ctx, id)
		if sender.cmd == nil {
			t.Fatalf("operation %s: no command sent", operationID)
		}
	}

	b := w.createBackup(t, false)
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET state='ready',credential_ready=true WHERE server_id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	operation(b.Id)
	cmd := sender.cmd
	if _, err := w.p.App.NodeLink.Process(ctx, w.node, 1, paneltest.Accepted(cmd.CommandId, w.p.Clock.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	w.succeedBackup(t, b, cmd, false)

	r, err := w.s.Restore(ctx, w.subj, w.server, b.Id, "merge", false)
	if err != nil {
		t.Fatal(err)
	}
	operation(r.Id)

	rows, err := w.p.Pool.Query(ctx, `SELECT command_id FROM backups.management_commands WHERE state NOT IN ('succeeded','failed')`)
	if err != nil {
		t.Fatal(err)
	}
	var management []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		management = append(management, id)
	}
	rows.Close()
	for _, id := range management {
		_ = w.s.DeliverManagement(ctx, id)
	}
	if n := sender.guard.Checks(); n < 3+len(management) {
		t.Fatalf("only %d guarded sends", n)
	}
	if v := sender.guard.Violations(); len(v) != 0 {
		t.Fatalf("backup commands sent inside a transaction: %q", v)
	}
	t.Logf("guarded sends: %d (management %d)", sender.guard.Checks(), len(management))
}
