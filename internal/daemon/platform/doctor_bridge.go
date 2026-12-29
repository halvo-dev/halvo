package platform

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/network"
)

// bridgeStatus is the state file with the state of the halvo network, written by
// the running daemon for `halvod doctor` (TASK-0675).
const bridgeStatus = "bridge-mtu.status"

const (
	maxBridgeReason = 300
	maxBridgeStatus = 4096 // JSON writes some bytes of the reason as six
)

func persistBridgeStatus(stateDir string, s network.BridgeStatus) error {
	// Joined errors have a line each.
	s.Reason = strings.ReplaceAll(s.Reason, "\n", "; ")
	s.Reason = s.Reason[:min(len(s.Reason), maxBridgeReason)]
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return persistStateFile(stateDir, bridgeStatus, string(b))
}

// bridgeCheck reports a halvo network that servers cannot use, or one that does
// not have the MTU of the node settings yet, and what to do. ok is false when
// there is nothing to report.
func bridgeCheck(stateDir string) (check doctor.Check, ok bool) {
	b, err := os.ReadFile(filepath.Join(stateDir, bridgeStatus)) //nolint:gosec // daemon state file
	var s network.BridgeStatus
	if err != nil || len(b) > maxBridgeStatus || json.Unmarshal(b, &s) != nil {
		return check, false
	}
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
			Detail: "no server on this node starts, because the Docker network halvo is missing or not as it must be: " + reason,
			Fix:    "remove the cause; halvod checks again every 10 seconds and creates a missing network by itself"}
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
