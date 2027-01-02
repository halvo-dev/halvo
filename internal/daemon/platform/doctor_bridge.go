package platform

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// bridgeStatus is the state file with the state of the halvo network, written by
// the running daemon for `halvod doctor` (TASK-0675).
const bridgeStatus = "bridge-mtu.status"

const (
	maxBridgeReason = 1000 // a refusal names every range that is in use
	maxBridgeStatus = 8192 // JSON writes some bytes of the reason as six
)

// bridgeState is the content of that file.
type bridgeState struct {
	network.BridgeStatus
	Subnets network.SubnetState
}

func persistBridgeStatus(stateDir string, s network.BridgeStatus, subnets network.SubnetState) error {
	// Joined errors have a line each.
	s.Reason = strings.ReplaceAll(s.Reason, "\n", "; ")
	s.Reason = s.Reason[:min(len(s.Reason), maxBridgeReason)]
	b, err := json.Marshal(bridgeState{s, subnets})
	if err != nil {
		return err
	}
	return persistStateFile(stateDir, bridgeStatus, string(b))
}

// readBridgeState returns the state of the running daemon, or the zero value.
func readBridgeState(stateDir string) (s bridgeState) {
	b, err := os.ReadFile(filepath.Join(stateDir, bridgeStatus)) //nolint:gosec // daemon state file
	if err != nil || len(b) > maxBridgeStatus || json.Unmarshal(b, &s) != nil {
		return bridgeState{}
	}
	return s
}

// subnetCheck reports a network whose subnets halvod chose, because a default was
// in use (TASK-0710).
func subnetCheck(stateDir string) (check doctor.Check, ok bool) {
	s := readBridgeState(stateDir)
	if len(s.Subnets.Chosen) == 0 {
		return check, false
	}
	var chosen, settings []string
	for _, p := range s.Subnets.Chosen {
		chosen = append(chosen, p.String())
		if p.Addr().Is4() {
			settings = append(settings, settingIPv4)
		} else {
			settings = append(settings, settingIPv6)
		}
	}
	return doctor.Check{ID: "bridge_subnet", Status: doctor.OK,
		Detail: "the servers of this node are in " + strings.Join(chosen, " and ") + ": the default was in use when halvod created the Docker network halvo. For another range set " + strings.Join(settings, " and ") + ". " + config.SettingsHint}, true
}

// bridgeCheck reports a halvo network that servers cannot use, or one that does
// not have the MTU of the node settings yet, and what to do. ok is false when
// there is nothing to report.
func bridgeCheck(stateDir string) (check doctor.Check, ok bool) {
	s := readBridgeState(stateDir)
	reason := terminalSafe(strings.TrimPrefix(s.Reason, "network: "))
	check = doctor.Check{ID: "bridge_mtu", Status: doctor.Warning,
		Detail: fmt.Sprintf("the halvo network has %s, the node settings want %s; servers run and start as before", mtuText(s.MTU), mtuText(s.Want))}
	const byItself = "nothing: halvod recreates the network by itself as soon as no server on this node uses it"
	switch s.State {
	case network.BridgeWaiting:
		check.Fix = byItself + ". To have it sooner, stop all servers of the node at a quiet time and start them again after 10 seconds"
	case network.BridgeFailed:
		check.Detail += ". halvod could not change it: " + reason
		check.Fix = "remove the cause, or set another MTU in the node settings; halvod tries again every 10 minutes while no server on this node uses the network"
	case network.BridgeForeign:
		check.Detail += ". halvod did not create this network and leaves it alone"
		check.Fix = "stop all servers of the node at a quiet time and run `docker network rm halvo`; halvod creates the network again within 10 seconds"
	case network.BridgeUnusable:
		check = doctor.Check{ID: "bridge_network", Status: doctor.Failed,
			Detail: "no server on this node starts, because the Docker network halvo or its firewall is missing or not as it must be: " + reason,
			Fix:    "remove the cause; halvod checks again every 10 seconds and creates a missing network by itself"}
		if s.Subnets.Fix != "" {
			check.Fix = terminalSafe(s.Subnets.Fix) + ". " + config.SettingsHint
		}
	default:
		return check, false
	}
	return check, true
}

func mtuText(mtu uint32) string {
	if mtu == 0 {
		return "Docker's default MTU"
	}
	return fmt.Sprintf("the MTU %d", mtu)
}
