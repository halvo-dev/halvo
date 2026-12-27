package nodelink

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// negotiateV113 adds v1.13 to the negotiated versions for one test; the
// product constants stay as they are until every v1.13 feature is built.
func negotiateV113(t *testing.T) {
	t.Helper()
	node, link := infra.SupportedContractVersions, SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, node...)
	SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, SupportedContractVersions = node, link })
}

// v1.13 is not negotiated, and without it no message passes the gate for it.
//
// Task: TASK-0622 AC-04
func TestTASK0622V113IsNotNegotiated(t *testing.T) {
	want := []string{"v1.12", "v1.11", "v1.10"}
	if !slices.Equal(infra.SupportedContractVersions, want) || !slices.Equal(SupportedContractVersions, want) {
		t.Fatalf("negotiated versions %v and %v, want %v", infra.SupportedContractVersions, SupportedContractVersions, want)
	}
	if _, ok := ForContract(&daemonv1.Command{CommandId: "cmd_x"}, infra.DeleteFilesContractVersion); ok {
		t.Error("a message passed for a version that is not negotiated")
	}
}

// Once v1.13 is negotiated, the built shapes reach and leave a v1.13 node
// unchanged: DeleteServerFiles and its outcome, the tree_id of a backup and of
// a listed snapshot, the crash lock window and excerpt, and the autostart.
// Every other v1.13 shape stays refused or stripped for it, at every path, and
// older nodes still get none of them.
//
// Task: TASK-0622 AC-04, TASK-0550 AC-01, TASK-0557 AC-01 AC-02
func TestTASK0622OnlyBuiltFieldsPassForV113(t *testing.T) {
	negotiateV113(t)
	built := []protoreflect.FullName{"halvo.daemon.v1.Command.delete_server_files", "halvo.daemon.v1.CommandResult.delete_server_files",
		"halvo.daemon.v1.BackupOutcome.tree_id", "halvo.daemon.v1.SnapshotInfo.tree_id",
		"halvo.daemon.v1.CrashPolicy.lock_seconds", "halvo.daemon.v1.CrashPolicy.excerpt_lines", "halvo.daemon.v1.ServerSpec.autostart"}
	shapes, unbuilt := v113Shapes(), v113Shapes()
	for _, name := range built {
		delete(unbuilt, name)
	}
	if len(unbuilt) != len(shapes)-len(built) {
		t.Fatal("the built fields are not v1.13 fields")
	}
	passed := map[string]int{}
	for _, root := range []proto.Message{&daemonv1.ConnectResponse{}, &daemonv1.ConnectRequest{}, &daemonv1.HelloResponse{}, &daemonv1.HelloRequest{},
		&daemonv1.GetServerResponse{}, &daemonv1.CommandStatus{}} {
		eachNewShape(root, shapes, func(path string) {
			isBuilt := newShape(root.ProtoReflect(), unbuilt) == ""
			for _, version := range SupportedContractVersions {
				got, ok := ForContract(root, version)
				switch {
				case version == infra.DeleteFilesContractVersion && isBuilt:
					if !ok || !proto.Equal(got, root) {
						t.Errorf("%s is refused for a %s node", path, version)
					}
					passed[string(root.ProtoReflect().Descriptor().Name())]++
				case ok && newShape(got.ProtoReflect(), shapes) != "":
					t.Errorf("%s passes for a %s node", path, version)
				}
			}
		})
	}
	for _, name := range []string{"ConnectResponse", "ConnectRequest", "HelloRequest", "CommandStatus", "GetServerResponse"} {
		if passed[name] == 0 {
			t.Errorf("no built shape in %s was checked", name)
		}
	}
}

// A Hello of a v1.13 node keeps the outcome of a deletion; the same Hello of
// an older (rolled back) node loses only that entry.
//
// Task: TASK-0622 AC-04 AC-06
func TestTASK0622HelloKeepsTheOutcomeOnlyForV113(t *testing.T) {
	negotiateV113(t)
	hello := &daemonv1.HelloRequest{Commands: []*daemonv1.CommandStatus{
		{CommandId: "a", Result: &daemonv1.CommandResult{CommandId: "a", DeleteServerFiles: &daemonv1.DeleteServerFilesOutcome{
			Results: []*daemonv1.DeletedServerPath{{DeletedEntries: 1}}}}},
		{CommandId: "b", Result: &daemonv1.CommandResult{CommandId: "b"}},
	}}
	for _, version := range SupportedContractVersions {
		got, newer, ok := helloForContract(hello, version)
		want := 1
		if version == infra.DeleteFilesContractVersion {
			want = 2
		}
		if !ok || len(got.GetCommands()) != want || newer.entries.count != 2-want {
			t.Errorf("%s: %v, %d entries, dropped %d", version, ok, len(got.GetCommands()), newer.entries.count)
		}
	}
}

// v113Built lists only fields that are otherwise refused or dropped.
func TestTASK0622BuiltFieldsAreV113Fields(t *testing.T) {
	want := map[protoreflect.FullName][]protoreflect.FieldNumber{"halvo.daemon.v1.Command": {48}, "halvo.daemon.v1.CommandResult": {20},
		"halvo.daemon.v1.BackupOutcome": {11}, "halvo.daemon.v1.SnapshotInfo": {5},
		"halvo.daemon.v1.CrashPolicy": {3, 4}, "halvo.daemon.v1.ServerSpec": {36}}
	if len(v113Built) != len(want) {
		t.Fatalf("v113Built = %v", v113Built)
	}
	for message, numbers := range want {
		if !slices.Equal(v113Built[message], numbers) {
			t.Errorf("%s: %v, want %v", message, v113Built[message], numbers)
		}
		for _, n := range numbers {
			if _, refused := v113Fields[message][n]; !refused && !slices.Contains(v113Dropped[message], n) {
				t.Errorf("%s.%d passes for older versions", message, n)
			}
		}
	}
}
