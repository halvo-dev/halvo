package server

import (
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// A daemon refuses the new commands and never treats them as another one:
// both this build, which knows the messages but has no handler until TASK-0622
// (DeleteServerFiles) and TASK-0553 (shared storage), and an older build, which
// sees an unknown field and no action.
//
// Task: TASK-0511 AC-01 AC-03
func TestTASK0511CommandsAreRefusedWithoutAHandler(t *testing.T) {
	serverID, transferID := ids.New(ids.Server), ids.New(ids.Transfer)
	remove := &daemonv1.DeleteServerFiles{ServerId: serverID, Paths: []string{"logs/latest.log"}}
	for name, command := range map[string]*daemonv1.Command{
		"delete server files": {Action: &daemonv1.Command_DeleteServerFiles{DeleteServerFiles: remove}},
		"release shared server": {Action: &daemonv1.Command_ReleaseSharedServer{
			ReleaseSharedServer: &daemonv1.ReleaseSharedServer{TransferId: transferID, Attempt: 1, ServerId: serverID}}},
		"adopt shared server": {Action: &daemonv1.Command_AdoptSharedServer{
			AdoptSharedServer: &daemonv1.AdoptSharedServer{TransferId: transferID, Attempt: 1, ServerSpec: &daemonv1.ServerSpec{ServerId: serverID}}}},
		"unrelease shared server": {Action: &daemonv1.Command_UnreleaseSharedServer{
			UnreleaseSharedServer: &daemonv1.UnreleaseSharedServer{TransferId: transferID, Attempt: 1, ServerId: serverID}}},
	} {
		requireTASK0511Refused(t, name, command)
	}

	raw, err := proto.Marshal(remove)
	if err != nil {
		t.Fatal(err)
	}
	// Field 1000 stands for any action number the receiving build lacks.
	unknown := &daemonv1.Command{}
	unknown.ProtoReflect().SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 1000, protowire.BytesType), raw))
	requireTASK0511Refused(t, "unknown field", unknown)
}

func requireTASK0511Refused(t *testing.T, name string, command *daemonv1.Command) {
	t.Helper()
	command.CommandId, command.ExpiresAt = ids.New(ids.Command), timestamppb.New(time.Now().Add(time.Hour))
	id, action, _, err := ValidateCommand(command)
	if runtime.Code(err) != "validation_failed" || id != "" || action != "" {
		t.Errorf("%s: server %q, action %q, error %v; want validation_failed", name, id, action, err)
	}
}
