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

func nodeCommand() *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_ApplyNodeSettings{ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: &daemonv1.NodeSettings{SettingsRevision: 2}}}}
}

func TestNodeSettingsReplayReturnsImmutableStoredResult(t *testing.T) {
	h := newHarness(t, true)
	defer h.close()
	calls := uint64(0)
	h.m.options.NodeSettings = func(context.Context, *daemonv1.NodeSettings) (*daemonv1.NodeSettingsOutcome, error) {
		calls++
		return &daemonv1.NodeSettingsOutcome{SettingsRevision: calls}, nil
	}
	command := nodeCommand()
	first, err := h.m.Submit(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := h.m.Submit(t.Context(), command)
	if err != nil || calls != 1 || !proto.Equal(first, replay) {
		t.Fatal("replay reran or changed stored result", first, replay, calls, err)
	}
}

func TestInterruptedNodeSettingsSettlesWithoutReplayAndIsPrunable(t *testing.T) {
	h := newHarness(t, true)
	defer h.close()
	h.m.Close()
	now := time.Now()
	command := nodeCommand()
	if _, _, err := h.s.Accept(t.Context(), &store.Command{ID: command.GetCommandId(), Action: "node-settings", ReceivedAt: now, ExecutionDeadline: now.Add(time.Minute)}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.o.NodeSettings = func(context.Context, *daemonv1.NodeSettings) (*daemonv1.NodeSettingsOutcome, error) {
		t.Error("reapplied interrupted snapshot")
		return &daemonv1.NodeSettingsOutcome{SettingsRevision: 2}, nil
	}
	manager, err := New(t.Context(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = manager
	reply, err := manager.Submit(t.Context(), command)
	if err != nil || reply.GetCommandResult().GetErrorCode() != "network_unavailable" || reply.GetCommandResult().GetNodeSettings() != nil {
		t.Fatal("interrupted node command stayed open or reapplied", reply, err)
	}
	if err := h.s.Prune(t.Context(), now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if command, err := h.s.Command(t.Context(), command.GetCommandId()); err != nil || command != nil {
		t.Fatal("interrupted command cannot be pruned", command, err)
	}
}
