package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// TASK-0174 / D67: settings pushes extend v1.6 without moving existing fields.
func TestAttackSPEC0007NodeSettingsPushContract(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	for _, want := range []struct {
		message, field string
		number         protoreflect.FieldNumber
		kind           protoreflect.Kind
		target, oneof  protoreflect.Name
	}{
		{"NodeSettings", "settings_revision", 13, protoreflect.Uint64Kind, "", ""},
		{"Command", "apply_node_settings", 39, protoreflect.MessageKind, "ApplyNodeSettings", "action"},
		{"ApplyNodeSettings", "node_settings", 1, protoreflect.MessageKind, "NodeSettings", ""},
		{"CommandResult", "node_settings", 13, protoreflect.MessageKind, "NodeSettingsOutcome", ""},
		{"NodeSettingsOutcome", "settings_revision", 1, protoreflect.Uint64Kind, "", ""},
	} {
		t.Run(want.message+"."+want.field, func(t *testing.T) {
			message := file.Messages().ByName(protoreflect.Name(want.message))
			if message == nil {
				t.Fatalf("missing message %s", want.message)
			}
			field := message.Fields().ByName(protoreflect.Name(want.field))
			if field == nil || field.Number() != want.number || field.Kind() != want.kind || field.Cardinality() != protoreflect.Optional {
				t.Fatalf("%s.%s must be singular %s at field %d", want.message, want.field, want.kind, want.number)
			}
			if want.target != "" && field.Message().Name() != want.target {
				t.Fatalf("message type = %s, want %s", field.Message().Name(), want.target)
			}
			if oneof := field.ContainingOneof(); want.oneof == "" {
				if oneof != nil {
					t.Fatal("field must not belong to a oneof")
				}
			} else if oneof == nil || oneof.Name() != want.oneof {
				t.Fatalf("field must belong to oneof %s", want.oneof)
			}
		})
	}
	// The asserted stream selects the node; do not add a caller-selected node
	// or server ID, or a second revision that can disagree with the snapshot.
	// TASK-0512 adds what the daemon did with that one revision to the outcome.
	for name, want := range map[protoreflect.Name][]string{
		"ApplyNodeSettings": {"node_settings"}, "NodeSettingsOutcome": {"settings_revision", "status", "rejected_fields"},
	} {
		if message := file.Messages().ByName(name); message == nil || !slices.Equal(fieldNames(message), want) {
			t.Fatalf("%s must have exactly the fields %v", name, want)
		}
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, requirement := range []string{
		"node-scoped, on the asserted node's own stream (S-04)",
		"persists the applied settings_revision and ignores\n// every snapshot with a lower revision in Hello, GetServer, UpdateResources\n// and ApplyNodeSettings",
		"next Hello\n// before any server start",
		"incremented in the panel transaction",
		"node_settings is required and retains its existing bounds",
		"retries until acknowledged",
		"acknowledges only after nft read-back",
		"revocation within 60 s",
		"may exceed the requested revision; never reports an unapplied revision",
		"set only for a successful ApplyNodeSettings, also in\n  // Hello CommandStatus.result",
		"stored outcome re-labeled with the requested command_id",
		"journals that command_id as an alias, also listed in Hello CommandStatus",
	} {
		if !strings.Contains(text, requirement) {
			t.Errorf("missing D67/D68 wire requirement: %s", requirement)
		}
	}
}

func TestSPEC0007NodeSettingsRevisionRoundTrip(t *testing.T) {
	for _, revision := range []uint64{0, 1, 1 << 63, ^uint64(0)} {
		t.Run(fmt.Sprint(revision), func(t *testing.T) {
			settings := &daemonv1.NodeSettings{
				SettingsRevision: revision,
				ContainerAccess:  []*daemonv1.ContainerAccess{{Address: "192.0.2.10", Port: 3306}},
				ProtectedTuples:  []*daemonv1.ProtectedTuple{{Port: 15432}},
			}
			result := &daemonv1.CommandResult{
				CommandId: "settings-push",
				Outcome:   daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED,
				NodeSettings: &daemonv1.NodeSettingsOutcome{
					SettingsRevision: revision,
				},
			}
			for name, before := range map[string]proto.Message{
				"Hello":           &daemonv1.HelloResponse{NodeSettings: settings},
				"GetServer":       &daemonv1.GetServerResponse{NodeSettings: settings},
				"UpdateResources": &daemonv1.UpdateResources{NodeSettings: settings},
				"ApplyNodeSettings": &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Command{
					Command: &daemonv1.Command{CommandId: "settings-push", Action: &daemonv1.Command_ApplyNodeSettings{
						ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: settings},
					}},
				}},
				"ConnectResult": &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}},
				"HelloResult":   &daemonv1.HelloRequest{Commands: []*daemonv1.CommandStatus{{CommandId: "settings-push", Result: result}}},
			} {
				t.Run(name, func(t *testing.T) {
					wire, err := proto.Marshal(before)
					if err != nil {
						t.Fatal(err)
					}
					after := before.ProtoReflect().New().Interface()
					if err := proto.Unmarshal(wire, after); err != nil {
						t.Fatal(err)
					}
					if !proto.Equal(before, after) {
						t.Fatal("settings revision or envelope changed on the wire")
					}
				})
			}
		})
	}
}
