package nodelink

import (
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// A server with the native stop or one of the new stop signals is sent to a
// v1.13 node as it is, and to no other: an older daemon refuses the spec.
//
// Task: TASK-0556 AC-01
func TestTASK0556StopMethodsReachOnlyV113(t *testing.T) {
	negotiateV113(t)
	signal := func(s daemonv1.StopSignal) *daemonv1.StopMethod {
		return &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: s}}
	}
	for name, tc := range map[string]struct {
		stop  *daemonv1.StopMethod
		older bool
	}{
		"native":  {&daemonv1.StopMethod{Method: &daemonv1.StopMethod_Native{Native: &daemonv1.NativeStop{}}}, false},
		"SIGABRT": {signal(daemonv1.StopSignal_STOP_SIGNAL_SIGABRT), false},
		"SIGKILL": {signal(daemonv1.StopSignal_STOP_SIGNAL_SIGKILL), false},
		"SIGTERM": {signal(daemonv1.StopSignal_STOP_SIGNAL_SIGTERM), true},
		"SIGINT":  {signal(daemonv1.StopSignal_STOP_SIGNAL_SIGINT), true},
		"command": {&daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, true},
	} {
		msg := &daemonv1.GetServerResponse{Server: &daemonv1.ServerSpec{ServerId: "srv_x", Limits: &daemonv1.ServerLimits{Pids: 512}, Stop: tc.stop}}
		for _, version := range SupportedContractVersions {
			got, ok := ForContract(msg, version)
			if want := tc.older || version == infra.DeleteFilesContractVersion; ok != want || ok && !proto.Equal(got, msg) {
				t.Errorf("%s for a %s node: %v, %v; want sent %v", name, version, got, ok, want)
			}
		}
	}
}
