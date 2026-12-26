package nodelink

import (
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// A report of a daemon that already sends the new rows still counts for a node
// below v1.13: the rows go, everything the panel knew before stays.
//
// Task: TASK-0512 AC-01 AC-03
func TestTASK0512ReportsKeepTheirLegacyPart(t *testing.T) {
	resources := func(n *daemonv1.NodeResources, s *daemonv1.ServerResources) *daemonv1.ConnectRequest {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
			Epoch: 3, Node: n, Servers: []*daemonv1.ServerResources{s}}}}
	}
	runtime := func(r *daemonv1.NodeRuntimeReport) *daemonv1.ConnectRequest {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: r}}
	}
	for name, c := range map[string]struct{ sent, want *daemonv1.ConnectRequest }{
		"resource report": {
			sent: resources(&daemonv1.NodeResources{
				CpuUsagePermille: 1200, MemoryTotalBytes: 8 << 30, LoadAvg1Permille: proto.Uint32(0), LoadAvg5Permille: proto.Uint32(900),
				LoadAvg15Permille: proto.Uint32(800), SwapTotalBytes: proto.Uint64(0), SwapUsedBytes: proto.Uint64(0),
				Disks: []*daemonv1.NodeDisk{{MountPoint: "/", TotalBytes: 100, UsedBytes: 40, Purposes: []daemonv1.NodeDiskPurpose{daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_ROOT}}},
			}, &daemonv1.ServerResources{ServerId: "srv_x", NetworkRxBytes: 7, IoReadBytes: proto.Uint64(0), IoWriteBytes: proto.Uint64(5)}),
			want: resources(&daemonv1.NodeResources{CpuUsagePermille: 1200, MemoryTotalBytes: 8 << 30},
				&daemonv1.ServerResources{ServerId: "srv_x", NetworkRxBytes: 7}),
		},
		"runtime report": {
			sent: runtime(&daemonv1.NodeRuntimeReport{
				IoWeightSupported: true,
				DaemonSettings:    []*daemonv1.EffectiveDaemonSetting{{Key: "listen", Value: proto.String("0.0.0.0:8443"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT}},
				NodeSettingsOutcome: &daemonv1.NodeSettingsOutcome{SettingsRevision: 4,
					Status: daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK},
				SwapAccounting:     daemonv1.SwapAccounting_SWAP_ACCOUNTING_SUPPORTED,
				InterfaceAddresses: []*daemonv1.InterfaceAddress{{Interface: "eth0", Address: "203.0.113.7"}},
			}),
			want: runtime(&daemonv1.NodeRuntimeReport{IoWeightSupported: true}),
		},
	} {
		original := proto.CloneOf(c.sent)
		for _, version := range SupportedContractVersions {
			if got, ok := ForContract(c.sent, version); !ok || !proto.Equal(got, c.want) {
				t.Errorf("%s from a %s node = %v, %v; want %v", name, version, got, ok, c.want)
			}
		}
		if !proto.Equal(c.sent, original) {
			t.Errorf("ForContract changed the %s", name)
		}
	}
}

// The new commands never go to a node below v1.13, and nothing a node below
// v1.13 says about them is processed: neither a result nor a part of the text.
//
// Task: TASK-0512 AC-01 AC-03 AC-05
func TestTASK0512CommandsAreGated(t *testing.T) {
	commands := (&daemonv1.Command{}).ProtoReflect().Descriptor().Fields()
	results := (&daemonv1.CommandResult{}).ProtoReflect().Descriptor().Fields()
	for number := protoreflect.FieldNumber(52); number <= 54; number++ {
		action, outcome := commands.ByNumber(number), results.ByNumber(number-28)
		if action == nil || outcome == nil || action.Name() != outcome.Name() {
			t.Fatalf("command %d and its result do not match: %v, %v", number, action, outcome)
		}
		command, result := &daemonv1.Command{CommandId: "cmd_x"}, &daemonv1.CommandResult{CommandId: "cmd_x"}
		command.ProtoReflect().Set(action, command.ProtoReflect().NewField(action))
		result.ProtoReflect().Set(outcome, result.ProtoReflect().NewField(outcome))
		for _, version := range SupportedContractVersions {
			if got, ok := commandFor(command, version); ok {
				t.Errorf("a %s node received %s: %v", version, action.Name(), got)
			}
			if got, ok := ForContract(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}, version); ok {
				t.Errorf("the %s result of a %s node was processed: %v", outcome.Name(), version, got)
			}
		}
	}
	chunk := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_DiagnosticsChunk{DiagnosticsChunk: &daemonv1.DiagnosticsChunk{CommandId: "cmd_x", Data: []byte("x")}}}
	for _, version := range SupportedContractVersions {
		if got, ok := ForContract(chunk, version); ok {
			t.Errorf("the diagnostics text of a %s node was processed: %v", version, got)
		}
	}
}

// A settings outcome of a node below v1.13 is an acknowledgement only when it
// says nothing else: "applied" is what the plain revision always meant, a
// rejection or a rollback is refused as a whole.
//
// Task: TASK-0512 AC-01
func TestTASK0512OnlyAppliedIsAnAcknowledgement(t *testing.T) {
	plain := &daemonv1.CommandResult{CommandId: "cmd_x", NodeSettings: &daemonv1.NodeSettingsOutcome{SettingsRevision: 7}}
	for name, c := range map[string]struct {
		outcome *daemonv1.NodeSettingsOutcome
		ok      bool
	}{
		"plain":          {&daemonv1.NodeSettingsOutcome{SettingsRevision: 7}, true},
		"applied":        {&daemonv1.NodeSettingsOutcome{SettingsRevision: 7, Status: daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED}, true},
		"rejected":       {&daemonv1.NodeSettingsOutcome{SettingsRevision: 7, Status: daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED}, false},
		"rolled back":    {&daemonv1.NodeSettingsOutcome{SettingsRevision: 7, Status: daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK}, false},
		"rejected field": {&daemonv1.NodeSettingsOutcome{SettingsRevision: 7, RejectedFields: []*daemonv1.RejectedNodeSetting{{Field: "listen"}}}, false},
	} {
		for _, version := range SupportedContractVersions {
			got, ok := ForContract(&daemonv1.CommandResult{CommandId: "cmd_x", NodeSettings: c.outcome}, version)
			if ok != c.ok || ok && !proto.Equal(got, plain) {
				t.Errorf("%s from a %s node = %v, %v; want accepted %v", name, version, got, ok, c.ok)
			}
		}
	}
}

// The daemon settings travel in every snapshot and never refuse one.
//
// Task: TASK-0512 AC-01 AC-03
func TestTASK0512DaemonSettingsAreStripped(t *testing.T) {
	settings := &daemonv1.NodeSettings{SettingsRevision: 5, Daemon: &daemonv1.DaemonSettings{Listen: proto.String("0.0.0.0:9443")}}
	for _, version := range SupportedContractVersions {
		snapshot, ok := ForContract(settings, version)
		if !ok || snapshot.Daemon != nil || snapshot.GetSettingsRevision() != 5 {
			t.Errorf("a %s node receives %v, %v; want the snapshot without the daemon settings", version, snapshot, ok)
		}
	}
}

// Until the daemon settings are built, a v1.13 node never receives them, and
// no outcome of it reaches the panel as applied: applied loses its status,
// which means "not processed" on v1.13, and an outcome without a status stays
// without one.
//
// Task: TASK-0512 AC-01 AC-03
func TestTASK0512AMissingStatusIsNeverApplied(t *testing.T) {
	negotiateV113(t)
	const v113 = infra.DeleteFilesContractVersion
	settings := &daemonv1.NodeSettings{SettingsRevision: 5, Daemon: &daemonv1.DaemonSettings{Listen: proto.String("0.0.0.0:9443")}}
	if got, ok := ForContract(settings, v113); !ok || got.Daemon != nil || got.GetSettingsRevision() != 5 {
		t.Errorf("a v1.13 node receives %v, %v; want the snapshot without the daemon settings", got, ok)
	}
	for _, status := range []daemonv1.NodeSettingsStatus{daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_UNSPECIFIED, daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED,
		daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED, daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK} {
		outcome := &daemonv1.NodeSettingsOutcome{SettingsRevision: 5, Status: status}
		want := status <= daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED
		result, ok := ForContract(&daemonv1.CommandResult{CommandId: "cmd_x", NodeSettings: outcome}, v113)
		if ok != want || ok && (result.GetNodeSettings().GetSettingsRevision() != 5 || result.GetNodeSettings().GetStatus() != daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_UNSPECIFIED) {
			t.Errorf("result with %s = %v, %v; want accepted %v and no status", status, result, ok, want)
		}
		report, ok := ForContract(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: &daemonv1.NodeRuntimeReport{
			IoWeightSupported: true, NodeSettingsOutcome: outcome}}}, v113)
		if !ok || !report.GetNodeRuntime().GetIoWeightSupported() || report.GetNodeRuntime().GetNodeSettingsOutcome() != nil {
			t.Errorf("report with %s = %v, %v; want the report without the outcome", status, report, ok)
		}
	}
}
