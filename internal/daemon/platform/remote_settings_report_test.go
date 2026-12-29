package platform

import (
	"context"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
)

// The report has the MTU of the network, not the one of the settings that still
// waits, and none without a network or before it was looked at.
//
// Task: TASK-0675 AC-02
func TestTheReportHasTheMTUInForce(t *testing.T) {
	const byDefault, remote = daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT, daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE
	h := newRemoteTest(t)
	stored := func(context.Context) (*daemonv1.NodeSettings, error) {
		return &daemonv1.NodeSettings{BridgeMtu: 1400}, nil
	}
	next := h.nodeRuntime(stored, func(context.Context) *daemonv1.NodeRuntimeReport { return &daemonv1.NodeRuntimeReport{} })
	rows := len(next(t.Context()).GetDaemonSettings())
	for name, tc := range map[string]struct {
		status  network.BridgeStatus
		unknown bool
		value   string
		source  daemonv1.DaemonSettingSource
	}{
		"in force":               {status: network.BridgeStatus{MTU: 1400, Want: 1400}, value: "1400", source: remote},
		"waiting":                {status: network.BridgeStatus{State: network.BridgeWaiting, Want: 1400}, value: "0", source: byDefault},
		"the former one stays":   {status: network.BridgeStatus{State: network.BridgeWaiting, MTU: 1300, Want: 1400}, value: "1300", source: remote},
		"on the way back":        {status: network.BridgeStatus{State: network.BridgeWaiting, MTU: 1300}, value: "1300", source: remote},
		"without a network":      {status: network.BridgeStatus{State: network.BridgeUnusable, Want: 1400, Reason: "no network"}},
		"Docker's own default":   {status: network.BridgeStatus{MTU: 1450}, value: "1450", source: byDefault},
		"before the first check": {unknown: true},
	} {
		report := withBridgeMTU(func() (network.BridgeStatus, bool) { return tc.status, !tc.unknown }, next)(t.Context())
		var got []*daemonv1.EffectiveDaemonSetting
		for _, r := range report.GetDaemonSettings() {
			if r.GetKey() == "bridge_mtu" {
				got = append(got, r)
			}
		}
		if tc.value == "" { // no row
			if len(got) != 0 || len(report.GetDaemonSettings()) != rows-1 {
				t.Errorf("%s: %v in %d rows", name, got, len(report.GetDaemonSettings()))
			}
			continue
		}
		if len(got) != 1 || got[0].GetValue() != tc.value || got[0].GetSource() != tc.source || len(report.GetDaemonSettings()) != rows {
			t.Errorf("%s: %v, want %s from %v", name, got, tc.value, tc.source)
		}
	}
	// A panel that does not know the rows gets the report as it is.
	plain := &daemonv1.NodeRuntimeReport{}
	if got := withBridgeMTU(func() (network.BridgeStatus, bool) { return network.BridgeStatus{}, true }, func(context.Context) *daemonv1.NodeRuntimeReport { return plain })(t.Context()); got != plain || len(got.GetDaemonSettings()) != 0 {
		t.Errorf("without rows: %v", got)
	}
	none := func(context.Context) *daemonv1.NodeRuntimeReport { return nil }
	if got := withBridgeMTU(nil, none)(t.Context()); got != nil {
		t.Errorf("no report: %v", got)
	}
}
