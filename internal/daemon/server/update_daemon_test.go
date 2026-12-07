package server

import (
	"context"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type fakeUpdates struct {
	submitted []*daemonv1.Command
	reports   []*daemonv1.ConnectRequest
}

func (f *fakeUpdates) Submit(_ context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	f.submitted = append(f.submitted, c)
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandAccepted{CommandAccepted: &daemonv1.CommandAccepted{CommandId: c.GetCommandId()}}}, nil
}

func (f *fakeUpdates) Reports() []*daemonv1.ConnectRequest { return f.reports }

func selfUpdateCommand() *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)),
		Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{RunId: ids.New(ids.UpdateRun), Version: "1.1.0", Channel: daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE}}}
}

// SPEC-0012 D16: UpdateDaemon is a node command on its own lane, routed to
// the self-update, never to a server actor.
func TestUpdateDaemonRoutesToTheSelfUpdate(t *testing.T) {
	c := selfUpdateCommand()
	id, action, generation, err := ValidateCommand(c)
	if err != nil || id != ActionUpdateDaemon || action != ActionUpdateDaemon || generation != 0 {
		t.Fatalf("ValidateCommand = %q %q %d %v", id, action, generation, err)
	}
	if _, _, _, err = ValidateCommand(&daemonv1.Command{CommandId: c.GetCommandId(), ExpiresAt: c.GetExpiresAt(), Action: &daemonv1.Command_UpdateDaemon{}}); err == nil {
		t.Fatal("an empty UpdateDaemon validated")
	}
	h := newHarness(t, true)
	defer h.close()
	// Without the self-update: not_implemented.
	if _, err = h.m.Submit(t.Context(), c); err == nil || err.Error() != "not_implemented" {
		t.Fatalf("Submit without Updates = %v", err)
	}
	updates := &fakeUpdates{reports: []*daemonv1.ConnectRequest{{Msg: &daemonv1.ConnectRequest_UpdateStatus{UpdateStatus: &daemonv1.UpdateStatus{RunId: c.GetUpdateDaemon().GetRunId()}}}}}
	h.m.options.Updates = updates
	reply, err := h.m.Submit(t.Context(), c)
	if err != nil || reply.GetCommandAccepted().GetCommandId() != c.GetCommandId() || len(updates.submitted) != 1 {
		t.Fatalf("Submit = %v, %v", reply, err)
	}
	h.m.mu.Lock()
	actors := len(h.m.actors)
	h.m.mu.Unlock()
	if actors != 0 {
		t.Fatalf("UpdateDaemon created %d server actors", actors)
	}
	reports, err := h.m.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range reports {
		found = found || r.GetUpdateStatus().GetRunId() == c.GetUpdateDaemon().GetRunId()
	}
	if !found {
		t.Fatalf("Reports = %v", reports)
	}
}

// D16: an open UpdateDaemon journal entry survives a daemon restart
// untouched (the self-update settles it), and its result is reported in
// Hello with the outcome.
func TestUpdateDaemonJournalAcrossRestartAndHello(t *testing.T) {
	h := newHarness(t, true)
	defer h.close()
	h.m.Close()
	now := time.Now()
	c := selfUpdateCommand()
	if _, _, err := h.s.Accept(t.Context(), &store.Command{ID: c.GetCommandId(), Action: ActionUpdateDaemon, ReceivedAt: now, ExecutionDeadline: now.Add(time.Hour)}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	manager, err := New(t.Context(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = manager
	open, err := h.s.Command(t.Context(), c.GetCommandId())
	if err != nil || open.Phase != "accepted" {
		t.Fatalf("restart touched the update command: %+v %v", open, err)
	}
	manager.mu.Lock()
	actors := len(manager.actors)
	manager.mu.Unlock()
	if actors != 0 {
		t.Fatalf("restart created %d actors for the update command", actors)
	}
	snapshot, err := manager.HelloSnapshot(t.Context())
	if err != nil || len(snapshot.GetCommands()) != 1 || !snapshot.GetCommands()[0].GetOpen() {
		t.Fatalf("Hello = %v %v", snapshot.GetCommands(), err)
	}
	outcome := &daemonv1.UpdateDaemonOutcome{RunId: c.GetUpdateDaemon().GetRunId(), FromVersion: "1.0.0", ToVersion: "1.1.0", PhaseReached: daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED}
	data, _ := proto.Marshal(outcome)
	open.Phase, open.Outcome, open.CompletedAt, open.UpdateDaemon = "done", daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, now, data
	if err = h.s.Commit(t.Context(), nil, []*store.Command{open}, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err = manager.HelloSnapshot(t.Context())
	if err != nil || len(snapshot.GetCommands()) != 1 || !proto.Equal(snapshot.GetCommands()[0].GetResult().GetUpdateDaemon(), outcome) {
		t.Fatalf("Hello = %v %v", snapshot.GetCommands(), err)
	}
}

// D16: a finished daemon update result is listed before routine results, so
// a node with a full journal still settles its run from Hello.
func TestBoundedStatusesKeepUpdateDaemonResults(t *testing.T) {
	now := time.Now()
	var commands []*store.Command
	for i := range HelloCommandLimit {
		commands = append(commands, &store.Command{ID: ids.New(ids.Command), ServerID: ids.New(ids.Server), Action: "start", Phase: "done", CompletedAt: now.Add(time.Duration(i) * time.Second)})
	}
	data, _ := proto.Marshal(&daemonv1.UpdateDaemonOutcome{PhaseReached: daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK})
	update := &store.Command{ID: ids.New(ids.Command), Action: ActionUpdateDaemon, Phase: "done", CompletedAt: now.Add(-time.Hour), UpdateDaemon: data, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED}
	statuses, _ := boundedStatuses(append(commands, update))
	for _, s := range statuses {
		if s.GetCommandId() == update.ID {
			if s.GetResult().GetUpdateDaemon().GetPhaseReached() != daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK {
				t.Fatalf("result %v", s.GetResult())
			}
			return
		}
	}
	t.Fatal("the daemon update result was crowded out of Hello")
}
