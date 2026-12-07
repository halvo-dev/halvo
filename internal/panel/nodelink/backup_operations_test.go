package nodelink_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

func TestRejectedOperationKeepsStreamAndAdvancesOnlyDurablePrefix(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("operation-rejection")
	d.MustHello(t)
	server, _ := p.CreateServer(admin, d.NodeID, "")
	s := d.Connect(t)
	for seq := uint64(1); seq <= 3; seq++ {
		e := &daemonv1.OperationEvent{Epoch: 1, Seq: seq}
		if seq == 1 {
			e.Event = &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{}}
		}
		if seq == 3 {
			e.Epoch = 2 // payload epoch is invalid; authenticated stream stays up.
		}
		if err := s.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_OperationEvent{OperationEvent: e}}); err != nil {
			t.Fatal(err)
		}
		m, err := s.Next(t)
		if err != nil || m.GetOperationEventAck().GetSeq() != seq {
			t.Fatalf("rejection ack %d: %v %v", seq, m, err)
		}
	}
	if got := strings.Count(p.Logs.String(), "invalid OperationEvent rejected"); got != 1 {
		t.Fatalf("rejection log was not throttled per node: %d", got)
	}
	p.Clock.Advance(time.Minute)
	if a, err := p.App.NodeLink.ProcessOperation(t.Context(), d.NodeID, 1, &daemonv1.OperationEvent{Epoch: 1, Seq: 4}); err != nil || a.GetSeq() != 4 {
		t.Fatalf("next rejection: %v %v", a, err)
	}
	if got := strings.Count(p.Logs.String(), "invalid OperationEvent rejected"); got != 2 {
		t.Fatalf("rejection log did not resume: %d", got)
	}
	// An unavailable download consumer must retain its event for later replay.
	p.App.NodeLink.BackupDownloadOutcome = nil
	e := &daemonv1.OperationEvent{Epoch: 1, Seq: 5, Event: &daemonv1.OperationEvent_Download{Download: &daemonv1.BackupDownloadOutcome{}}}
	if a, err := p.App.NodeLink.ProcessOperation(t.Context(), d.NodeID, 1, e); err != nil || a != nil {
		t.Fatalf("unwired download was acked or closed stream: %v %v", a, err)
	}
	if err := s.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_OperationEvent{OperationEvent: e}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(paneltest.Event(1, 1, server, starting)); err != nil {
		t.Fatal(err)
	}
	if a := ack(t, s); a.GetSeq() != 1 {
		t.Fatal("normal state event did not progress on the same stream")
	}
	var cursor int64
	if err := p.Pool.QueryRow(t.Context(), `SELECT seq FROM nodelink.operation_event_cursors WHERE node_id=$1`, d.NodeID).Scan(&cursor); err != nil || cursor != 4 {
		t.Fatalf("unwired download lost its replay cursor: %d %v", cursor, err)
	}
}

func TestOperationRejectionRollsBackConsumerAndKeepsStorageErrorsUnacked(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("consumer-rollback")
	d.MustHello(t)
	cause := error(problem.New(apierrors.Forbidden, "invalid outcome"))
	p.App.NodeLink.BackupDownloadOutcome = func(ctx context.Context, tx pgx.Tx, node string, _ int64, _ *daemonv1.BackupDownloadOutcome) error {
		if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET name='partial-rejected-outcome' WHERE id=$1`, node); err != nil {
			return err
		}
		return cause
	}
	e := &daemonv1.OperationEvent{Epoch: 1, Seq: 1, Event: &daemonv1.OperationEvent_Download{Download: &daemonv1.BackupDownloadOutcome{}}}
	if a, err := p.App.NodeLink.ProcessOperation(t.Context(), d.NodeID, 1, e); err != nil || a.GetSeq() != 1 {
		t.Fatalf("domain rejection closed the stream: %v %v", a, err)
	}
	var name string
	if err := p.Pool.QueryRow(t.Context(), `SELECT name FROM infra.nodes WHERE id=$1`, d.NodeID).Scan(&name); err != nil || name == "partial-rejected-outcome" {
		t.Fatal("semantic rejection committed partial consumer state")
	}
	cause = errors.New("storage temporarily unavailable")
	e.Seq = 2
	if a, err := p.App.NodeLink.ProcessOperation(t.Context(), d.NodeID, 1, e); err == nil || a != nil {
		t.Fatalf("storage failure was acknowledged: %v %v", a, err)
	}
	var cursor int64
	if err := p.Pool.QueryRow(t.Context(), `SELECT seq FROM nodelink.operation_event_cursors WHERE node_id=$1`, d.NodeID).Scan(&cursor); err != nil || cursor != 1 {
		t.Fatal("storage failure advanced the durable cursor")
	}
}
