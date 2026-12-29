package nodelink

import (
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// The MTU of a node reaches only a daemon that can change its network. An
// older one, after a rollback for example, would refuse every start while its
// network has another MTU, so every message with the settings leaves it out
// and keeps the rest.
//
// Task: TASK-0675 AC-02
func TestTASK0675MTUReachesOnlyV113Nodes(t *testing.T) {
	previous := SupportedContractVersions
	SupportedContractVersions = append([]string{infra.DaemonSettingsContractVersion}, previous...)
	t.Cleanup(func() { SupportedContractVersions = previous })

	settings := func(mtu uint32) *daemonv1.NodeSettings {
		return &daemonv1.NodeSettings{SettingsRevision: 7, SftpReadOnly: true, BridgeMtu: mtu}
	}
	for name, message := range map[string]func(*daemonv1.NodeSettings) proto.Message{
		"Hello":     func(s *daemonv1.NodeSettings) proto.Message { return &daemonv1.HelloResponse{NodeSettings: s} },
		"GetServer": func(s *daemonv1.NodeSettings) proto.Message { return &daemonv1.GetServerResponse{NodeSettings: s} },
		"ApplyNodeSettings": func(s *daemonv1.NodeSettings) proto.Message {
			return &daemonv1.Command{Action: &daemonv1.Command_ApplyNodeSettings{ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: s}}}
		},
		"UpdateResources": func(s *daemonv1.NodeSettings) proto.Message {
			return &daemonv1.Command{Action: &daemonv1.Command_UpdateResources{UpdateResources: &daemonv1.UpdateResources{NodeSettings: s}}}
		},
	} {
		sent := message(settings(1400))
		for version, want := range map[string]uint32{"v1.10": 0, "v1.11": 0, "v1.12": 0, "v1.13": 1400} {
			if got, ok := ForContract(sent, version); !ok || !proto.Equal(got, message(settings(want))) {
				t.Errorf("%s for a %s node = %v, %v; want the MTU %d", name, version, got, ok, want)
			}
		}
		if !proto.Equal(sent, message(settings(1400))) {
			t.Errorf("ForContract changed the %s message", name)
		}
	}
}
