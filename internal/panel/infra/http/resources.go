package http

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	servershttp "github.com/halvo/halvo/internal/panel/servers/http"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// NodeResources is the servers module's node view (SPEC-0004 § Behavior
// 18): allocation and core holders are server data.
type NodeResources interface {
	NodeView(ctx context.Context, nodeID string) (servers.NodeView, error)
	UnappliedNodeSettings(ctx context.Context, node infra.Node, uploadSFTP nodesettings.UploadSFTP, bridgeMTU int32) ([]openapi.UnappliedNodeSetting, error)
	UnappliedBackupExports(ctx context.Context, node infra.Node, settings nodesettings.BackupExports) ([]openapi.UnappliedNodeSetting, error)
	UnappliedPullSettings(node infra.Node, settings nodesettings.Pull) []openapi.UnappliedNodeSetting
	DeployableNodes(ctx context.Context, scope authz.NodeScope, f servers.DeployableFilter) ([]infra.Node, error)
	UpdateNodeSettings(ctx context.Context, subj authz.Subject, nodeID string, upd servers.SettingsUpdate) (servers.NodeView, error)
	// TASK-0539: the daemon settings (SPEC-0017 D9).
	NodeDaemonSettings(ctx context.Context, nodeID string) (nodesettings.DaemonView, error)
	UpdateNodeDaemonSettings(ctx context.Context, subj authz.Subject, nodeID string, update nodesettings.DaemonUpdate) (nodesettings.DaemonView, error)
	// SPEC-0005 node allocations (§ Behavior 1).
	ListNodeAllocations(ctx context.Context, subj authz.Subject, nodeID string, f infra.AllocationFilter) ([]servers.NodeAllocationView, error)
	CreateNodeAllocations(ctx context.Context, subj authz.Subject, nodeID string, in servers.NodeAllocationInput, idemKey *string) (servers.CreateResult, error)
	UpdateNodeAllocation(ctx context.Context, subj authz.Subject, nodeID, allocID string, in servers.NodeAllocationUpdate) (servers.NodeAllocationView, error)
	MoveNodeAllocations(ctx context.Context, subj authz.Subject, nodeID, oldIP, newIP string) (int, error)
	DeleteNodeAllocations(ctx context.Context, subj authz.Subject, nodeID string, allocIDs []string, ip *string, single bool) (int, error)
	// TASK-0537: a power action for every server of the node.
	NodePower(ctx context.Context, subj authz.Subject, nodeID, action string) (int, error)
}

// SetResources wires the servers module (set once at startup).
func (h *Handlers) SetResources(r NodeResources) { h.resources = r }

// withView adds the SPEC-0004 node properties (admins only: every node
// operation checks admin.nodes.manage). Facts stay absent until the first
// Hello of a v1.3 daemon; settings are always sent.
func withView(out *openapi.Node, v servers.NodeView) {
	r := v.Resources
	if len(r.BackupsDir) > 0 {
		var usage openapi.BackupsDirUsage
		if json.Unmarshal(r.BackupsDir, &usage) == nil {
			out.BackupsDir = &usage
		}
	}
	out.DiskQuotaMode = (*openapi.DiskQuotaMode)(r.DiskQuotaMode)
	out.UserlandProxy = (*openapi.UserlandProxy)(r.UserlandProxy)
	out.TransparentHugePages = (*openapi.ThpMode)(r.TransparentHugePages)
	out.CpuBurstSupported, out.DockerDataRootSeparate, out.ServersDirSeparate = r.CPUBurstSupported, r.DockerDataRootSeparate, r.ServersDirSeparate
	if r.LegacyVolumeCount != nil {
		n := int(*r.LegacyVolumeCount)
		out.LegacyVolumeCount = &n
	}
	if r.Checks != nil {
		checks := make([]openapi.NodeCheck, 0, len(r.Checks))
		for _, c := range r.Checks {
			checks = append(checks, nodeCheck(c))
		}
		out.Checks = &checks
	}
	if v.Cores != nil {
		cores := make([]openapi.NodeCpuCore, 0, len(v.Cores))
		for _, c := range v.Cores {
			cores = append(cores, openapi.NodeCpuCore{Index: c.Index, LogicalCpus: append([]int{}, c.LogicalCPUs...), ServerId: c.ServerID,
				Desired: c.Desired, Running: c.Running, ContentionAcknowledged: c.Acked})
		}
		out.CpuCores = &cores
	}
	if r.Migrations != nil {
		migs := make([]openapi.MigrationStatus, 0, len(r.Migrations))
		for _, m := range r.Migrations {
			migs = append(migs, servershttp.MigrationJSON(m))
		}
		out.Migrations = &migs
	}
	if u := v.Usage; u != nil {
		tripped := u.ReserveMonitorTripped
		out.Usage = &openapi.NodeUsage{SampledAt: u.SampledAt.UTC(), CpuPressureAvg10: float32(u.CPUPressureAvg10) / 10,
			CpuPressureAvg60: float32(u.CPUPressureAvg60) / 10, MemoryAvailableBytes: int(u.MemoryAvailableBytes),
			DataCapacityBytes: int(u.DataCapacityBytes), DataFreeBytes: int(u.DataFreeBytes), DataCommittedBytes: int(u.DataCommittedBytes),
			ReserveMonitorTripped: &tripped}
	}
	if a := r.AutoAllocation; a != nil {
		out.AutoAllocation = &openapi.AutoAllocationSettings{Enabled: a.Enabled, PortStart: int(a.PortStart), PortEnd: int(a.PortEnd)}
	}
	st := r.Settings
	upload, download := st.BackupUploadLimitKiB, st.BackupDownloadLimitKiB
	var pool *openapi.MacvlanPool
	if p := v.Macvlan; p != nil {
		pool = &openapi.MacvlanPool{Subnet: p.Subnet, Gateway: p.Gateway, IpRange: p.IPRange}
	}
	local := openapi.NodeSettings_BackupLocalMaxBytes{}
	_ = local.FromNodeSettingsBackupLocalMaxBytes1(st.BackupLocalMaxBytes)
	out.Settings = &openapi.NodeSettings{BackupUploadLimitKib: &upload, BackupDownloadLimitKib: &download, BackupLocalMaxBytes: &local, DiskOverallocationPercent: int(st.DiskOverallocationPercent),
		MemoryOverallocationPercent: int(st.MemoryOverallocationPercent), ReservedSharedCores: int(st.ReservedSharedCores),
		MemoryReserveMib: int(st.MemoryReserveMiB), SftpReadOnly: &v.SftpReadOnly, Macvlan: pool}
	uploadLimit := int(v.UploadSFTP.UploadLimitMiB)
	sftpUserSessions := int(v.UploadSFTP.SFTPUserSessions)
	sftpPreAuth := int(v.UploadSFTP.SFTPPreAuth)
	out.Settings.UploadLimitMib = &uploadLimit
	out.Settings.SftpMaxSessionsPerUserServer = &sftpUserSessions
	out.Settings.SftpMaxAuthenticatingConnectionsPerIp = &sftpPreAuth
	out.Settings.SftpKeyOnly = &v.UploadSFTP.SFTPKeyOnly
	withContainer(out.Settings, v.Container)
	cd := v.CrashDefaults
	out.Settings.CrashDefaults = &openapi.NodeCrashDefaults{Enabled: cd.Enabled, CleanExitIsCrash: cd.CleanExitIsCrash,
		LockSeconds: int(cd.LockSeconds), ExcerptLines: int(cd.ExcerptLines)}
	withNetwork(out, v)
	// Absent while the node uses its own default (SPEC-0006 D124).
	out.Settings.BackupExportMaxBytes = v.BackupExports.MaxBytes
	digest := openapi.BackupArchiveDigest(v.BackupExports.ArchiveDigest)
	out.Settings.BackupArchiveDigest = &digest
	withPull(out.Settings, v.Pull)
	// SPEC-0014 D70 (TASK-0183).
	out.MaintenanceMode = &v.MaintenanceMode
	// SPEC-0010 D46 (TASK-0093).
	if v.SftpReadOnlyState != "" {
		state := openapi.NodeSftpReadOnlyState(v.SftpReadOnlyState)
		out.SftpReadOnlyState = &state
	}
	a := v.Allocation
	out.Allocation = &openapi.NodeAllocation{DiskAllocatedBytes: int(a.DiskAllocatedBytes), DiskAllowedBytes: intPtr(a.DiskAllowedBytes),
		DiskUsedBytes: intPtr(a.DiskUsedBytes), MemoryAllocatedMib: int(a.MemoryAllocatedMiB), MemoryAllowedMib: intPtr(a.MemoryAllowedMiB),
		MemoryReserveMib: int(a.MemoryReserveMiB), MemoryTotalMib: intPtr(a.MemoryTotalMiB), UnlimitedDiskServers: a.UnlimitedDiskServers,
		OverAllowed: a.OverAllowed}
}

// withNetwork adds the default network and what the node's operator allows
// (SPEC-0017 D3 to D6): null until a node with NodeLink v1.13 reported it.
func withNetwork(out *openapi.Node, v servers.NodeView) {
	d := openapi.NodeDefaultNetwork{Mode: openapi.NetworkMode(v.DefaultNetwork.Mode)}
	if v.DefaultNetwork.Name != "" {
		d.NetworkName = &v.DefaultNetwork.Name
	}
	out.Settings.DefaultNetwork, out.ReducedIsolation = &d, &v.ReducedIsolation
	c := v.Consent
	if !c.Reported {
		return
	}
	networks := make([]openapi.NodeCustomNetwork, 0, len(c.CustomNetworks))
	for _, n := range c.CustomNetworks {
		network := openapi.NodeCustomNetwork{Name: n.Name, Driver: openapi.NodeCustomNetworkDriver(n.Driver)}
		if p := n.Pool(); p != nil {
			network.Subnet, network.Gateway, network.IpRange = &p.Subnet, &p.Gateway, &p.IPRange
		}
		networks = append(networks, network)
	}
	out.HostNetworkAllowed, out.CustomNetworks, out.DataMountTargetsAllowed = &c.HostNetwork, &networks, &c.DataMountTargets
}

// withContainer adds the container defaults (TASK-0534, TASK-0675).
func withContainer(out *openapi.NodeSettings, c nodesettings.Container) {
	tmpfs, pids, mtu, lines, backlog := int(c.TmpfsSizeMiB), int(c.Pids), int(c.BridgeMTU), int(c.ConsoleLines), int(c.ConsoleBacklogLines)
	out.TmpfsSizeMib, out.TmpfsExec, out.Pids, out.DnsServers = &tmpfs, &c.TmpfsExec, &pids, &c.DNSServers
	out.BridgeMtu, out.ChownOnStart, out.ConsoleLinesPerSecond, out.ConsoleBacklogLines = &mtu, &c.ChownOnStart, &lines, &backlog
}

// withPull adds what the remote pulls of the node may reach (SPEC-0014 D78).
func withPull(out *openapi.NodeSettings, p nodesettings.Pull) {
	entries := make([]openapi.PullAllowEntry, 0, len(p.PrivateAllowlist))
	for _, t := range p.PrivateAllowlist {
		ports := make([]int, 0, len(t.Ports))
		for _, port := range t.Ports {
			ports = append(ports, int(port))
		}
		entries = append(entries, openapi.PullAllowEntry{Host: t.Host, Ports: ports})
	}
	plain, redirects := openapi.PullPlainHttpMode(p.PlainHTTP), int(p.MaxRedirects)
	out.PullPrivateAllowlist, out.PullPlainHttp, out.PullMaxRedirects = &entries, &plain, &redirects
}

func intPtr(v *int64) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

// node renders a node with its resource view.
func (h *Handlers) node(ctx context.Context, n infra.Node) (openapi.Node, error) {
	out := nodeJSON(n, h.svc.Now(), h.svc.StartedAt())
	if err := h.withInfra(ctx, &out, n); err != nil {
		return openapi.Node{}, err
	}
	if h.resources == nil {
		return out, nil
	}
	v, err := h.resources.NodeView(ctx, n.ID)
	if err != nil {
		return openapi.Node{}, err
	}
	withView(&out, v)
	if n.ContractVersion != nil && n.LastSeenAt != nil {
		outdated := !n.KnowsContainerSettings()
		out.Settings.NodeOutdated = &outdated
		fields, err := h.resources.UnappliedNodeSettings(ctx, n, v.UploadSFTP, v.Container.BridgeMTU)
		if err != nil {
			return openapi.Node{}, err
		}
		exports, err := h.resources.UnappliedBackupExports(ctx, n, v.BackupExports)
		if err != nil {
			return openapi.Node{}, err
		}
		fields = append(fields, exports...)
		if fields = append(fields, h.resources.UnappliedPullSettings(n, v.Pull)...); fields != nil {
			out.Settings.UnappliedFields = &fields
		}
	}
	return out, nil
}

// withInfra adds the SPEC-0014 node properties (TASK-0136): the tags (D20)
// and the latest NodeRuntimeReport (D2, D37, D59), null until a v1.10 node
// reported it. TASK-0580: the advertised addresses and the host facts of a
// v1.13 node.
func (h *Handlers) withInfra(ctx context.Context, out *openapi.Node, n infra.Node) error {
	tags, err := h.svc.NodeTags(ctx, nil, n.ID)
	if err != nil {
		return err
	}
	out.Tags = &tags
	advertised, err := h.svc.AdvertisedIPs(ctx, nil, n.ID)
	if err != nil {
		return err
	}
	swap := openapi.SwapAccountingUnknown
	out.AdvertisedIps, out.SwapAccounting = &advertised, &swap
	rt, err := h.svc.NodeRuntimeOf(ctx, nil, n.ID)
	if err != nil || !rt.Reported {
		return err
	}
	if n.SupportsHostFacts() {
		if rt.SwapAccounting != "" {
			swap = openapi.SwapAccounting(rt.SwapAccounting)
		}
		if rt.InterfaceAddresses != nil {
			addresses := make([]openapi.NodeInterfaceAddress, 0, len(rt.InterfaceAddresses))
			for _, a := range rt.InterfaceAddresses {
				addresses = append(addresses, openapi.NodeInterfaceAddress{Interface: a.Interface, Address: a.Address})
			}
			out.InterfaceAddresses = &addresses
		}
	}
	orphans := make([]openapi.OrphanContainer, 0, len(rt.Orphans))
	for _, o := range rt.Orphans {
		orphans = append(orphans, openapi.OrphanContainer{ContainerId: o.ContainerID, Name: o.Name, ServerId: o.ServerID})
	}
	locked := make([]openapi.RemoteSettingsLockedField, 0, len(rt.LockedFields))
	for _, f := range rt.LockedFields {
		locked = append(locked, openapi.RemoteSettingsLockedField(f))
	}
	disabled, io := rt.RemoteSettingsDisabled, rt.IOWeightSupported
	out.OrphanContainers, out.RemoteSettingsDisabled, out.RemoteSettingsLockedFields, out.IoWeightSupported = &orphans, &disabled, &locked, &io
	if a := rt.Advisories; a != nil {
		// SPEC-0012 D54 (S-14): the node's matched runtime advisories.
		matches := make([]openapi.RuntimeAdvisoryMatch, 0, len(a.Matches))
		for _, m := range a.Matches {
			cms := make([]openapi.RuntimeComponentMatch, 0, len(m.Matches))
			for _, c := range m.Matches {
				cms = append(cms, openapi.RuntimeComponentMatch{Component: openapi.RuntimeComponent(c.Component), Installed: c.Installed, Fixed: c.Fixed})
			}
			matches = append(matches, openapi.RuntimeAdvisoryMatch{Id: m.ID, Severity: openapi.AdvisorySeverity(m.Severity), Matches: cms})
		}
		state := openapi.AdvisoryListState(a.List)
		out.RuntimeAdvisories, out.AdvisoryList, out.AdvisoriesIssuedAt = &matches, &state, a.IssuedAt
		out.RuntimeVersions = &openapi.RuntimeVersions{Docker: a.Versions.Docker, Containerd: a.Versions.Containerd, Runc: a.Versions.Runc, Kernel: a.Versions.Kernel}
	}
	return nil
}

func optInt32(f *jsonbody.Fields, obj jsonbody.Object, name string, lo, hi int64) *int32 {
	v, present := obj[name]
	if !present {
		f.Add("/"+name, apierrors.ValidationFailed)
		return nil
	}
	if v == nil {
		return nil
	}
	n, ok := f.Int("", obj, name, lo, hi)
	if !ok {
		return nil
	}
	i := int32(n) //nolint:gosec // range-checked
	return &i
}

// parseContainer reads the container defaults (TASK-0534); absent or null
// keeps a value. The address rules of dns_servers and the lowest MTU are
// checked on saving.
func parseContainer(f *jsonbody.Fields, obj jsonbody.Object) nodesettings.ContainerUpdate {
	var u nodesettings.ContainerUpdate
	for _, v := range []struct {
		name   string
		dst    **int32
		lo, hi int64
	}{
		{nodesettings.TmpfsSizeField, &u.TmpfsSizeMiB, 1, nodesettings.MaxTmpfsSizeMiB},
		{nodesettings.PidsField, &u.Pids, 1, nodesettings.MaxPids},
		{nodesettings.BridgeMTUField, &u.BridgeMTU, 0, nodesettings.MaxBridgeMTU},
		{nodesettings.ConsoleLinesField, &u.ConsoleLines, 1, nodesettings.MaxConsoleLines},
		{nodesettings.ConsoleBacklogField, &u.ConsoleBacklogLines, 1, nodesettings.MaxConsoleBacklog},
	} {
		if obj[v.name] != nil {
			*v.dst = optInt32(f, obj, v.name, v.lo, v.hi)
		}
	}
	for _, v := range []struct {
		name string
		dst  **bool
	}{{nodesettings.TmpfsExecField, &u.TmpfsExec}, {nodesettings.ChownOnStartField, &u.ChownOnStart}} {
		if raw := obj[v.name]; raw != nil {
			if b, ok := raw.(bool); ok {
				*v.dst = &b
			} else {
				f.Add("/"+v.name, apierrors.ValidationFailed)
			}
		}
	}
	if raw := obj[nodesettings.DNSServersField]; raw != nil {
		list, ok := raw.([]any)
		if !ok || len(list) > nodesettings.MaxDNSServers {
			f.Add("/"+nodesettings.DNSServersField, apierrors.ValidationFailed)
			return u
		}
		servers := make([]string, 0, len(list))
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				f.Add("/"+nodesettings.DNSServersField, apierrors.ValidationFailed)
				return u
			}
			servers = append(servers, s)
		}
		u.DNSServers = &servers
	}
	return u
}

// parseBackupExports reads the settings for backup exports (TASK-0637); absent
// or null keeps a value.
func parseBackupExports(f *jsonbody.Fields, obj jsonbody.Object) nodesettings.BackupExportsUpdate {
	var u nodesettings.BackupExportsUpdate
	if obj[nodesettings.BackupExportMaxBytesField] != nil {
		if n, ok := f.Int("", obj, nodesettings.BackupExportMaxBytesField, 0, math.MaxInt64); ok {
			u.MaxBytes = &n
		}
	}
	if raw := obj[nodesettings.BackupArchiveDigestField]; raw != nil {
		if s, ok := raw.(string); ok && openapi.BackupArchiveDigest(s).Valid() {
			u.ArchiveDigest = &s
		} else {
			f.Add("/"+nodesettings.BackupArchiveDigestField, apierrors.ValidationFailed)
		}
	}
	return u
}

// parsePull reads the settings for remote pulls (SPEC-0014 D78); absent or null
// keeps a value. The entries are checked on saving.
func parsePull(f *jsonbody.Fields, obj jsonbody.Object) nodesettings.PullUpdate {
	var u nodesettings.PullUpdate
	if raw := obj[nodesettings.PullAllowlistField]; raw != nil {
		u.PrivateAllowlist = parsePullTargets(f, raw)
	}
	if raw := obj[nodesettings.PullPlainHTTPField]; raw != nil {
		if s, ok := raw.(string); ok && openapi.PullPlainHttpMode(s).Valid() {
			u.PlainHTTP = &s
		} else {
			f.Add("/"+nodesettings.PullPlainHTTPField, apierrors.ValidationFailed)
		}
	}
	if obj[nodesettings.PullRedirectsField] != nil {
		u.MaxRedirects = optInt32(f, obj, nodesettings.PullRedirectsField, 0, safehttp.MaxRedirectsLimit)
	}
	return u
}

func parsePullTargets(f *jsonbody.Fields, raw any) *[]nodesettings.PullTarget {
	const field = "/" + nodesettings.PullAllowlistField
	list, ok := raw.([]any)
	if !ok {
		f.Add(field, apierrors.ValidationFailed)
		return nil
	}
	targets := make([]nodesettings.PullTarget, 0, len(list))
	for i, item := range list {
		p := field + "/" + strconv.Itoa(i)
		entry, ok := item.(jsonbody.Object)
		if !ok {
			f.Add(p, apierrors.ValidationFailed)
			continue
		}
		f.Only(p, entry, "host", "ports")
		host, _ := f.String(p, entry, "host", true)
		target := nodesettings.PullTarget{Host: host}
		ports, ok := entry["ports"].([]any)
		for _, port := range ports {
			number, _ := port.(json.Number)
			n, err := strconv.ParseUint(number.String(), 10, 32)
			ok = ok && err == nil
			target.Ports = append(target.Ports, uint32(n))
		}
		if !ok {
			f.Add(p+"/ports", apierrors.ValidationFailed)
		}
		targets = append(targets, target)
	}
	return &targets
}

// ParseNodeSettings reads a NodeSettingsUpdate strictly. Null keeps a value
// unless the individual field permits clearing.
func ParseNodeSettings(obj jsonbody.Object) (servers.SettingsUpdate, error) {
	var f jsonbody.Fields
	f.Only("", obj, append([]string{"disk_overallocation_percent", "memory_overallocation_percent", "reserved_shared_cores", "memory_reserve_mib", "auto_allocation", "backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes", "sftp_read_only", "macvlan", "maintenance_mode",
		"tags", "crash_defaults", "default_network", nodesettings.UploadLimitField, nodesettings.SFTPUserSessionsField, nodesettings.SFTPPreAuthField, nodesettings.SFTPKeyOnlyField,
		nodesettings.TmpfsSizeField, nodesettings.TmpfsExecField, nodesettings.PidsField, nodesettings.DNSServersField,
		nodesettings.BridgeMTUField, nodesettings.ChownOnStartField, nodesettings.ConsoleLinesField, nodesettings.ConsoleBacklogField, nodesettings.BackupExportMaxBytesField, nodesettings.BackupArchiveDigestField,
		nodesettings.PullAllowlistField, nodesettings.PullPlainHTTPField, nodesettings.PullRedirectsField, infra.AdvertisedIPsField}, profileFields...)...)
	u := servers.SettingsUpdate{
		DiskOverallocationPercent:   optInt32(&f, obj, "disk_overallocation_percent", 0, infra.MaxOverallocationPercent),
		MemoryOverallocationPercent: optInt32(&f, obj, "memory_overallocation_percent", 0, infra.MaxOverallocationPercent),
		ReservedSharedCores:         optInt32(&f, obj, "reserved_shared_cores", 1, infra.MaxCores),
		MemoryReserveMiB:            optInt32(&f, obj, "memory_reserve_mib", infra.MinMemoryReserveMiB, infra.MaxMemoryReserveMiB),
	}
	if obj[nodesettings.UploadLimitField] != nil {
		u.UploadSFTP.UploadLimitMiB = optInt32(&f, obj, nodesettings.UploadLimitField, 0, nodesettings.MaxUploadLimitMiB)
	}
	if obj[nodesettings.SFTPUserSessionsField] != nil {
		u.UploadSFTP.SFTPUserSessions = optInt32(&f, obj, nodesettings.SFTPUserSessionsField, 1, nodesettings.MaxSFTPUserSessions)
	}
	if obj[nodesettings.SFTPPreAuthField] != nil {
		u.UploadSFTP.SFTPPreAuth = optInt32(&f, obj, nodesettings.SFTPPreAuthField, 1, nodesettings.MaxSFTPPreAuth)
	}
	if v := obj[nodesettings.SFTPKeyOnlyField]; v != nil {
		if b, ok := v.(bool); ok {
			u.UploadSFTP.SFTPKeyOnly = &b
		} else {
			f.Add("/"+nodesettings.SFTPKeyOnlyField, apierrors.ValidationFailed)
		}
	}
	u.Container = parseContainer(&f, obj)
	u.BackupExports = parseBackupExports(&f, obj)
	u.Pull = parsePull(&f, obj)
	u.Profile = parseProfile(&f, obj)
	u.Profile.AdvertisedIPs = parseAdvertisedIPs(&f, obj[infra.AdvertisedIPsField])
	for _, v := range []struct {
		name string
		dst  **int64
		max  int64
	}{{"backup_upload_limit_kib", &u.BackupUploadLimitKiB, 10000000}, {"backup_download_limit_kib", &u.BackupDownloadLimitKiB, 10000000}, {"backup_local_max_bytes", &u.BackupLocalMaxBytes, math.MaxInt64}} {
		if raw, ok := obj[v.name]; ok && raw != nil {
			if n, ok := f.Int("", obj, v.name, 0, v.max); ok {
				if v.name == "backup_local_max_bytes" && n != 0 && n < 1<<30 {
					f.Add("/"+v.name, apierrors.ValidationFailed)
				} else {
					*v.dst = &n
				}
			}
		}
	}
	// SPEC-0005 D8: optional; absent or null keeps the range.
	if v, present := obj["auto_allocation"]; present && v != nil {
		if a, ok := f.Object("", obj, "auto_allocation"); ok {
			const p = "/auto_allocation"
			f.Only(p, a, "enabled", "port_start", "port_end")
			en, ok := a["enabled"].(bool)
			if !ok {
				f.Add(p+"/enabled", apierrors.ValidationFailed)
			}
			lo, _ := f.Int(p, a, "port_start", infra.MinAllocationPort, infra.MaxAllocationPort)
			hi, _ := f.Int(p, a, "port_end", infra.MinAllocationPort, infra.MaxAllocationPort)
			u.AutoAllocation = &infra.AutoAllocation{Enabled: en, PortStart: int32(lo), PortEnd: int32(hi)} //nolint:gosec // range-checked
		}
	}
	// SPEC-0010 D46 (TASK-0093): optional; absent or null keeps it.
	if v, present := obj["sftp_read_only"]; present && v != nil {
		if b, ok := v.(bool); ok {
			u.SftpReadOnly = &b
		} else {
			f.Add("/sftp_read_only", apierrors.ValidationFailed)
		}
	}
	// SPEC-0014 D70 (TASK-0183): optional; absent or null keeps it.
	if v, present := obj["maintenance_mode"]; present && v != nil {
		if b, ok := v.(bool); ok {
			u.MaintenanceMode = &b
		} else {
			f.Add("/maintenance_mode", apierrors.ValidationFailed)
		}
	}
	if obj["crash_defaults"] != nil {
		u.CrashDefaults = parseCrashDefaults(&f, obj)
	}
	if obj["default_network"] != nil {
		u.DefaultNetwork = parseDefaultNetwork(&f, obj)
	}
	// SPEC-0013 D1, D28 (TASK-0123): absent keeps the pool.
	if _, present := obj["macvlan"]; present {
		u.Macvlan = parseMacvlanChange(&f, obj)
	}
	// SPEC-0014 D20 (TASK-0136): absent or null keeps the tags.
	if v, present := obj["tags"]; present && v != nil {
		u.Tags = parseTags(&f, v)
	}
	if u.DiskOverallocationPercent == nil && u.MemoryOverallocationPercent == nil && u.ReservedSharedCores == nil && u.MemoryReserveMiB == nil &&
		u.Macvlan == nil && obj["macvlan"] == nil && u.MaintenanceMode == nil && obj["maintenance_mode"] == nil && u.Tags == nil && obj["tags"] == nil &&
		u.CrashDefaults == nil && obj["crash_defaults"] == nil && u.DefaultNetwork == nil && obj["default_network"] == nil &&
		u.AutoAllocation == nil && u.SftpReadOnly == nil && obj["sftp_read_only"] == nil && u.BackupUploadLimitKiB == nil && u.BackupDownloadLimitKiB == nil && u.BackupLocalMaxBytes == nil && obj["disk_overallocation_percent"] == nil && obj["memory_overallocation_percent"] == nil &&
		obj["reserved_shared_cores"] == nil && obj["memory_reserve_mib"] == nil && obj["auto_allocation"] == nil &&
		u.UploadSFTP == (nodesettings.UploadSFTPUpdate{}) && u.Container == (nodesettings.ContainerUpdate{}) && u.BackupExports == (nodesettings.BackupExportsUpdate{}) && u.Pull == (nodesettings.PullUpdate{}) && u.Profile == (infra.NodeProfileUpdate{}) {
		f.Add("", apierrors.ValidationFailed)
	}
	return u, f.Err()
}

// UpdateNodeSettings implements PATCH /api/application/nodes/{node_id}
// (admin.nodes.manage).
func (h *Handlers) UpdateNodeSettings(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	upd, err := ParseNodeSettings(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if h.resources == nil {
		problem.Write(w, r, h.logger, problem.New(apierrors.Internal, "node settings are not wired"))
		return
	}
	if _, err := h.resources.UpdateNodeSettings(r.Context(), authz.SubjectFrom(r.Context()), nodeID, upd); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	node, err := h.svc.GetNode(r.Context(), nil, nodeID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out, err := h.node(r.Context(), node)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// parseCrashDefaults reads NodeSettingsUpdate.crash_defaults (SPEC-0017 D2);
// every member is required.
func parseCrashDefaults(f *jsonbody.Fields, obj jsonbody.Object) *infra.CrashPolicy {
	c, ok := f.Object("", obj, "crash_defaults")
	if !ok {
		return nil
	}
	const p = "/crash_defaults"
	f.Only(p, c, "enabled", "clean_exit_is_crash", "lock_seconds", "excerpt_lines")
	flag := func(name string) bool {
		b, ok := c[name].(bool)
		if !ok {
			f.Add(p+"/"+name, apierrors.ValidationFailed)
		}
		return b
	}
	lock, _ := f.Int(p, c, "lock_seconds", 0, servers.MaxCrashLockSeconds)
	lines, _ := f.Int(p, c, "excerpt_lines", 0, servers.MaxCrashExcerptLines)
	return &infra.CrashPolicy{Enabled: flag("enabled"), CleanExitIsCrash: flag("clean_exit_is_crash"),
		LockSeconds: int32(lock), ExcerptLines: int32(lines)} //nolint:gosec // range-checked
}

// parseDefaultNetwork reads NodeSettingsUpdate.default_network (SPEC-0017 D5):
// network_name belongs to the mode custom and to no other.
func parseDefaultNetwork(f *jsonbody.Fields, obj jsonbody.Object) *infra.DefaultNetwork {
	d, ok := f.Object("", obj, "default_network")
	if !ok {
		return nil
	}
	const p = "/default_network"
	f.Only(p, d, "mode", "network_name")
	mode, ok := f.String(p, d, "mode", true)
	if ok && !openapi.NetworkMode(mode).Valid() {
		f.Add(p+"/mode", apierrors.ValidationFailed)
		return nil
	}
	name, present := d["network_name"].(string)
	custom := mode == infra.NetworkCustom
	if custom != (d["network_name"] != nil) || custom && (!present || !infra.ValidCustomNetworkName(name)) {
		f.Add(p+"/network_name", apierrors.ValidationFailed)
	}
	return &infra.DefaultNetwork{Mode: mode, Name: name}
}

// parseTags reads NodeSettingsUpdate.tags: at most 16 distinct node tags
// (SPEC-0014 D20); the result is sorted and never nil for a valid list.
func parseTags(f *jsonbody.Fields, v any) *[]string {
	list, ok := v.([]any)
	if !ok {
		f.Add("/tags", apierrors.ValidationFailed)
		return nil
	}
	raw := make([]string, 0, len(list))
	for i, e := range list {
		t, ok := e.(string)
		if !ok {
			f.Add("/tags/"+strconv.Itoa(i), apierrors.ValidationFailed)
			return nil
		}
		raw = append(raw, t)
	}
	tags, bad := infra.NormalizeTags(raw, infra.MaxNodeTags)
	switch {
	case bad >= 0:
		f.Add("/tags/"+strconv.Itoa(bad), apierrors.ValidationFailed)
		return nil
	case bad == -1:
		f.Add("/tags", apierrors.ValidationFailed)
		return nil
	}
	return &tags
}

// parseAdvertisedIPs reads NodeSettingsUpdate.advertised_ips (TASK-0580);
// absent or null keeps the list. The address rules are checked on saving.
func parseAdvertisedIPs(f *jsonbody.Fields, v any) *[]string {
	if v == nil {
		return nil
	}
	list, ok := v.([]any)
	if !ok || len(list) > infra.MaxAdvertisedIPs {
		f.Add("/"+infra.AdvertisedIPsField, apierrors.ValidationFailed)
		return nil
	}
	ips := make([]string, 0, len(list))
	for i, e := range list {
		ip, ok := e.(string)
		if !ok {
			f.Add("/"+infra.AdvertisedIPsField+"/"+strconv.Itoa(i), apierrors.ValidationFailed)
			return nil
		}
		ips = append(ips, ip)
	}
	return &ips
}

// parseMacvlanChange reads a MacvlanPoolChange strictly (SPEC-0013 D1,
// D32(2)): {"pool": MacvlanPool | null}; a pool must be canonical IPv4.
func parseMacvlanChange(f *jsonbody.Fields, obj jsonbody.Object) *servers.MacvlanChange {
	c, ok := f.Object("", obj, "macvlan")
	if !ok {
		return nil
	}
	const p = "/macvlan"
	f.Only(p, c, "pool")
	raw, present := c["pool"]
	if !present {
		f.Add(p+"/pool", apierrors.ValidationFailed)
		return nil
	}
	if raw == nil {
		return &servers.MacvlanChange{}
	}
	po, ok := f.Object(p, c, "pool")
	if !ok {
		return nil
	}
	const pp = p + "/pool"
	f.Only(pp, po, "subnet", "gateway", "ip_range")
	subnet, ok1 := f.String(pp, po, "subnet", true)
	gateway, ok2 := f.String(pp, po, "gateway", true)
	ipRange, ok3 := f.String(pp, po, "ip_range", true)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	pool := infra.MacvlanPool{Subnet: subnet, Gateway: gateway, IPRange: ipRange}
	if bad := infra.InvalidMacvlanField(pool); bad != "" {
		f.Add(pp+"/"+bad, apierrors.ValidationFailed)
		return nil
	}
	return &servers.MacvlanChange{Pool: &pool}
}

// nodeCheck is one stored check as NodeCheck; the firewall check's
// manager and blocked ports only when it carries them (TASK-0240).
func nodeCheck(c infra.Check) openapi.NodeCheck {
	out := openapi.NodeCheck{Id: openapi.NodeCheckId(c.ID), Status: openapi.NodeCheckStatus(c.Status)}
	if c.FirewallManager != "" {
		m := openapi.NodeCheckFirewallManager(c.FirewallManager)
		out.FirewallManager = &m
	}
	if len(c.FirewallBlockedPorts) > 0 {
		ports := append([]int{}, c.FirewallBlockedPorts...)
		out.FirewallBlockedPorts = &ports
	}
	return out
}
