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

// A daemon that cannot delete server files refuses the command and never
// treats it as another one: both this build, which knows the message but has
// no handler until TASK-0622, and an older build, which sees an unknown field
// and no action.
//
// Task: TASK-0511 AC-01 AC-03
func TestTASK0511DeleteServerFilesIsRefusedWithoutAHandler(t *testing.T) {
	envelope := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}
	payload := &daemonv1.DeleteServerFiles{ServerId: ids.New(ids.Server), Paths: []string{"logs/latest.log"}}
	known := proto.CloneOf(envelope)
	known.Action = &daemonv1.Command_DeleteServerFiles{DeleteServerFiles: payload}

	raw, err := proto.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	// Field 1000 stands for any action number the receiving build lacks.
	unknown := proto.CloneOf(envelope)
	unknown.ProtoReflect().SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 1000, protowire.BytesType), raw))

	for name, command := range map[string]*daemonv1.Command{"known message": known, "unknown field": unknown} {
		id, action, _, err := ValidateCommand(command)
		if runtime.Code(err) != "validation_failed" || id != "" || action != "" {
			t.Errorf("%s: server %q, action %q, error %v; want validation_failed", name, id, action, err)
		}
	}
}
