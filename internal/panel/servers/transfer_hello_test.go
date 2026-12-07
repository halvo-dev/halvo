package servers_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The target's Hello after a link break replays the command statuses of a
// canceled transfer: the PrepareTransferIn of a stale attempt (failed, with
// its outcome) and the target's CancelTransfer. They are settled as stale
// and never refuse the Hello (TASK-0110 E2E).
func TestTransferHelloStaleAttemptEntries(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	prep := w.cmd(id, "prepare_command_id")
	w.accept(w.dst, prep)
	w.advance(id)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/cancel", Cookie: w.admin})
	wantStatus(t, "cancel", res, http.StatusAccepted, "")
	w.advance(id)
	tgt := w.cleanupCmd(id, w.dst.NodeID)
	deadline := timestamppb.New(w.p.Clock.Now().Add(time.Hour))
	prepRes := paneltest.ResultMsg(prep, "transfer_target_unavailable")
	prepRes.PrepareTransferIn = &daemonv1.PrepareTransferInOutcome{Attempt: 1}
	cancelRes := paneltest.ResultMsg(tgt, "")
	cancelRes.CancelTransfer = &daemonv1.CancelTransferOutcome{State: daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING}
	entries := []*daemonv1.CommandStatus{
		{CommandId: prep, Result: prepRes, ExecutionDeadline: deadline},
		{CommandId: tgt, Result: cancelRes, ExecutionDeadline: deadline},
	}
	hello := func(what string) {
		t.Helper()
		if _, err := w.dst.Hello(nil, entries); err != nil {
			t.Fatalf("%s: %v\n%s", what, err, w.p.Logs.String())
		}
	}
	hello("Hello while canceling")
	w.advance(id)
	w.wantState("waits for the source", id, servers.TransferCanceling)
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", func(r *daemonv1.CommandResult) {
		r.CancelTransfer = &daemonv1.CancelTransferOutcome{FenceReleased: true}
	})
	w.advance(id)
	w.wantState("canceled", id, servers.TransferCanceled)
	// The node keeps the entries for days: every later Hello replays them
	// against the settled transfer.
	for range 2 {
		hello("Hello after the cancel")
		w.advance(id)
	}
	w.wantState("still canceled", id, servers.TransferCanceled)
	if got := w.str(`SELECT status FROM servers.commands WHERE id=$1`, tgt); got != servers.StatusSucceeded {
		t.Fatalf("target cancel command %s, want succeeded", got)
	}
	if strings.Contains(w.p.Logs.String(), "invalid Hello command entry discarded") {
		t.Fatalf("a valid transfer entry was discarded:\n%s", w.p.Logs.String())
	}
}
