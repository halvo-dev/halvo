package platform

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/advisory"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
	"google.golang.org/protobuf/proto"
)

// orphansStatus is the state file of the last orphan report (SPEC-0014 D2)
// that halvod doctor reads; it holds container IDs, names and label values.
const orphansStatus = "orphans.status"

// Roots of the IO weight probe (D49); tests replace them.
var (
	sysRoot    = "/sys"
	cgroupRoot = "/sys/fs/cgroup"
)

// probeIOWeight probes the data device of dir (the servers directory).
func probeIOWeight(dir string) resources.IOWeightProbe {
	major, minor, ok := blockDevice(dir)
	if !ok {
		return resources.IOWeightProbe{Detail: "the data directory's device cannot be determined"}
	}
	return resources.ProbeIOWeight(sysRoot, cgroupRoot, major, minor)
}

// nodeRuntime is the TASK-0132 part of NodeRuntimeReport: the orphan
// containers (D2) and the IO weight probe (D23, D49) next to TASK-0163's
// remote-settings fields, and the network modes that need a local flag
// (SPEC-0017 D3, D4). refresh runs every sample interval and signals Changed
// when the orphan set or the modes change.
type nodeRuntime struct {
	remoteSettingsDisabled bool
	dataMountTargets       bool // --allow-data-mount-targets (SPEC-0017 D6)
	ioWeight               resources.IOWeightProbe
	orphans                func(context.Context) ([]*daemonv1.OrphanContainer, error)
	stateDir               string
	logger                 *slog.Logger
	changed                chan struct{}
	// advisories is the SPEC-0012 D54 check; nil reports nothing.
	advisories *advisory.Checker
	// hostNetwork says why the node does not offer the mode HOST now, and
	// customNetworks are those of the operator a server can join; nil offers
	// nothing.
	hostNetwork    func() error
	customNetworks func(context.Context) []macvlan.CustomNetwork

	mu        sync.Mutex
	hostMode  bool
	networks  []*daemonv1.CustomNetwork
	last      []*daemonv1.OrphanContainer
	refreshed bool
}

func newNodeRuntime(c config.Config, probe resources.IOWeightProbe, orphans func(context.Context) ([]*daemonv1.OrphanContainer, error), logger *slog.Logger) *nodeRuntime {
	return &nodeRuntime{remoteSettingsDisabled: c.NoRemoteSettings, dataMountTargets: c.DataMountTargets, ioWeight: probe, orphans: orphans, stateDir: c.StateDir, logger: logger, changed: make(chan struct{}, 1)}
}

// report is the current NodeRuntimeReport (the orphans of the last refresh;
// the first call refreshes).
func (n *nodeRuntime) report(ctx context.Context) *daemonv1.NodeRuntimeReport {
	n.mu.Lock()
	refreshed := n.refreshed
	n.mu.Unlock()
	if !refreshed {
		n.refresh(ctx)
	}
	r := nodeRuntimeReport(n.remoteSettingsDisabled)
	r.IoWeightSupported = n.ioWeight.Supported
	r.DataMountTargetsAllowed = n.dataMountTargets
	if n.advisories != nil {
		n.advisories.Result(ctx).Fill(r)
	}
	n.mu.Lock()
	r.HostNetworkAllowed = n.hostMode
	for _, c := range n.networks {
		r.CustomNetworks = append(r.CustomNetworks, proto.CloneOf(c))
	}
	for _, o := range n.last {
		r.Orphans = append(r.Orphans, proto.Clone(o).(*daemonv1.OrphanContainer))
	}
	n.mu.Unlock()
	return r
}

// refresh reads what the report shows.
func (n *nodeRuntime) refresh(ctx context.Context) {
	n.refreshNetworks(ctx)
	n.refreshOrphans(ctx)
}

// customDrivers are the drivers of the operator's networks in the report.
var customDrivers = map[string]daemonv1.CustomNetworkDriver{
	"bridge":  daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_BRIDGE,
	"macvlan": daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_MACVLAN,
	"ipvlan":  daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_IPVLAN,
}

// refreshNetworks reads the network modes that the node offers, and signals a
// change.
func (n *nodeRuntime) refreshNetworks(ctx context.Context) {
	host := n.hostNetwork != nil && n.hostNetwork() == nil
	var networks []*daemonv1.CustomNetwork
	if n.customNetworks != nil {
		for _, c := range n.customNetworks(ctx) {
			out := &daemonv1.CustomNetwork{Name: c.Name, Driver: customDrivers[c.Driver]}
			if !c.Bridged() {
				out.Subnet, out.Gateway, out.IpRange = c.Subnet.String(), c.Gateway.String(), c.Range.String()
			}
			networks = append(networks, out)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if host == n.hostMode && slices.EqualFunc(networks, n.networks, func(a, b *daemonv1.CustomNetwork) bool { return proto.Equal(a, b) }) {
		return
	}
	n.hostMode, n.networks = host, networks
	n.signal()
}

// refreshOrphans lists the orphans; a changed set is logged (each new orphan
// once), written for the doctor and signaled. A failed listing keeps the last
// set.
func (n *nodeRuntime) refreshOrphans(ctx context.Context) {
	if n.orphans == nil {
		return
	}
	list, err := n.orphans(ctx)
	if err != nil {
		n.logger.Warn("orphan containers not listed", "error", err.Error())
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	first := !n.refreshed
	n.refreshed = true
	if !first && slices.EqualFunc(list, n.last, func(a, b *daemonv1.OrphanContainer) bool { return proto.Equal(a, b) }) {
		return
	}
	seen := map[string]bool{}
	for _, o := range n.last {
		seen[o.GetContainerId()] = true
	}
	for _, o := range list {
		if !seen[o.GetContainerId()] {
			n.logger.Warn("orphan container: Halvo labels but an unknown server; it is left untouched", "container_id", o.GetContainerId(), "name", o.GetName(), "label_server_id", o.GetServerId())
		}
	}
	n.last = list
	writeOrphans(n.stateDir, list)
	n.signal()
}

// signal queues one new NodeRuntimeReport.
func (n *nodeRuntime) signal() {
	select {
	case n.changed <- struct{}{}:
	default:
	}
}

type orphanRecord struct {
	ContainerID string `json:"container_id"`
	Name        string `json:"name"`
	ServerID    string `json:"server_id"`
}

// writeOrphans records the orphan set for halvod doctor (an empty set
// removes the file).
func writeOrphans(stateDir string, list []*daemonv1.OrphanContainer) {
	path := filepath.Join(stateDir, orphansStatus)
	if len(list) == 0 {
		_ = os.Remove(path)
		return
	}
	records := make([]orphanRecord, 0, len(list))
	for _, o := range list {
		records = append(records, orphanRecord{o.GetContainerId(), o.GetName(), o.GetServerId()})
	}
	b, err := json.Marshal(records)
	if err != nil {
		return
	}
	_ = persistStateFile(stateDir, orphansStatus, string(b))
}

// lifecycleChecks are the doctor's checks of SPEC-0014 D2 and D49 and of
// SPEC-0017 D3.
func lifecycleChecks(c config.Config) []doctor.Check {
	probe := probeIOWeight(c.ServersDir)
	weight := doctor.Check{ID: "io_weight", Status: doctor.OK, Detail: "supported (" + probe.Mode + " on " + probe.Device + ")"}
	if !probe.Supported {
		weight.Status, weight.Detail = doctor.Warning, "IO weight not supported on this node: "+probe.Detail
		weight.Fix = "use the bfq scheduler for the data disk (modprobe bfq; echo bfq > /sys/block/<disk>/queue/scheduler, persistently through a udev rule) or enable iocost for it in /sys/fs/cgroup/io.cost.qos; until then io_weight is ignored"
	}
	orphans := doctor.Check{ID: "orphan_containers", Status: doctor.OK, Detail: "none"}
	if b, err := os.ReadFile(filepath.Join(c.StateDir, orphansStatus)); err == nil && len(b) > 0 && len(b) < 64<<10 {
		var records []orphanRecord
		if json.Unmarshal(b, &records) == nil && len(records) > 0 {
			detail := ""
			for i, r := range records {
				if i == 5 {
					detail += ", …"
					break
				}
				if i > 0 {
					detail += ", "
				}
				detail += r.Name + " (" + r.ServerID + ")"
			}
			orphans.Status, orphans.Detail = doctor.Warning, terminalSafe(detail)
			orphans.Fix = "these containers carry Halvo labels but belong to no server of this node; Halvo never touches them: inspect and remove them with docker rm if they are not needed"
		}
	}
	return []doctor.Check{weight, orphans, hostNetworkCheck(c)}
}

// terminalSafe replaces control and format characters of Docker-provided
// text (container names, label values) before the doctor prints it.
func terminalSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}
