package platform

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// The doctor says which MTU is waiting and what to do, the quiet way first, or why
// the network cannot have it, and nothing about an MTU that is in force. A node
// without a network for its servers is an error of its own.
//
// Task: TASK-0675 AC-02
func TestDoctorReportsTheBridgeMTU(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	dir := t.TempDir()
	if check, ok := bridgeCheck(dir); ok {
		t.Errorf("without a state: %+v", check)
	}
	overlap := "network: the subnets of the halvo network overlap the host route 128.0.0.0/1"
	const running = "servers run and start as before"
	for _, tc := range []struct {
		status network.BridgeStatus
		detail []string
		fix    []string // the first one is its start
	}{
		{network.BridgeStatus{State: network.BridgeWaiting, Want: 1400}, []string{"has Docker's default MTU", "want the MTU 1400", running}, []string{"nothing: halvod recreates the network by itself as soon as no server", "stop all servers"}},
		{network.BridgeStatus{State: network.BridgeWaiting, MTU: 1400}, []string{"has the MTU 1400", "want Docker's default MTU", running}, []string{"nothing: halvod recreates", "stop all servers"}},
		{network.BridgeStatus{State: network.BridgeFailed, Want: 9000, Reason: overlap}, []string{"want the MTU 9000", running, "could not change it: the subnets", "128.0.0.0/1"}, []string{"remove the cause", "every 10 minutes"}},
		{network.BridgeStatus{State: network.BridgeForeign, Want: 1400}, []string{"did not create this network", running}, []string{"stop all servers", "docker network rm halvo"}},
		{network.BridgeStatus{State: network.BridgeUnusable, Want: 1400, Reason: "Docker\nsays \x1b[2Jno" + strings.Repeat("\x00", 5000)}, []string{"no server on this node starts", "the Docker network halvo or its firewall is missing or not as it must be: Docker; says ?[2Jno"}, []string{"remove the cause", "every 10 seconds"}},
	} {
		if err := persistBridgeStatus(dir, tc.status, network.SubnetState{}); err != nil {
			t.Fatal(err)
		}
		id, other, level := "bridge_mtu", "bridge_network", doctor.Warning
		if tc.status.State == network.BridgeUnusable {
			id, other, level = other, id, doctor.Failed
		}
		checks := doctorChecks(t, "--state-dir", dir)
		check, ok := checks[id]
		if !ok || check.Status != level || !strings.HasPrefix(check.Fix, tc.fix[0]) || !strings.Contains(check.Fix, tc.fix[1]) || len(check.Detail) > 1300 {
			t.Errorf("%+v: %+v", tc.status, check)
		}
		if check, ok = checks[other]; ok {
			t.Errorf("%+v: also %+v", tc.status, check)
		}
		for _, detail := range tc.detail {
			if !strings.Contains(checks[id].Detail, detail) {
				t.Errorf("%+v: %q does not say %q", tc.status, checks[id].Detail, detail)
			}
		}
		if id == "bridge_network" && strings.Contains(checks[id].Detail, running) {
			t.Errorf("%q", checks[id].Detail)
		}
	}
	if err := persistBridgeStatus(dir, network.BridgeStatus{MTU: 1400, Want: 1400}, network.SubnetState{}); err != nil {
		t.Fatal(err)
	}
	if check, ok := bridgeCheck(dir); ok {
		t.Errorf("in force: %+v", check)
	}
	for _, damaged := range []string{"{", `{"State":"other"}`, strings.Repeat(" ", 9000)} {
		if err := os.WriteFile(filepath.Join(dir, bridgeStatus), []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if check, ok := bridgeCheck(dir); ok {
			t.Errorf("damaged state: %+v", check)
		}
	}
	if !slices.Contains(daemonStateEntries, bridgeStatus) {
		t.Error("an uninstall leaves the state file behind")
	}
}
