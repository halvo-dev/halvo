package nodelink

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/servers"
)

// SPEC-0004 NodeLink additions (D15, D27, D48, D54, D60, D69, D74).

var errInvalidFacts = errors.New("nodelink: invalid SystemInfo facts")

// MaxReportSkew bounds how far a report's sampled_at may lie ahead of the
// panel clock; later reports are dropped.
const MaxReportSkew = 5 * time.Minute

var (
	errReportEpoch  = errors.New("ResourceReport of another enrollment epoch")
	errReportFuture = errors.New("ResourceReport sampled_at more than 5 min ahead of the panel clock")
)

// DroppedReportLogInterval bounds the log of invalid resource reports to one
// line per node and interval; the rest are only counted in that line.
const DroppedReportLogInterval = time.Minute

// logThrottle limits a warning or error to one line per node and interval. It is a
// log throttle, not domain state: losing it on restart costs one log line.
type logThrottle struct {
	mu         sync.Mutex
	last       map[string]time.Time
	suppressed map[string]int
}

// allow reports the number of skipped lines since the last logged line.
func (l *logThrottle) allow(nodeID string, clk clock.Clock, interval time.Duration) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.allowLocked(nodeID, clk, interval)
}

// allowLocked lets callers update their pending summary under the same lock.
func (l *logThrottle) allowLocked(nodeID string, clk clock.Clock, interval time.Duration) (int, bool) {
	if l.last == nil {
		l.last, l.suppressed = map[string]time.Time{}, map[string]int{}
	}
	now := clk.Now()
	if last, seen := l.last[nodeID]; seen && now.Sub(last) < interval {
		l.suppressed[nodeID]++
		return 0, false
	}
	suppressed := l.suppressed[nodeID]
	l.last[nodeID], l.suppressed[nodeID] = now, 0
	return suppressed, true
}

func (h *Handler) dropReport(ctx context.Context, nodeID string, cause error) {
	if suppressed, ok := h.reportLog.allow(nodeID, h.Clock, DroppedReportLogInterval); ok {
		h.Logger.ErrorContext(ctx, "invalid ResourceReport dropped", "node_id", nodeID, "dropped", suppressed+1, "error", cause.Error())
	}
}

// logHostFacts logs the host facts and the values in force a stored report was
// stripped of (TASK-0580, TASK-0539). They only inform, so they never cost the
// rest of the report.
func (h *Handler) logHostFacts(ctx context.Context, nodeID string, leftOut error) {
	if leftOut == nil {
		return
	}
	if suppressed, ok := h.hostFactsLog.allow(nodeID, h.Clock, DroppedReportLogInterval); ok {
		h.Logger.WarnContext(ctx, "invalid host facts or settings of a report left out", "node_id", nodeID, "reports", suppressed+1, "error", leftOut.Error())
	}
}

var userlandProxies = map[daemonv1.UserlandProxy]string{
	daemonv1.UserlandProxy_USERLAND_PROXY_ENABLED: "enabled", daemonv1.UserlandProxy_USERLAND_PROXY_DISABLED: "disabled",
	daemonv1.UserlandProxy_USERLAND_PROXY_UNKNOWN: "unknown",
}

var thpModes = map[daemonv1.ThpMode]string{
	daemonv1.ThpMode_THP_MODE_ALWAYS: "always", daemonv1.ThpMode_THP_MODE_MADVISE: "madvise",
	daemonv1.ThpMode_THP_MODE_NEVER: "never", daemonv1.ThpMode_THP_MODE_UNKNOWN: "unknown",
}

var checkIDs = map[daemonv1.NodeCheckId]string{
	daemonv1.NodeCheckId_NODE_CHECK_ID_DISK_QUOTA: "disk_quota", daemonv1.NodeCheckId_NODE_CHECK_ID_DOCKER_DATA_ROOT: "docker_data_root",
	daemonv1.NodeCheckId_NODE_CHECK_ID_USERLAND_PROXY: "userland_proxy", daemonv1.NodeCheckId_NODE_CHECK_ID_TRANSPARENT_HUGE_PAGES: "transparent_huge_pages",
	daemonv1.NodeCheckId_NODE_CHECK_ID_CGROUP: "cgroup", daemonv1.NodeCheckId_NODE_CHECK_ID_LEGACY_VOLUMES: "legacy_volumes",
	daemonv1.NodeCheckId_NODE_CHECK_ID_MEMORY: "memory",
	// SPEC-0012 D54 (S-14): warn only; a failed status is refused below.
	daemonv1.NodeCheckId_NODE_CHECK_ID_RUNTIME_ADVISORIES: "runtime_advisories",
	// TASK-0240 (audit J-10): warn only; checkFirewall validates its fields.
	daemonv1.NodeCheckId_NODE_CHECK_ID_FIREWALL: "firewall",
}

var firewallManagers = map[daemonv1.FirewallManager]string{
	daemonv1.FirewallManager_FIREWALL_MANAGER_UFW: "ufw", daemonv1.FirewallManager_FIREWALL_MANAGER_FIREWALLD: "firewalld",
}

var checkStatuses = map[daemonv1.CheckStatus]string{
	daemonv1.CheckStatus_CHECK_STATUS_OK: "ok", daemonv1.CheckStatus_CHECK_STATUS_WARNING: "warning",
	daemonv1.CheckStatus_CHECK_STATUS_FAILED: "failed",
}

// facts validates and converts the SPEC-0004 SystemInfo facts (AC-26, S-07):
// every enum known (UNSPECIFIED rejected), ≤ 32 checks with unique IDs,
// ≤ 256 cores numbered 0…n−1 without gaps with 1–8 distinct logical CPUs
// each, no logical CPU in two cores.
func facts(s *daemonv1.SystemInfo) (infra.Facts, error) {
	var f infra.Facts
	var ok bool
	if f.DiskQuotaMode, ok = servers.QuotaModes[s.GetDiskQuotaMode()]; !ok {
		return f, errInvalidFacts
	}
	if f.UserlandProxy, ok = userlandProxies[s.GetUserlandProxy()]; !ok {
		return f, errInvalidFacts
	}
	if f.TransparentHugePages, ok = thpModes[s.GetTransparentHugePages()]; !ok {
		return f, errInvalidFacts
	}
	if len(s.GetChecks()) > infra.MaxChecks || len(s.GetCpuCores()) > infra.MaxCores || s.GetLegacyVolumeCount() > 1<<20 {
		return f, errInvalidFacts
	}
	seen := map[string]bool{}
	for _, c := range s.GetChecks() {
		id, ok1 := checkIDs[c.GetId()]
		st, ok2 := checkStatuses[c.GetStatus()]
		if !ok1 || !ok2 || seen[id] || (id == "runtime_advisories" && st == "failed") {
			return f, errInvalidFacts
		}
		seen[id] = true
		check, ok := checkFirewall(infra.Check{ID: id, Status: st}, c)
		if !ok {
			return f, errInvalidFacts
		}
		f.Checks = append(f.Checks, check)
	}
	cpus := map[uint32]bool{}
	for i, c := range s.GetCpuCores() {
		if c.GetIndex() != uint32(i) || len(c.GetLogicalCpus()) < 1 || len(c.GetLogicalCpus()) > infra.MaxLogicalPerCore {
			return f, errInvalidFacts
		}
		core := infra.Core{Index: i, LogicalCPUs: make([]int, 0, len(c.GetLogicalCpus()))}
		for _, l := range c.GetLogicalCpus() {
			if cpus[l] || l > 4095 {
				return f, errInvalidFacts
			}
			cpus[l] = true
			core.LogicalCPUs = append(core.LogicalCPUs, int(l))
		}
		f.Cores = append(f.Cores, core)
	}
	f.CPUBurstSupported = s.GetCpuBurstSupported()
	f.DockerDataRootSeparate, f.ServersDirSeparate = s.DockerDataRootSeparate, s.ServersDirSeparate
	f.LegacyVolumeCount = int32(s.GetLegacyVolumeCount()) //nolint:gosec // bounded above
	return f, nil
}

// validateHelloResources checks the AppliedResources and MigrationStatus
// lists of a Hello without state (≤ 100 each, AC-60).
func validateHelloResources(req *daemonv1.HelloRequest) error {
	if len(req.GetAppliedResources()) > servers.MaxAppliedPerHello || len(req.GetMigrations()) > infra.MaxMigrations {
		return errInvalidFacts
	}
	for _, a := range req.GetAppliedResources() {
		if servers.ValidateApplied(a) != nil {
			return errInvalidFacts
		}
	}
	for _, m := range req.GetMigrations() {
		if servers.ValidateMigration(m) != nil {
			return errInvalidFacts
		}
	}
	return nil
}

// resourceReport applies one ResourceReport (§ Behavior 12): only for the
// stream's node in its current epoch (an old epoch changes nothing and is
// logged, S-04), at most one per ReportInterval (later ones are dropped,
// S-07); the node and server samples are stored in one transaction.
func (h *Handler) resourceReport(ctx context.Context, nodeID string, epoch int64, r *daemonv1.ResourceReport) error {
	if r.GetEpoch() != uint64(epoch) { //nolint:gosec // epoch >= 1
		// The node sets the epoch: the log is throttled like invalid reports.
		h.dropReport(ctx, nodeID, errReportEpoch)
		return nil
	}
	if r.GetSampledAt().AsTime().After(h.Clock.Now().Add(MaxReportSkew)) {
		// A sample from the future would block every later one (only a
		// newer sampled_at replaces the stored sample).
		h.dropReport(ctx, nodeID, errReportFuture)
		return nil
	}
	recorded := false
	err := h.inEpochNodeWrite(ctx, nodeID, epoch, func(tx pgx.Tx) error {
		recorded = false
		n := r.GetNode()
		ok, err := h.Infra.RecordUsage(ctx, tx, nodeID, infra.Usage{
			SampledAt: r.GetSampledAt().AsTime(), CPUPressureAvg10: int32(n.GetCpuPressureAvg10Permille()), //nolint:gosec // ≤ 1000
			CPUPressureAvg60: int32(n.GetCpuPressureAvg60Permille()), MemoryAvailableBytes: int64(n.GetMemoryAvailableBytes()), //nolint:gosec // ≤ 1000, ≤ 2^62
			DataCapacityBytes: int64(n.GetDataCapacityBytes()), DataFreeBytes: int64(n.GetDataFreeBytes()), //nolint:gosec // ≤ 2^62
			DataCommittedBytes: int64(n.GetDataCommittedBytes()), ReserveMonitorTripped: n.GetReserveMonitorTripped(), //nolint:gosec // ≤ 2^62
		})
		if err != nil || !ok {
			if err == nil {
				h.Logger.DebugContext(ctx, "ResourceReport within the rate limit dropped", "node_id", nodeID)
			}
			return err
		}
		migs, err := h.Servers.ApplyReportServers(ctx, tx, nodeID, r)
		if err != nil {
			return err
		}
		if err := h.Infra.SetMigrations(ctx, tx, nodeID, migs); err != nil {
			return err
		}
		recorded = true
		return nil
	})
	// SPEC-0014 D57: the accepted node sample joins the in-memory hour of
	// getNodeStats after its transaction committed (a v1.9 node's sample
	// has no CPU usage or total memory: ForContract stripped them).
	if err == nil && recorded {
		n := r.GetNode()
		sample := infra.StatsSample{SampledAt: r.GetSampledAt().AsTime(),
			CPUUsagePermille: int64(n.GetCpuUsagePermille()), MemoryTotalBytes: int64(n.GetMemoryTotalBytes()), //nolint:gosec // ≤ 2^62
			MemoryAvailableBytes: int64(n.GetMemoryAvailableBytes()), DataCapacityBytes: int64(n.GetDataCapacityBytes()), //nolint:gosec // ≤ 2^62
			DataFreeBytes: int64(n.GetDataFreeBytes())} //nolint:gosec // ≤ 2^62
		if n != nil {
			h.logHostFacts(ctx, nodeID, sample.AddNodeUse(n))
		}
		h.Infra.Stats().Record(nodeID, sample, h.Clock.Now())
	}
	return err
}

// checkFirewall adds the firewall check's manager and blocked ports
// (TASK-0240): they belong to a firewall warning only, which must carry a
// known manager and 1–2 distinct ports 1–65535; the firewall check is never
// failed (warn only) and no other check carries them.
func checkFirewall(check infra.Check, c *daemonv1.NodeCheck) (infra.Check, bool) {
	manager, ports := c.GetFirewallManager(), c.GetFirewallBlockedPorts()
	bare := manager == daemonv1.FirewallManager_FIREWALL_MANAGER_UNSPECIFIED && len(ports) == 0
	switch {
	case check.ID != "firewall":
		return check, bare
	case check.Status == "failed":
		return check, false
	case check.Status == "ok":
		return check, bare
	}
	name, ok := firewallManagers[manager]
	if !ok || len(ports) < 1 || len(ports) > 2 {
		return check, false
	}
	check.FirewallManager = name
	for _, p := range ports {
		if p < 1 || p > 65535 || slices.Contains(check.FirewallBlockedPorts, int(p)) {
			return check, false
		}
		check.FirewallBlockedPorts = append(check.FirewallBlockedPorts, int(p))
	}
	return check, true
}
