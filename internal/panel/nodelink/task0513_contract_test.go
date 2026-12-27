package nodelink

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// task0513Versions are the negotiated versions and v1.13, whose nodes do not
// get these fields either until their owner tasks add them to v113Built.
func task0513Versions(t *testing.T) []string {
	t.Helper()
	negotiateV113(t)
	return slices.Clone(SupportedContractVersions)
}

// A start never fails over the crash window, the excerpt, the time zone or the
// autostart: the older daemon gets the rest of the spec and keeps its own
// behavior.
//
// Task: TASK-0513 AC-01 AC-03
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
			original := proto.CloneOf(sent)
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
// before.
//
// Task: TASK-0513 AC-01 AC-03
func TestTASK0513NetworkModesAreRefused(t *testing.T) {
	for _, version := range task0513Versions(t) {
		for name, c := range map[string]struct {
			network *daemonv1.ServerNetwork
			ok      bool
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
				if ok != c.ok || ok && !proto.Equal(got, msg) {
					t.Errorf("%s in %s: a %s node receives %v, %v; want sent %v", name, shape, version, got, ok, c.ok)
				}
			}
		}
	}
}

// What an older daemon must not be believed: that it allows host networking, a
// custom network or data mount targets, or that a port conflict stopped a
// server.
//
// Task: TASK-0513 AC-01 AC-03
func TestTASK0513ReportsOfOlderNodes(t *testing.T) {
	report := func(r *daemonv1.NodeRuntimeReport) *daemonv1.ConnectRequest {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: r}}
	}
	exit := func(reason daemonv1.ExitReason) *daemonv1.ConnectRequest {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_StateChanged{StateChanged: &daemonv1.ServerStateChanged{
			Seq: 1, Epoch: 1, ServerId: "srv_x", State: daemonv1.ServerState_SERVER_STATE_OFFLINE, ExitReason: reason.Enum()}}}
	}
	sent := report(&daemonv1.NodeRuntimeReport{IoWeightSupported: true, HostNetworkAllowed: true, DataMountTargetsAllowed: true,
		CustomNetworks: []*daemonv1.CustomNetwork{{Name: "games", Driver: daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_BRIDGE}}})
	want := report(&daemonv1.NodeRuntimeReport{IoWeightSupported: true})
	guard := exit(daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED)
	for _, version := range task0513Versions(t) {
		if got, ok := ForContract(sent, version); !ok || !proto.Equal(got, want) {
			t.Errorf("runtime report of a %s node = %v, %v; want %v", version, got, ok, want)
		}
		if got, ok := ForContract(exit(daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT), version); ok {
			t.Errorf("a port conflict of a %s node was processed: %v", version, got)
		}
		if got, ok := ForContract(guard, version); !ok || !proto.Equal(got, guard) {
			t.Errorf("a guard failure of a %s node = %v, %v; want it unchanged", version, got, ok)
		}
	}
}
