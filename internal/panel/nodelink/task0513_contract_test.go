package nodelink

import (
	"maps"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// task0513Versions are the negotiated versions and v1.13, whose nodes get a
// field once its owner task adds it to v113Built.
func task0513Versions(t *testing.T) []string {
	t.Helper()
	negotiateV113(t)
	return slices.Clone(SupportedContractVersions)
}

// A start never fails over the crash window, the excerpt, the time zone or the
// autostart: the older daemon gets the rest of the spec and keeps its own
// behavior. A v1.13 node gets all of them.
//
// Task: TASK-0513 AC-01 AC-03, TASK-0535 AC-02, TASK-0557 AC-01 AC-02, TASK-0558 AC-03
func TestTASK0513ServerFieldsAreStripped(t *testing.T) {
	want := &daemonv1.ServerSpec{ServerId: "srv_x", Generation: 3, Image: "img", CrashPolicy: &daemonv1.CrashPolicy{Enabled: true},
		Limits: &daemonv1.ServerLimits{Pids: 512}}
	for _, version := range task0513Versions(t) {
		for name, change := range map[string]func(*daemonv1.ServerSpec){
			"always restart": func(s *daemonv1.ServerSpec) { s.CrashPolicy.LockSeconds = proto.Uint32(0) },
			"lock seconds":   func(s *daemonv1.ServerSpec) { s.CrashPolicy.LockSeconds = proto.Uint32(3600) },
			"no excerpt":     func(s *daemonv1.ServerSpec) { s.CrashPolicy.ExcerptLines = proto.Uint32(0) },
			"timezone":       func(s *daemonv1.ServerSpec) { s.Timezone = proto.String("Europe/Berlin") },
			"no autostart":   func(s *daemonv1.ServerSpec) { s.Autostart = proto.Bool(false) },
			"autostart":      func(s *daemonv1.ServerSpec) { s.Autostart = proto.Bool(true) },
		} {
			sent := proto.CloneOf(want)
			change(sent)
			original, want := proto.CloneOf(sent), want
			if version == infra.DeleteFilesContractVersion {
				want = original
			}
			if got, ok := ForContract(sent, version); !ok || !proto.Equal(got, want) {
				t.Errorf("%s: a %s node receives %v, %v; want %v", name, version, got, ok, want)
			}
			if !proto.Equal(sent, original) {
				t.Errorf("%s: ForContract changed the spec of the panel", name)
			}
		}
	}
}

// S-15: a server in host or custom mode never reaches a node that would start
// it on another network or without its isolation. Bridge and macvlan pass as
// before. A v1.13 node gets all modes and decides itself: it refuses a mode
// its operator does not allow and a custom server without a name.
//
// Task: TASK-0513 AC-01 AC-03, TASK-0559 AC-02
func TestTASK0513NetworkModesAreRefused(t *testing.T) {
	for _, version := range task0513Versions(t) {
		for name, c := range map[string]struct {
			network *daemonv1.ServerNetwork
			older   bool // a node below v1.13 receives it
		}{
			"bridge":           {&daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_BRIDGE}, true},
			"macvlan":          {&daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_MACVLAN, AddressV4: "10.0.0.5", Gateway: "10.0.0.1"}, true},
			"host":             {&daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_HOST}, false},
			"custom":           {&daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_CUSTOM, NetworkName: "games"}, false},
			"custom, unnamed":  {&daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_CUSTOM}, false},
			"bridge with name": {&daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_BRIDGE, NetworkName: "games"}, false},
		} {
			spec := &daemonv1.ServerSpec{ServerId: "srv_x", Network: c.network, Limits: &daemonv1.ServerLimits{Pids: 512}}
			for shape, msg := range map[string]proto.Message{
				"ServerSpec":        spec,
				"GetServerResponse": &daemonv1.GetServerResponse{Server: spec},
			} {
				got, ok := ForContract(msg, version)
				want := c.older || version == infra.DeleteFilesContractVersion
				if ok != want || ok && !proto.Equal(got, msg) {
					t.Errorf("%s in %s: a %s node receives %v, %v; want sent %v", name, shape, version, got, ok, want)
				}
			}
		}
	}
}

// What an older daemon must not be believed: that it allows host networking, a
// custom network or data mount targets, or that a port conflict stopped a
// server. The state change itself still counts: the reason is cleared. A v1.13
// node is believed for all of them (TASK-0535, TASK-0558,
// TASK-0559).
//
// Task: TASK-0513 AC-01 AC-03, TASK-0535 AC-02, TASK-0558 AC-02, TASK-0559 AC-02
func TestTASK0513ReportsOfOlderNodes(t *testing.T) {
	report := func(r *daemonv1.NodeRuntimeReport) *daemonv1.ConnectRequest {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: r}}
	}
	exit := func(reason *daemonv1.ExitReason) *daemonv1.ConnectRequest {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_StateChanged{StateChanged: &daemonv1.ServerStateChanged{
			Seq: 1, Epoch: 1, ServerId: "srv_x", State: daemonv1.ServerState_SERVER_STATE_OFFLINE, ExitCode: proto.Int32(1), ExitReason: reason}}}
	}
	sent := report(&daemonv1.NodeRuntimeReport{IoWeightSupported: true, HostNetworkAllowed: true, DataMountTargetsAllowed: true,
		CustomNetworks: []*daemonv1.CustomNetwork{{Name: "games", Driver: daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_BRIDGE}}})
	conflict := exit(daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT.Enum())
	guard := exit(daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED.Enum())
	for _, version := range task0513Versions(t) {
		want, wantConflict := report(&daemonv1.NodeRuntimeReport{IoWeightSupported: true}), exit(nil)
		if version == infra.DeleteFilesContractVersion {
			want, wantConflict = sent, conflict
		}
		if got, ok := ForContract(sent, version); !ok || !proto.Equal(got, want) {
			t.Errorf("runtime report of a %s node = %v, %v; want %v", version, got, ok, want)
		}
		if got, ok := ForContract(conflict, version); !ok || !proto.Equal(got, wantConflict) {
			t.Errorf("a port conflict of a %s node = %v, %v; want %v", version, got, ok, wantConflict)
		}
		if got, ok := ForContract(guard, version); !ok || !proto.Equal(got, guard) {
			t.Errorf("a guard failure of a %s node = %v, %v; want it unchanged", version, got, ok)
		}
	}
	if conflict.GetStateChanged().GetExitReason() != daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT {
		t.Error("ForContract changed its input")
	}
}

// The daemon repeats a sequenced event until the panel acknowledges it, so an
// event that ForContract refuses blocks every later one for good. Exhaustive:
// whatever new shape such an event carries, it passes without the shape. Only
// a v1.13 node keeps the shapes that are built.
//
// Task: TASK-0513 AC-03, TASK-0551 AC-01
func TestTASK0513SequencedEventsAreNeverRefused(t *testing.T) {
	versions, shapes, unbuilt, probes := task0513Versions(t), v113Shapes(), v113Shapes(), map[string]int{}
	for message, numbers := range v113Built {
		fields := daemonv1.File_halvo_daemon_v1_node_link_proto.Messages().ByName(message.Name()).Fields()
		for _, n := range numbers {
			delete(unbuilt, fields.ByNumber(n).FullName())
		}
	}
	for enum, numbers := range v113BuiltValues {
		values := daemonv1.File_halvo_daemon_v1_node_link_proto.Enums().ByName(enum.Name()).Values()
		for _, n := range numbers {
			delete(unbuilt, values.ByNumber(n).FullName())
		}
	}
	state, operation, activity := &daemonv1.ServerStateChanged{}, &daemonv1.OperationEvent{}, &daemonv1.ActivityBatch{}
	for _, c := range []struct {
		root proto.Message
		msg  *daemonv1.ConnectRequest
	}{
		{state, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_StateChanged{StateChanged: state}}},
		{operation, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_OperationEvent{OperationEvent: operation}}},
		{activity, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ActivityBatch{ActivityBatch: activity}}},
	} {
		eachNewShape(c.root, shapes, func(path string) {
			probes[path]++
			for _, version := range versions {
				refused := shapes
				if version == infra.DeleteFilesContractVersion {
					refused = unbuilt
				}
				if got, ok := ForContract(c.msg, version); !ok || newShape(got.ProtoReflect(), refused) != "" {
					t.Errorf("%s of a %s node = %v, %v; want the event without it", path, version, got, ok)
				}
			}
		})
	}
	for _, path := range []string{"ServerStateChanged.exit_reason", "OperationEvent.export_progress", "OperationEvent.export_ready"} {
		if probes[path] == 0 {
			t.Errorf("%s was not checked", path)
		}
	}
}

// A task that builds a v1.13 enum value opens it in v113BuiltValues, as it
// opens a field in v113Built: a v1.13 node then gets and sends it, no other.
//
// Task: TASK-0513 AC-03
func TestTASK0513EnumValuesOpenOnlyForV113(t *testing.T) {
	versions := task0513Versions(t)
	// TASK-0535 and TASK-0559 built the network modes host and custom with their
	// exit reason, TASK-0556 the two stop signals, TASK-0670 the Hytale sign-in.
	if !maps.EqualFunc(v113BuiltValues, map[protoreflect.FullName][]protoreflect.EnumNumber{
		"halvo.daemon.v1.StopSignal": {3, 4}, "halvo.daemon.v1.NetworkMode": {3, 4}, "halvo.daemon.v1.ExitReason": {8},
		"halvo.daemon.v1.EggFeature": {6},
	}, slices.Equal) {
		t.Fatalf("v113BuiltValues = %v, want only what is built", v113BuiltValues)
	}
	before := v113BuiltValues
	t.Cleanup(func() { v113BuiltValues = before })
	conflict := &daemonv1.ServerStateChanged{Seq: 1, ExitReason: daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT.Enum()}
	for name, c := range map[string]struct {
		enum  protoreflect.FullName
		value protoreflect.EnumNumber
		msg   proto.Message
		older proto.Message // nil: refused
	}{
		"host":        {"halvo.daemon.v1.NetworkMode", 3, &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_HOST}, nil},
		"feature":     {"halvo.daemon.v1.EggFeature", 6, &daemonv1.ServerSpec{Limits: &daemonv1.ServerLimits{Pids: 512}, Features: []daemonv1.EggFeature{1, 6}}, nil},
		"exit reason": {"halvo.daemon.v1.ExitReason", 8, conflict, &daemonv1.ServerStateChanged{Seq: 1}},
	} {
		for _, open := range []bool{false, true} {
			v113BuiltValues = map[protoreflect.FullName][]protoreflect.EnumNumber{"halvo.daemon.v1.StopSignal": {3}}
			if open {
				v113BuiltValues[c.enum] = []protoreflect.EnumNumber{c.value}
			}
			for _, version := range versions {
				want := c.older
				if open && version == infra.DeleteFilesContractVersion {
					want = c.msg
				}
				if got, ok := ForContract(c.msg, version); ok != (want != nil) || ok && !proto.Equal(got, want) {
					t.Errorf("%s, open %v: %s = %v, %v; want %v", name, open, version, got, ok, want)
				}
			}
		}
	}
}
