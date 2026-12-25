package main

import (
	"os"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// task0511ProtoField is one pinned field: its number, kind, cardinality and,
// for messages and enums, its type.
type task0511ProtoField struct {
	Name        protoreflect.Name
	Number      protoreflect.FieldNumber
	Kind        protoreflect.Kind
	Cardinality protoreflect.Cardinality
	Type        protoreflect.Name
}

func requireTask0511Fields(t *testing.T, message protoreflect.Name, want []task0511ProtoField) protoreflect.MessageDescriptor {
	t.Helper()
	md := daemonv1.File_halvo_daemon_v1_node_link_proto.Messages().ByName(message)
	if md == nil {
		t.Fatalf("message %s is missing", message)
	}
	for _, field := range want {
		fd := md.Fields().ByName(field.Name)
		if fd == nil {
			t.Errorf("%s.%s is missing", message, field.Name)
			continue
		}
		got := task0511ProtoField{Name: fd.Name(), Number: fd.Number(), Kind: fd.Kind(), Cardinality: fd.Cardinality()}
		if fd.Message() != nil {
			got.Type = fd.Message().Name()
		} else if fd.Enum() != nil {
			got.Type = fd.Enum().Name()
		}
		if got != field {
			t.Errorf("%s.%s = %+v, want %+v", message, field.Name, got, field)
		}
	}
	return md
}

// Task: TASK-0511 AC-01 AC-04 (schedule task delete_files, TASK-0622)
func TestTASK0511DeleteServerFilesCommand(t *testing.T) {
	const (
		str  = protoreflect.StringKind
		u64  = protoreflect.Uint64Kind
		msg  = protoreflect.MessageKind
		one  = protoreflect.Optional
		many = protoreflect.Repeated
	)
	command := requireTask0511Fields(t, "Command", []task0511ProtoField{{"delete_server_files", 48, msg, one, "DeleteServerFiles"}})
	if oneof := command.Fields().ByName("delete_server_files").ContainingOneof(); oneof == nil || oneof.Name() != "action" {
		t.Error("delete_server_files is not a command action")
	}
	requireTask0511Fields(t, "CommandResult", []task0511ProtoField{{"delete_server_files", 20, msg, one, "DeleteServerFilesOutcome"}})
	for message, want := range map[protoreflect.Name][]task0511ProtoField{
		"DeleteServerFiles":        {{"server_id", 1, str, one, ""}, {"paths", 2, str, many, ""}},
		"DeleteServerFilesOutcome": {{"results", 1, msg, many, "DeletedServerPath"}},
		"DeletedServerPath": {
			{"error_code", 1, str, one, ""}, {"partial", 2, protoreflect.BoolKind, one, ""},
			{"deleted_entries", 3, u64, one, ""}, {"kept_entries", 4, u64, one, ""},
		},
	} {
		if md := requireTask0511Fields(t, message, want); md.Fields().Len() != len(want) {
			t.Errorf("%s has %d fields, want %d", message, md.Fields().Len(), len(want))
		}
	}

	proto, err := os.ReadFile("../../contracts/proto/halvo/daemon/v1/node_link.proto")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		"// 1–20 paths relative to the server root, each 1–2048 UTF-8 bytes and\n  // literal",
		"list refuses the whole command (validation_failed).",
		"// the dlb bypass: a denied path is refused as a whole, a denied descendant is",
		"// Exactly one entry per requested path, in request order (1–20). The path",
	} {
		if !strings.Contains(string(proto), text) {
			t.Errorf("node_link.proto lacks %q", text)
		}
	}
	// The bounds cover the frozen schedule payload (TASK-0509): 1–20 paths of
	// at most 512 characters, which are at most 2048 bytes of UTF-8.
	files := lookup(lookup(lookup(componentSchemas(t, "contracts/openapi/panel.yaml"), "TaskDeleteFilesPayload"), "properties"), "delete_files")
	requireTask0509Value(t, files, "minItems", "1")
	requireTask0509Value(t, files, "maxItems", "20")
	requireTask0509Value(t, lookup(files, "items"), "maxLength", "512")
}
