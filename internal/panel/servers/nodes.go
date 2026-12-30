package servers

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// Node resource views and node settings (SPEC-0004 § Behavior 18, D42, D46,
// D50, D51, D74). They live in the servers module because allocation and
// core holders are server data.

// CoreView is one NodeCpuCore.
type CoreView struct {
	Index       int
	LogicalCPUs []int
	ServerID    *string
	Desired     bool
	Running     bool
	Acked       bool
}

// Allocation is NodeAllocation (admission's view: max of desired, running
// and pending per server, D54).
type Allocation struct {
	DiskAllocatedBytes int64
	DiskAllowedBytes   *int64
	DiskUsedBytes      *int64
	MemoryAllocatedMiB int64
	MemoryAllowedMiB   *int64
	MemoryReserveMiB   int32
	MemoryTotalMiB     *int64
	// CPUAllocatedPercent is the sum of the CPU limits of the servers with
	// shared cores and a limit.
	CPUAllocatedPercent  int64
	UnlimitedDiskServers int
	OverAllowed          bool
}

// NodeView is everything of a node's resources the API shows.
type NodeView struct {
	Resources  infra.Resources
	Usage      *infra.Usage
	Cores      []CoreView // nil without a topology
	Allocation Allocation
	// SftpReadOnly is the desired NodeSettings.sftp_read_only and
	// SftpReadOnlyState its off|pending|applied state (SPEC-0010 D46).
	SftpReadOnly      bool
	SftpReadOnlyState string
	UploadSFTP        nodesettings.UploadSFTP
	// Container are the node's container defaults (TASK-0534).
	Container nodesettings.Container
	// BackupExports are the settings for backup exports (TASK-0637).
	BackupExports nodesettings.BackupExports
	// Pull is what remote pulls may reach (SPEC-0014 D78).
	Pull nodesettings.Pull
	// Macvlan is the node's macvlan pool, nil without one (SPEC-0013 D1).
	Macvlan *infra.MacvlanPool
	// MaintenanceMode is Node.maintenance_mode (SPEC-0014 D70).
	MaintenanceMode bool
	// CrashDefaults is NodeSettings.crash_defaults (SPEC-0017 D2).
	CrashDefaults CrashPolicy
	// DefaultNetwork is NodeSettings.default_network (SPEC-0017 D5).
	DefaultNetwork infra.DefaultNetwork
	// Consent is what the operator of the node allows (SPEC-0017 D3, D4, D6).
	Consent infra.NodeConsent
	// ReducedIsolation is Node.reduced_isolation (SPEC-0017 D3).
	ReducedIsolation bool
}

// NodeView reads the resource view of a node (admins only; the caller
// checked admin.nodes.manage).
func (s *Service) NodeView(ctx context.Context, nodeID string) (NodeView, error) {
	return s.nodeView(ctx, s.Pool, nodeID)
}

func (s *Service) nodeView(ctx context.Context, dbtx db.DBTX, nodeID string) (NodeView, error) {
	r, err := s.Infra.NodeResources(ctx, dbtx, nodeID)
	if err != nil {
		return NodeView{}, err
	}
	u, err := s.Infra.GetUsage(ctx, dbtx, nodeID)
	if err != nil {
		return NodeView{}, err
	}
	v := NodeView{Resources: r, Usage: u}
	if v.SftpReadOnly, v.SftpReadOnlyState, err = nodesettings.SftpReadOnlyState(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, err
	}
	if v.Container, err = nodesettings.ReadContainer(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, dbErr("node container defaults", err)
	}
	if v.BackupExports, err = nodesettings.ReadBackupExports(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, dbErr("node backup exports", err)
	}
	if v.Pull, err = nodesettings.ReadPull(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, dbErr("node pull settings", err)
	}
	if v.UploadSFTP, err = nodesettings.ReadUploadSFTP(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, err
	}
	if v.Macvlan, err = s.Infra.MacvlanPoolOf(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, err
	}
	if v.MaintenanceMode, err = nodemaint.NodeOn(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, err
	}
	if v.CrashDefaults, err = s.Infra.CrashDefaults(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, err
	}
	if v.DefaultNetwork, err = s.Infra.DefaultNetworkOf(ctx, dbtx, nodeID); err != nil {
		return NodeView{}, err
	}
	node, err := s.Infra.GetNode(ctx, dbtx, nodeID)
	if err != nil {
		return NodeView{}, err
	}
	if v.Consent, err = s.Infra.Consent(ctx, dbtx, node); err != nil {
		return NodeView{}, err
	}
	q := store.New(dbtx)
	if v.ReducedIsolation, err = q.NodeHasHostServer(ctx, nodeID); err != nil {
		return NodeView{}, dbErr("host servers of node", err)
	}
	if r.Cores != nil {
		rows, err := q.NodeCores(ctx, nodeID)
		if err != nil {
			return NodeView{}, dbErr("node cores", err)
		}
		held := map[int]store.NodeCoresRow{}
		for _, c := range rows {
			held[int(c.CoreIndex)] = c
		}
		v.Cores = make([]CoreView, 0, len(r.Cores))
		for _, c := range r.Cores {
			cv := CoreView{Index: c.Index, LogicalCPUs: c.LogicalCPUs}
			if h, ok := held[c.Index]; ok {
				id := h.ServerID
				cv.ServerID, cv.Desired, cv.Running, cv.Acked = &id, h.Desired, h.Running, h.ContentionAcknowledged
			}
			v.Cores = append(v.Cores, cv)
		}
	}
	claims, err := nodeClaims(ctx, dbtx, nodeID, "")
	if err != nil {
		return NodeView{}, err
	}
	a := Allocation{MemoryAllocatedMiB: sumMemory(claims), DiskAllocatedBytes: sumDisk(claims) << 20, MemoryReserveMiB: r.Settings.MemoryReserveMiB}
	for _, c := range claims {
		a.CPUAllocatedPercent += c.sharedCPU
		if c.unlimitedD {
			a.UnlimitedDiskServers++
		}
	}
	if allowed, ok := allowedMemoryMiB(r); ok {
		total := r.MemoryMiB()
		a.MemoryAllowedMiB, a.MemoryTotalMiB = &allowed, &total
		a.OverAllowed = a.MemoryAllocatedMiB > max(allowed, 0)
	}
	if allowed, ok := allowedDiskBytes(r, u); ok {
		used := max(u.DataCapacityBytes-u.DataFreeBytes, 0)
		allowed = max(allowed, 0)
		a.DiskAllowedBytes, a.DiskUsedBytes = &allowed, &used
		a.OverAllowed = a.OverAllowed || a.DiskAllocatedBytes > allowed
	}
	v.Allocation = a
	return v, nil
}

// SettingsUpdate is a NodeSettingsUpdate: nil keeps a value.
type SettingsUpdate struct {
	UploadSFTP                  nodesettings.UploadSFTPUpdate
	Container                   nodesettings.ContainerUpdate
	BackupExports               nodesettings.BackupExportsUpdate
	Pull                        nodesettings.PullUpdate
	BackupUploadLimitKiB        *int64
	BackupDownloadLimitKiB      *int64
	BackupLocalMaxBytes         *int64
	DiskOverallocationPercent   *int32
	MemoryOverallocationPercent *int32
	ReservedSharedCores         *int32
	MemoryReserveMiB            *int32
	// AutoAllocation is SPEC-0005 D8; nil keeps the range. Disabling never
	// touches assigned allocations.
	AutoAllocation *infra.AutoAllocation
	// SftpReadOnly is SPEC-0010 D46; nil keeps it. A change bumps
	// settings_revision and is pushed with ApplyNodeSettings.
	SftpReadOnly *bool
	// Macvlan is SPEC-0013 D1, D28, D32(3) (TASK-0123); nil keeps the pool.
	Macvlan *MacvlanChange
	// Tags is SPEC-0014 D20 (TASK-0136): nil keeps the tags, a list
	// (normalized: sorted, distinct, at most 16) replaces them.
	Tags *[]string
	// MaintenanceMode is SPEC-0014 D70 (TASK-0183); nil keeps it. It is
	// panel-only: no settings_revision, nothing is pushed to the node.
	MaintenanceMode *bool
	// Profile are the operator's panel-only fields (TASK-0536).
	Profile infra.NodeProfileUpdate
	// CrashDefaults is SPEC-0017 D2; nil keeps them. They are panel data: only
	// the servers that follow them get a new spec.
	CrashDefaults *CrashPolicy
	// DefaultNetwork is SPEC-0017 D5; nil keeps it. It is panel data: only a
	// new server reads it.
	DefaultNetwork *infra.DefaultNetwork
	// Daemon changes the daemon settings (SPEC-0017 D9) in the same
	// transaction, so that a refused request changes nothing; nil keeps them.
	// The rules of UpdateNodeDaemonSettings apply (TASK-0529).
	Daemon *nodesettings.DaemonUpdate
}

// tunableChanges returns the operator-tunable fields (SPEC-0014 D59) that upd
// changes from the node's current values r, without those of upd.Container and
// upd.UploadSFTP.
func tunableChanges(upd SettingsUpdate, r infra.Resources, macvlan *infra.MacvlanPool) []string {
	st := r.Settings
	diff := func(v *int32, cur int32) bool { return v != nil && *v != cur }
	diff64 := func(v *int64, cur int64) bool { return v != nil && *v != cur }
	changes := map[string]bool{
		"disk_overallocation_percent":   diff(upd.DiskOverallocationPercent, st.DiskOverallocationPercent),
		"memory_overallocation_percent": diff(upd.MemoryOverallocationPercent, st.MemoryOverallocationPercent),
		"reserved_shared_cores":         diff(upd.ReservedSharedCores, st.ReservedSharedCores),
		"memory_reserve_mib":            diff(upd.MemoryReserveMiB, st.MemoryReserveMiB),
		"backup_upload_limit_kib":       diff64(upd.BackupUploadLimitKiB, st.BackupUploadLimitKiB),
		"backup_download_limit_kib":     diff64(upd.BackupDownloadLimitKiB, st.BackupDownloadLimitKiB),
		"backup_local_max_bytes":        diff64(upd.BackupLocalMaxBytes, st.BackupLocalMaxBytes),
		"macvlan":                       upd.Macvlan != nil && !samePool(upd.Macvlan.Pool, macvlan),
	}
	var changed []string
	for _, f := range infra.LockedFields {
		if changes[f] {
			changed = append(changed, f)
		}
	}
	return changed
}

// onlyMaintenance reports whether upd changes nothing but panel-only
// fields: the maintenance mode (SPEC-0014 D70), the tags (D20), the
// operator's fields (TASK-0536), the crash defaults and the default network
// (SPEC-0017 D2, D5), so nothing is revalidated or pushed to the node. The
// daemon settings have their own checks and their own push.
func (upd SettingsUpdate) onlyMaintenance() bool {
	rest := upd
	rest.MaintenanceMode, rest.Tags, rest.Profile, rest.CrashDefaults, rest.DefaultNetwork, rest.Daemon = nil, nil, infra.NodeProfileUpdate{}, nil, nil, nil
	return upd != (SettingsUpdate{}) && rest == (SettingsUpdate{})
}

// UpdateNodeSettings changes a node's settings under its row lock
// (§ Behavior 18): the ranges depend on the node (D50); a raise of
// reserved_shared_cores that the current allocation violates is refused
// (D46); lowering capacity below the allocation is accepted and only
// refuses new admissions (over_allowed). Running servers are never touched.
func (s *Service) UpdateNodeSettings(ctx context.Context, subj authz.Subject, nodeID string, upd SettingsUpdate) (NodeView, error) {
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminNodesManage, nodeID); err != nil {
		return NodeView{}, err
	}
	var daemon daemonChange
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, nodeID); err != nil {
			return err
		}
		// Before any write: the change of this setting needs its own permission.
		networkChanged, err := s.checkDefaultNetwork(ctx, tx, subj, nodeID, upd.DefaultNetwork)
		if err != nil {
			return err
		}
		// An egg update takes its servers in ID order and no node row, so both
		// changes that reach servers lock them together (doc.go).
		if pids, crash := upd.Container.Pids != nil, upd.CrashDefaults != nil; pids || crash {
			if err := store.New(tx).LockServersOfNodeDefaults(ctx, store.LockServersOfNodeDefaultsParams{NodeID: nodeID, Pids: pids, Crash: crash}); err != nil {
				return dbErr("lock servers of node defaults", err)
			}
		}
		var moreChanged, pullChanged []string
		if upd.UploadSFTP != (nodesettings.UploadSFTPUpdate{}) || upd.Container != (nodesettings.ContainerUpdate{}) ||
			upd.BackupExports != (nodesettings.BackupExportsUpdate{}) || upd.Pull != (nodesettings.PullUpdate{}) {
			node, err := s.Infra.GetNode(ctx, tx, nodeID)
			if err != nil {
				return err
			}
			unsupported, _ := s.Infra.UnsupportedNodeSettings(node)
			moreChanged, err = nodesettings.SetUploadSFTPTx(ctx, tx, nodeID, upd.UploadSFTP, node.SupportsUploadSFTP(), unsupported)
			if err != nil {
				return err
			}
			container, err := nodesettings.SetContainerTx(ctx, tx, nodeID, upd.Container, nodesettings.ContainerSupport{
				Defaults: node.LastSeenAt != nil && node.KnowsContainerSettings(), BridgeMTU: node.SupportsBridgeMTU(), Unsupported: unsupported})
			if err != nil {
				return err
			}
			moreChanged = append(moreChanged, container...)
			unsupportedExports, err := s.unsupportedBackupExports(ctx, tx, node)
			if err != nil {
				return err
			}
			exports, err := nodesettings.SetBackupExportsTx(ctx, tx, nodeID, upd.BackupExports, node.KnowsBackupExports(), unsupportedExports)
			if err != nil {
				return err
			}
			moreChanged = append(moreChanged, exports...)
			pullChanged, err = nodesettings.SetPullTx(ctx, tx, nodeID, upd.Pull, node.SupportsPullSettings(), unsupported)
			if err != nil {
				return err
			}
			if slices.Contains(container, nodesettings.PidsField) {
				if err := store.New(tx).BumpGenerationOfInheritedPids(ctx, nodeID); err != nil {
					return dbErr("bump generation of inherited pids", err)
				}
			}
		}
		r, err := s.Infra.NodeResources(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		// SPEC-0014 D59 (TASK-0136), SPEC-0017 D9.2: a node keeps its local
		// values for the locked fields, all of them with --no-remote-settings
		// and single ones without it, so a change of one is refused and
		// nothing of the update is saved.
		if rt, err := s.Infra.NodeRuntimeOf(ctx, tx, nodeID); err != nil {
			return err
		} else if len(rt.LockedFields) > 0 {
			pool, err := s.Infra.MacvlanPoolOf(ctx, tx, nodeID)
			if err != nil {
				return err
			}
			if err := nodesettings.RefuseLocked(slices.Concat(tunableChanges(upd, r, pool), moreChanged, pullChanged), rt.LockedFields); err != nil {
				return err
			}
		}
		st := r.Settings
		if upd.BackupUploadLimitKiB != nil {
			st.BackupUploadLimitKiB = *upd.BackupUploadLimitKiB
		}
		if upd.BackupDownloadLimitKiB != nil {
			st.BackupDownloadLimitKiB = *upd.BackupDownloadLimitKiB
		}
		if upd.BackupLocalMaxBytes != nil {
			st.BackupLocalMaxBytes = *upd.BackupLocalMaxBytes
		}
		set := func(dst *int32, v *int32) {
			if v != nil {
				*dst = *v
			}
		}
		set(&st.DiskOverallocationPercent, upd.DiskOverallocationPercent)
		set(&st.MemoryOverallocationPercent, upd.MemoryOverallocationPercent)
		set(&st.ReservedSharedCores, upd.ReservedSharedCores)
		set(&st.MemoryReserveMiB, upd.MemoryReserveMiB)
		// A maintenance-only change (SPEC-0014 D70) neither revalidates nor
		// rewrites the unchanged settings.
		if err := infra.ValidateSettings(st, r); err != nil && !upd.onlyMaintenance() {
			return err
		}
		if st.ReservedSharedCores > r.Settings.ReservedSharedCores {
			claims, err := nodeClaims(ctx, tx, nodeID, "")
			if err != nil {
				return err
			}
			rows, err := lockCores(ctx, tx, nodeID)
			if err != nil {
				return err
			}
			next := r
			next.Settings = st
			if err := checkSharedPool(next, claims, rows); err != nil {
				return err
			}
		}
		if !upd.onlyMaintenance() {
			if err := s.Infra.SetSettings(ctx, tx, nodeID, st); err != nil {
				return err
			}
		}
		autoChanged := false
		if a := upd.AutoAllocation; a != nil {
			if err := infra.ValidateAutoAllocation(*a); err != nil {
				return err
			}
			if err := s.Infra.SetAutoAllocation(ctx, tx, nodeID, *a); err != nil {
				return err
			}
			autoChanged = r.AutoAllocation == nil || *r.AutoAllocation != *a
		}
		// SPEC-0010 D46 (TASK-0093): after the other writes, so the
		// revision it remembers is the one the snapshot carries.
		sftpChanged := false
		if upd.SftpReadOnly != nil {
			if sftpChanged, err = nodesettings.SetSftpReadOnlyTx(ctx, tx, nodeID, *upd.SftpReadOnly); err != nil {
				return err
			}
		}
		// SPEC-0013 D28, D32(3) (TASK-0123): under the node row lock;
		// a change bumps settings_revision in this transaction.
		macvlanChanged := false
		if upd.Macvlan != nil {
			if macvlanChanged, err = s.applyMacvlanChange(ctx, tx, nodeID, *upd.Macvlan); err != nil {
				return err
			}
		}
		// SPEC-0014 D20 (TASK-0136): tags are panel-only (no NodeLink field).
		tagsChanged := false
		if upd.Tags != nil {
			if tagsChanged, err = s.Infra.SetNodeTags(ctx, tx, nodeID, *upd.Tags); err != nil {
				return err
			}
		}
		// SPEC-0014 D70 (TASK-0183): under the node row lock; read by every
		// refused operation from the database, so it applies to the next
		// request.
		maintenanceChanged := false
		if upd.MaintenanceMode != nil {
			if maintenanceChanged, err = nodemaint.Set(ctx, tx, nodeID, *upd.MaintenanceMode); err != nil {
				return err
			}
		}
		if upd.Profile != (infra.NodeProfileUpdate{}) {
			profile, err := s.Infra.SetNodeProfileTx(ctx, tx, nodeID, upd.Profile)
			if err != nil {
				return err
			}
			moreChanged = append(moreChanged, profile...)
		}
		if upd.CrashDefaults != nil {
			crash, err := s.setCrashDefaults(ctx, tx, nodeID, *upd.CrashDefaults)
			if err != nil {
				return err
			}
			moreChanged = append(moreChanged, crash...)
		}
		// After the macvlan pool, which the same request can set.
		if networkChanged {
			if err := s.setDefaultNetwork(ctx, tx, nodeID, *upd.DefaultNetwork); err != nil {
				return err
			}
			moreChanged = append(moreChanged, "default_network")
		}
		// SPEC-0008 D5 (emitted_by panel/infra: the node's settings are
		// served here under the node lock): the changed setting names.
		old := r.Settings
		changed := activity.Changed(
			activity.Field("disk_overallocation_percent", st.DiskOverallocationPercent != old.DiskOverallocationPercent),
			activity.Field("memory_overallocation_percent", st.MemoryOverallocationPercent != old.MemoryOverallocationPercent),
			activity.Field("reserved_shared_cores", st.ReservedSharedCores != old.ReservedSharedCores),
			activity.Field("memory_reserve_mib", st.MemoryReserveMiB != old.MemoryReserveMiB),
			activity.Field("backup_upload_limit_kib", st.BackupUploadLimitKiB != old.BackupUploadLimitKiB),
			activity.Field("backup_download_limit_kib", st.BackupDownloadLimitKiB != old.BackupDownloadLimitKiB),
			activity.Field("backup_local_max_bytes", st.BackupLocalMaxBytes != old.BackupLocalMaxBytes),
			activity.Field("auto_allocation", autoChanged),
			activity.Field("sftp_read_only", sftpChanged),
			activity.Field("macvlan", macvlanChanged),
			activity.Field("tags", tagsChanged),
			activity.Field("maintenance_mode", maintenanceChanged))
		// The contract lists at most 20 names (contracts/activity.yaml). The
		// pull settings come first: they open the node's network to its servers
		// (S-15), so a request with many changes must not hide one of them.
		changed = slices.Concat(pullChanged, changed, moreChanged)
		changed = changed[:min(len(changed), 20)]
		if len(changed) > 0 {
			p, err := activity.Properties(genactivity.AdminNodeUpdateProperties{Changed: changed})
			if err != nil {
				return err
			}
			if err := s.recordAdmin(ctx, tx, subj, "", genactivity.AdminNodeUpdate, p, subject("node", nodeID)); err != nil {
				return err
			}
		}
		if upd.Daemon != nil {
			if daemon, err = s.changeDaemonSettings(ctx, tx, subj, nodeID, *upd.Daemon); err != nil {
				return err
			}
		}
		if fn := s.beforeCommit.Load(); fn != nil && *fn != nil {
			return (*fn)(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return NodeView{}, err
	}
	if daemon.moved {
		s.Infra.NodeAddressChanged()
	}
	if s.PushNodeSettings != nil && (!upd.onlyMaintenance() || len(daemon.fields) > 0) {
		s.PushNodeSettings(ctx, nodeID)
	}
	return s.NodeView(ctx, nodeID)
}

// checkDefaultNetwork reports whether next changes the default network of the
// node, and refuses the change to host or custom, or of the network of custom,
// without admin.servers.allocations (S-01). The caller holds the node row.
func (s *Service) checkDefaultNetwork(ctx context.Context, tx pgx.Tx, subj authz.Subject, nodeID string, next *infra.DefaultNetwork) (bool, error) {
	if next == nil {
		return false, nil
	}
	cur, err := s.Infra.DefaultNetworkOf(ctx, tx, nodeID)
	if err != nil || cur == *next {
		return false, err
	}
	return true, s.checkNetworkPermission(ctx, tx, subj, nodeID, next.Mode)
}

// setDefaultNetwork stores the default network that checkDefaultNetwork passed,
// if a server of the node can run in it.
func (s *Service) setDefaultNetwork(ctx context.Context, tx pgx.Tx, nodeID string, next infra.DefaultNetwork) error {
	node, err := s.Infra.GetNode(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	if _, err := s.resolveNetwork(ctx, tx, node, next.Mode, next.Name); err != nil {
		return err
	}
	return s.Infra.SetDefaultNetwork(ctx, tx, nodeID, next)
}

// setCrashDefaults stores the crash defaults of the node and requests the spec
// sync of every server that follows a changed one. It returns the changed
// setting names; the caller holds the node row.
func (s *Service) setCrashDefaults(ctx context.Context, tx pgx.Tx, nodeID string, next CrashPolicy) ([]string, error) {
	cur, err := s.Infra.CrashDefaults(ctx, tx, nodeID)
	if err != nil || cur == next {
		return nil, err
	}
	node, err := s.Infra.GetNode(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	if !node.SupportsLifecycleSettings() &&
		(next.LockSeconds != cur.LockSeconds && next.LockSeconds != infra.DefaultCrashLockSeconds ||
			next.ExcerptLines != cur.ExcerptLines && next.ExcerptLines != infra.DefaultCrashExcerptLines) {
		return nil, errLifecycleOutdated()
	}
	if err := s.Infra.SetCrashDefaults(ctx, tx, nodeID, next); err != nil {
		return nil, err
	}
	return []string{"crash_defaults"}, crashDefaultsChanged(ctx, tx, nodeID, cur, next)
}
