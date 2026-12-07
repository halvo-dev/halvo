package servers_test

import (
	"net/http"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// fakeSource is a source daemon that processes its commands strictly in
// arrival order, as the real daemon's server actor does: while the
// transfer's write fence is held a start is refused with
// server_transferring (D35(5)); CancelTransfer releases the fence and
// keeps the server stopped; a start without a fence runs the server.
type fakeSource struct {
	w      *tw
	stream *paneltest.Stream
	fenced bool
	seq    uint64
}

// run delivers the commands in order and answers each one.
func (f *fakeSource) run(cmdIDs ...string) {
	f.w.t.Helper()
	for _, id := range cmdIDs {
		c := f.w.deliver(f.stream, id)
		switch {
		case c.GetCancelTransfer() != nil:
			f.fenced = false
			f.w.result(f.w.src, id, "", func(r *daemonv1.CommandResult) {
				r.CancelTransfer = &daemonv1.CancelTransferOutcome{FenceReleased: true}
			})
		case c.GetStartServer() != nil && f.fenced:
			f.w.result(f.w.src, id, "server_transferring", nil)
		case c.GetStartServer() != nil:
			f.w.result(f.w.src, id, "", nil)
			f.seq++
			f.w.mustAs(f.w.src, paneltest.Event(f.w.src.Epoch, f.seq, f.w.srv, daemonv1.ServerState_SERVER_STATE_RUNNING))
		default:
			f.w.t.Fatalf("fake source: unexpected command %v", c)
		}
	}
}

// SPEC-0011 D24, D35(5) (TASK-0110 E2E, D24 step "the source runs"): a
// revert reaches reverted only after the source confirmed its
// CancelTransfer (fence released). Until then the server stays in the
// conflict state, so the owner's start can never reach the source ahead of
// the CancelTransfer and be refused there with server_transferring. The
// source's fence release also replaces the runtime_state unknown that the
// revert wrote with the real state (stopped, D9), so the server is never
// left unknown.
func TestTransferRevertWaitsForSourceFenceRelease(t *testing.T) {
	w := newTW(t)
	owner := w.p.Login(w.owner)
	src := &fakeSource{w: w, stream: w.src.Connect(t), fenced: true}
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
	w.advance(id)
	w.wantState("commit_failed", id, servers.TransferCommitFailed)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin})
	wantStatus(t, "revert", res, http.StatusAccepted, "")
	w.advance(id)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING))
	w.advance(id)
	if w.nodeOf(w.srv) != w.src.NodeID {
		t.Fatal("the revert transaction did not move the server back to the source")
	}
	cancel := w.cleanupCmd(id, w.src.NodeID)
	if got := w.str(`SELECT action FROM servers.commands WHERE id=$1`, cancel); got != servers.ActionTransferCancel {
		t.Fatalf("source cleanup %s", got)
	}

	power := func() paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.srv + "/power", Cookie: owner,
			Body: map[string]string{"action": "start"}})
	}
	// The source has not confirmed its CancelTransfer: the revert is not
	// finished and a start is refused by the panel, not by the source.
	res = power()
	if res.Status == http.StatusAccepted {
		// What the E2E saw: the start reaches the source before its
		// CancelTransfer and the source refuses it.
		start := commandID(t, res)
		src.run(start, cancel)
		t.Fatalf("start admitted before the source released its fence (transfer %s); the source answered %q",
			w.state(id), w.str(`SELECT error_code FROM servers.commands WHERE id=$1`, start))
	}
	wantStatus(t, "start before the source's fence release", res, http.StatusConflict, "server_transferring")
	w.wantState("reverting until the source confirmed", id, servers.TransferReverting)

	src.run(cancel)
	w.advance(id)
	w.wantState("reverted", id, servers.TransferReverted)
	if got := w.str(`SELECT runtime_state FROM servers.servers WHERE id=$1`, w.srv); got != "offline" {
		t.Fatalf("runtime_state %s after the source's fence release, want offline", got)
	}

	// The source runs (D24, D37 AC-03 (a)).
	res = power()
	wantStatus(t, "start after the revert", res, http.StatusAccepted, "")
	start := commandID(t, res)
	src.run(start)
	if got := w.str(`SELECT status FROM servers.commands WHERE id=$1`, start); got != servers.StatusSucceeded {
		t.Fatalf("start %s (%s)", got, w.str(`SELECT error_code FROM servers.commands WHERE id=$1`, start))
	}
	if got := w.str(`SELECT runtime_state FROM servers.servers WHERE id=$1`, w.srv); got != "running" {
		t.Fatalf("runtime_state %s, want running", got)
	}
}

// sourceReleased answers the source's CancelTransfer of a revert with its
// fence release and advances the transfer (D24).
func (w *tw) sourceReleased(id string) {
	w.t.Helper()
	w.wantState("reverting until the source confirmed", id, servers.TransferReverting)
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", func(r *daemonv1.CommandResult) {
		r.CancelTransfer = &daemonv1.CancelTransferOutcome{FenceReleased: true}
	})
	w.advance(id)
}
