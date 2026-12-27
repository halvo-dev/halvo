package store

import (
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// The answer to the node settings is journaled as a whole; the record of an
// older daemon has only the revision.
//
// Task: TASK-0582 AC-02
func TestNodeSettingsOutcomeIsJournaled(t *testing.T) {
	s := openTest(t, t.TempDir(), 1)
	want := &daemonv1.NodeSettingsOutcome{SettingsRevision: 7, Status: daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED,
		RejectedFields: []*daemonv1.RejectedNodeSetting{{Field: "listen", Code: "daemon_port_in_use"}}}
	c := &Command{ID: "cmd_a", Action: "node-settings", Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED}
	if err := c.SetNodeSettings(want); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(t.Context(), nil, []*Command{c}, nil); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Command(t.Context(), c.ID)
	if err != nil || stored == nil {
		t.Fatal(stored, err)
	}
	if got := stored.Result().GetNodeSettings(); !proto.Equal(got, want) {
		t.Errorf("result %v, want %v", got, want)
	}
	stored.NodeSettings = nil
	if got := stored.Result().GetNodeSettings(); !proto.Equal(got, &daemonv1.NodeSettingsOutcome{SettingsRevision: 7}) {
		t.Errorf("result of an older record %v", got)
	}
	if err := stored.SetNodeSettings(nil); err != nil || stored.Result().GetNodeSettings() != nil {
		t.Errorf("removed outcome: %v, %v", stored.Result(), err)
	}
}
