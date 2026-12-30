// Package platform wires the daemon process without stopping tenant containers
// when the daemon exits or updates.
package platform

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/archive/helper"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/legacyvolume"
	"github.com/halvo/halvo/internal/daemon/link"
	"github.com/halvo/halvo/internal/daemon/migrate"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/hostnet"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/roots"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/sftp"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/transfer"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/tokens"
	"golang.org/x/sys/unix"
)

// newBackups opens the backup service; tests replace it, because it needs the
// pinned restic.
var newBackups = backup.New

func enrollmentOf(s enroll.State) store.Enrollment {
	return store.Enrollment{Epoch: s.Epoch, Key: s.NodePublicKey}
}

// openStore opens the store for the daemon. Commands beside it use
// store.OpenBeside.
func openStore(ctx context.Context, stateDir string, s enroll.State) (*store.Store, error) {
	return store.OpenEnrolled(ctx, stateDir, enrollmentOf(s), slog.Default())
}

// archiveGroups are the cgroups of the archive helpers. Tests replace them: a
// daemon ends at its start what is left there, and as root that would be the
// helpers of a daemon that runs on the same machine.
var archiveGroups backup.ArchiveGroups

func Run(ctx context.Context, c config.Config) error {
	// SPEC-0017 D14: the image refuses the wrong container before anything is
	// read or changed. It never goes on like the service of a host.
	dockerPID, err := dockerProcess(ctx, c)
	if err != nil {
		return err
	}
	// SPEC-0017 D13: from here on c has the real paths of the daemon's
	// directories; no symlink of the settings is followed again.
	c, dataDirs, err := ResolveDirs(c)
	if err != nil {
		return err
	}
	defer dataDirs.Close()
	for _, l := range dataDirs.Links {
		slog.Info("directory behind a symlink", "setting", l.Flag, "configured", l.Configured, "resolved", l.Resolved)
	}
	if dataDirs.Overlap != "" {
		slog.Warn("the directories overlap where servers write", "detail", dataDirs.Overlap)
	}
	// SPEC-0014 D9: unsafe directories fail the start before anything is
	// read from or written to them.
	if err := requireDirs(c, dataDirs); err != nil {
		return err
	}
	// TASK-0581: the log tail of the diagnostics bundle.
	tail := &logTail{}
	defer tail.followLog()()
	state, key, err := enroll.Load(c.StateDir)
	if err != nil {
		return err
	}
	policy, err := runtime.NewPolicy(c.Images, c.ImagePrefixes)
	if err != nil {
		return err
	}
	// Before the first write in the state directory: with the store this halvod
	// has the directory for itself, and a second one ends here.
	db, err := openStore(ctx, c.StateDir, state)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	rp, err := setupRuntimePlatform(c, slog.Default())
	if err != nil {
		return err
	}
	// SPEC-0017 D9: the values the panel may change come from remote, not
	// from c.
	remote := newRemoteSettings(c, contractVersion, state.NodeID, enrollmentOf(state), slog.Default())
	rootless, err := newRootless(c, true)
	if err != nil {
		return err
	}
	rt, err := docker.New(ctx, docker.Config{Host: c.DockerHost, Rootless: rootless.adapter(), UID: c.UID, GID: c.GID, Policy: policy, LogMaxSize: c.LogMaxSize, LogMaxFile: c.LogMaxFile, Values: remote.containerValues, Identity: rp.accounts, NodeSettings: db.NodeSettings})
	if err != nil {
		return err
	}
	defer func() { _ = rt.Close() }()
	if c.ImageMode {
		if err = refuseRootless(ctx, rt); err != nil {
			return fmt.Errorf("halvod: %w", err)
		}
	}
	// T-C13: before anything touches a container or a network of this Docker.
	if err = rootless.require(ctx, rt); err != nil {
		return fmt.Errorf("%w; %s", err, dockerModeFix(err))
	}
	rt.Sweep(ctx)
	cgroups := containerCgroups{own: rt.OwnRunning, seal: rt.SealRunning, again: rt.SealLeft()}
	cgroups.start(ctx)
	client, err := link.New(state, key, c.Dev, db)
	if err != nil {
		return err
	}
	defer client.Close()
	probe, probePath, err := DiskProbe(rt.RootDir, c.DockerRootDir)
	if err != nil {
		return err
	}
	if c.DockerRootDir != "" {
		slog.Warn("development override: disk admission probes a host path instead of the Docker root", "docker_root_dir", rt.RootDir, "probe_path", probePath)
	}
	_ = probe // the ledger samples statfs of the probe path itself (S1)
	// One shared ledger for every host-filesystem reservation of the daemon
	// (SPEC-0003 D5, S1): container headroom, volume images, installer
	// scratch and every server root.
	ledger := fs.NewLedger()
	admission := runtime.NewLedgerAdmission(&sync.Mutex{}, ledger, probePath, c.DiskReserve, runtime.ContainerHeadroom(remote.config().LogBytes))
	logger := slog.Default()
	if err = RequireDocker(rt.ServerVersion); err != nil {
		return err
	}
	// --volume-dir is deprecated and only read by the migration (D47); it is
	// never created. SPEC-0012 D53: an existing directory keeps its mode.
	if err = ensureDirs(c.ServersDir, c.InstallLogDir); err != nil {
		return err
	}
	if err = requireImageDirs(c, dockerPID); err != nil {
		return err
	}
	mapping, err := rootless.mapping(ctx, rt, c)
	if err != nil {
		return fmt.Errorf("halvod: %w; with Docker userns-remap the remap user needs exactly one range in /etc/subuid and /etc/subgid", err)
	}
	owner, err := mapping.HostIDs(idmap.IDs{UID: int(c.UID), GID: int(c.GID)})
	if err != nil {
		return fmt.Errorf("halvod: --container-uid/--container-gid are outside the userns-remap range: %w", err)
	}
	_ = CheckHost(ctx, logger)
	// SPEC-0011: admin mounts (D16, D31–D34, D38).
	mountStager, err := newMounts(ctx, c, dockerPID, rt, rt.RootDir, mapping, logger)
	if err != nil {
		return err
	}
	disks := newDiskAdmissions(admission, probePath, c.DiskReserve)
	disks.ledger = ledger
	stateAdmission := disks.For(c.StateDir)
	logAdmission := disks.For(c.InstallLogDir)
	// SPEC-0004 § 1.1: quota.Detect, read-only legacy detection and the
	// (dev, 0) provider before any commitment is restored or root opened.
	storage, err := setupStorage(ctx, c, dockerPID, db, ledger, owner, mapping.Remapped, logger)
	if err != nil {
		return err
	}
	defer func() { _ = storage.quota.Close() }()
	dirs := storage.dirs
	layouts := layoutManager(dirs, db, owner, logger, containersOf(rt))
	var volumeOps server.Volumes = layouts
	// § Setup order: restore every ledger commitment of open commands before
	// any root opens or any write happens; container headroom is restored by
	// the manager's Recount before it resumes a command.
	open, err := db.Commands(ctx, time.Time{}, 100000)
	if err != nil {
		return err
	}
	for _, commitment := range server.Commitments(open) {
		switch commitment.Disk {
		case "state":
			stateAdmission.Restore(commitment.Key, commitment.Bytes)
		case "log":
			logAdmission.Restore(commitment.Key, commitment.Bytes)
		}
	}
	// SPEC-0002 D69: the installers that outlived the last daemon keep the
	// reservation of their layers, too.
	images := &imageStorage{docker: rt, dataRoot: probePath, host: localHost(), logger: logger}
	scratch, err := newInstallerScratch(ctx, c, rt, mapping.Remapped, images, logger)
	if err != nil {
		return err
	}
	installers := scratch.budget(disks)
	if err = installers.Restore(ctx, rt); err != nil {
		return err
	}
	public, err := safehttp.NewPublic(safehttp.PublicConfig{MaxRedirects: 3})
	if err != nil {
		return err
	}
	defer public.CloseIdleConnections()
	// SPEC-0014 D53: the node's registry credentials, for checks and pulls.
	puller := newPuller(c, policy.Images, rt, image.Registry{Client: public.Unary(), Platform: image.HostPlatform(), Auth: c.RegistryAuth}, images, disks, logger)
	panelHost, panelPort, err := panelEndpoint(state.Panel)
	if err != nil {
		return err
	}
	bridge := guardConfig(c.BridgeIPv4, c.BridgeIPv6, panelPort)
	guard := rootless.guard(rt, bridge, c.StateDir, logger)
	guard.Resolve = resolvePanel(panelHost)
	guard.RequireSettings = true
	guard.OnApplied = func(state string) error { return persistFirewallState(c.StateDir, state) }
	guard.OnAccessStatus = func(err error) {
		code := ""
		if err != nil {
			code = runtime.Code(err)
		}
		_ = persistStateFile(c.StateDir, "container-access.status", code)
	}
	guard.OnResolved = func(addrs []netip.Addr) { writePanelAddrs(c.StateDir, addrs) }
	if known := readPanelAddrs(c.StateDir); len(known) > 0 {
		guard.Config.PanelAddrs, guard.PanelKnown = known, true
	}
	// TASK-0710: from here on the guard has the subnets, not c.
	guard.OnBridge = func(s network.BridgeStatus) {
		_ = persistBridgeStatus(c.StateDir, s, guard.SubnetState())
		remote.report()
	}
	if err = loadSubnets(ctx, c, db, guard); err != nil {
		return err
	}
	storedSettings, err := db.NodeSettings(ctx)
	if err != nil {
		return err
	}
	if runtime.ValidContainerDefaults(storedSettings) {
		guard.SetBridgeMTU(storedSettings.GetBridgeMtu())
	}
	// Stored grants stay inactive until a fresh authenticated snapshot arrives.
	// SPEC-0005 D48: the egress set is derived from the running containers
	// before the table is checked and applied.
	deriveEgress(ctx, db, rt, guard, logger)
	_, quarantined, err := guard.Start(ctx, readFirewallState(c.StateDir))
	if err != nil {
		logger.Error("halvo bridge or firewall not verified; containers with network are refused until a check succeeds", "error", err.Error())
	}
	// SPEC-0004 § 4: the migration job restores its journaled copy
	// reservations before anything opens a root (D58, D75).
	legacyHost := legacyvolume.LinuxHost()
	legacyHost.Logger = logger
	job := &migrate.Job{DB: db, Dirs: dirs, Host: legacyHost, Ledger: ledger, VolumeDir: c.VolumeDir, ServersDir: c.ServersDir, StateDir: c.StateDir, Owner: owner, Reserve: int64(c.DiskReserve), Logger: logger} //nolint:gosec // config bounds the reserve
	if err = job.Restore(ctx); err != nil {
		return err
	}
	// SPEC-0004: host facts, the placement lock and the cgroup seam.
	root := hostRoot(c.ImageMode, dockerPID)
	facts, err := rootless.facts(ctx, gatherHost(root, rt.RootDir, c.ServersDir))
	if err != nil {
		return fmt.Errorf("halvod: %w", err)
	}
	remote.attach(facts, db, guard, admission)
	dirs.SetScan(scanner(dirs, owner, ledger))
	placement := &server.Placement{Topology: func() []resources.Core { return facts.Cores }, Runtime: rt, Tasks: rt, Updater: rt}
	// SPEC-0014 D23, D49: the start-time IO weight probe of the data device.
	ioWeight := rootless.ioWeight(probeIOWeight(c.ServersDir), facts)
	if ioWeight.Supported {
		logger.Info("IO weight supported", "mode", ioWeight.Mode, "device", ioWeight.Device)
	} else {
		logger.Warn("IO weight not supported on this node; io_weight is ignored", "detail", ioWeight.Detail)
	}
	resourceOptions := server.ResourceOptions{IOWeight: func() bool { return ioWeight.Supported }, Placement: placement, Cgroups: resources.HostCgroups{}, Burst: remote.cpuBurst, RepairPending: dirs.RepairPending, Update: updateStorage{dirs: dirs, db: db, retry: job.Wake}, Started: func(id string) { go job.Started(ctx, id) },
		Disk: func(id string) (int64, daemonv1.DiskQuotaMode, daemonv1.MigrationPhase) {
			phase := daemonv1.MigrationPhase_MIGRATION_PHASE_UNSPECIFIED
			if m, err := db.Migration(ctx, id); err == nil && m != nil {
				phase = migrationPhases[m.Phase]
			}
			return dirs.Applied(id), quotaModeProto(storage.quota.Mode()), phase
		}}
	ports := server.PortOptions{BridgeIPv6: c.BridgeIPv6.IsValid(), Egress: rootless.egress(egressRecorder{guard: guard}),
		OwnPorts: remote.ownPorts}
	if err = ensureDir(c.BackupsDir); err != nil {
		return err
	}
	backupQuota, _, err := quota.Detect(ctx, quota.Config{ServersDir: c.BackupsDir, FirstID: 2000000, LastID: 2999999, Owner: idmap.IDs{}, Store: backup.ProjectStore{DB: db}, BackupRepositories: true})
	if err != nil {
		return err
	}
	defer func() { _ = backupQuota.Close() }()
	backupOptions := backup.Options{Store: db, BackupsDir: c.BackupsDir, ResticPath: c.ResticPath, Reserve: int64(c.DiskReserve), Ledger: ledger, Quota: backupQuota, Owner: fs.Owner{UID: owner.UID, GID: owner.GID}} //nolint:gosec // config bounds the reserve
	if c.NoRemoteSettings {
		// SPEC-0014 D59: the locked backup limits replace the commands'.
		backupOptions.LockedLimits = lockedBackupLimits(db)
	}
	backups, err := newBackups(ctx, backupOptions)
	if err != nil {
		return err
	}
	defer backups.Close()
	restoreReserve := c.DiskReserve
	if restoreReserve > 1<<63-1 {
		return errors.New("daemon: disk reserve exceeds restore accounting range")
	}
	backups.ConfigureRestore(backup.RestoreOptions{Lock: admission.Lock(), OpenRoot: eggRoots(layouts, dirs, owner, ledger, db.Manifest(), int64(restoreReserve)), AccountPath: func(string) string { return c.ServersDir }, Identity: dirs.Identity, TrackLimit: dirs.Track, SetLimit: func(ctx context.Context, id string, limit int64) error {
		if !dirs.Hard() {
			return nil
		}
		return storage.quota.SetLimit(ctx, id, limit)
	}})
	// SPEC-0011: the transfer service; its journal is recovered before the
	// manager resumes transfer commands (D10, D24, D35(5)).
	transfers, err := transfer.New(transfer.Options{Store: db, Logger: logger, Peer: pinnedPeer,
		Storage:      transferStorage{dirs: dirs, open: eggRoots(layouts, dirs, owner, ledger, db.Manifest(), int64(restoreReserve)), data: storage.quota, ledger: ledger, serversDir: c.ServersDir, reserve: int64(restoreReserve)},
		Repositories: transferRepositories{backups: backups, manifest: db.Manifest()}})
	if err != nil {
		return err
	}
	defer transfers.Close()
	if err = transfers.Recover(ctx, transferLimits(ctx, db)); err != nil {
		return err
	}
	// SPEC-0008 D9: node activity is buffered in the store and delivered
	// on the Connect stream; SFTP operations are aggregated per minute.
	recorder := &activity.Recorder{Sink: db, Logger: logger}
	// SPEC-0013: the macvlan mode. The stored pool is installed and every
	// persisted sandbox checked before the server manager resumes (D7,
	// D28); Hello and ApplyNodeSettings update the pool later.
	macvlans, err := newMacvlan(ctx, c, rt, guard, db, logger)
	if err != nil {
		return err
	}
	// SPEC-0017 D3, D4: the networks of the operator, and the network of the
	// host. Both only with their local flags.
	if err = macvlans.OfferCustom(ctx, c.CustomNetworks); err != nil {
		logger.Error("sandboxes that a killed daemon left behind are not removed", "error", err.Error())
	}
	hostNetwork, err := newHostNetwork(ctx, c, rt, guard, db, owner, remote.ownPorts, logger)
	if err != nil {
		return err
	}
	storedOrigins, err := db.NodeSettings(ctx)
	if err != nil {
		return err
	}
	origins, err := api.NewOriginSet(state.PanelOrigin, storedOrigins.GetPanelOrigins())
	if err != nil {
		return err
	}
	// TASK-0560: the stored console limits hold for reattached servers until
	// the first snapshot of the panel.
	consoleLimits := &console.Limits{}
	consoleLimits.Set(storedSettings.GetConsoleLinesPerSecond(), storedSettings.GetConsoleBacklogLines())
	settingsController := &nodeSettingsController{console: consoleLimits, origins: origins, db: db, guard: guard, ownPorts: remote.ownPorts, remote: remote, macvlan: macvlans, locked: c.NoRemoteSettings, stateDir: c.StateDir, logger: logger}
	applySettings := settingsController.Snapshot
	client.HelloSettings = settingsController.Hello
	client.Settings = func(ctx context.Context, s *daemonv1.NodeSettings) {
		if err := applySettings(ctx, s); err != nil {
			logger.Warn("node settings refused", "error_code", runtime.Code(err))
		}
	}
	// SPEC-0012 D15–D17: the daemon self-update settles its journaled run
	// before the first Hello and samples it while the updater swaps.
	updates := newUpdates(c, db, logger)
	var updateBackend server.Updates
	if updates != nil {
		defer updates.Close()
		updateBackend = updates
		updates.Poll(ctx)
	}
	// SPEC-0017 D13: everything that opens a directory at the start has done
	// so by its path.
	if err = dataDirs.Unchanged(); err != nil {
		return err
	}
	// SPEC-0014 D36: one denylist source per server for the daemon's
	// lifetime, set from every spec the manager adopts and handed to every
	// root the registry opens.
	denylists := roots.NewDenylists(logger)
	// SPEC-0014 D60: the live install output for the install stream.
	installStream := &install.Stream{}
	manager, err := server.New(ctx, server.Options{ConsoleLimits: consoleLimits, Denylist: denylists.Set, TakeNextDenylist: denylists.TakeNext, Updates: updateBackend, Backups: backups, Store: db, Runtime: rt, Policy: policy, Admission: admission, GetSpec: client.GetSpec, ApplyNodeSettings: applySettings, NodeSettings: settingsController.Outcome, ValidNodeSettings: settingsController.ValidSnapshot, Resources: resourceOptions, Ports: ports, Mounts: mountStager, DeferDelete: true, Activity: recorder, Transfers: transfers, Macvlan: macvlans, HostNetwork: hostNetwork, Egg: server.EggOptions{
		Volumes: volumeOps, Images: puller, Network: guard, Tasks: rt, Roots: eggRoots(layouts, dirs, owner, ledger, db.Manifest(), int64(c.DiskReserve)), Gate: func(id string, quota int64) *fs.RepairGate { return dirs.Identity(id, quota).Gate }, StateDir: c.StateDir, InstallLogDir: c.InstallLogDir, InstallStream: installStream,
		ContainerIDs: idmap.IDs{UID: int(c.UID), GID: int(c.GID)}, Installer: remote.installer, Scratch: installers, StateDisk: stateAdmission, LogDisk: logAdmission,
		Storage: dirs, Facts: func() resources.Facts { return resources.Facts{THPMadvise: facts.THP == resources.THPMadvise} },
	}})
	if err != nil {
		return err
	}
	guard.Quarantine = manager
	macvlans.SetQuarantine(manager.QuarantineNetwork)
	hostNetwork.SetQuarantine(manager.QuarantineHostNetwork)
	// A server in the host network can hold a port that the daemon needs.
	holders := portHolders{find: hostnet.Holders, stop: manager.StopForPort, logger: logger}
	remote.data.listen, remote.sftp.listen = holders.listen, holders.listen
	certificateHolders := holders
	certificateHolders.allocated = func(ctx context.Context) ([]netip.AddrPort, error) { return server.Allocations(ctx, db) }
	if quarantined {
		manager.Quarantine(ctx)
	}
	client.UsernsRemap = mapping.Remapped
	// SPEC-0014 D2, D37, D59: the node's and the servers' runtime state,
	// from NodeLink v1.10 on.
	nodeState := newNodeRuntime(c, ioWeight, manager.Orphans, logger)
	// SPEC-0012 D54 (S-14, ADR-0030): the runtime advisory check, warn only.
	advisories := newAdvisoryChecker(c, rt, facts.Kernel, recorder, logger)
	nodeState.advisories = advisories
	nodeState.hostNetwork, nodeState.customNetworks = hostNetwork.Available, macvlans.CustomNetworks
	host := newHostCollector(c, probePath, rt.SwapAccountingSupported(), nodeState.signal, logger)
	if c.ImageMode {
		host.fromContainer(dockerPID)
	}
	remote.report, remote.hello = nodeState.signal, client.Reconnect
	if speaksRuntimeReports(contractVersion) {
		client.NodeRuntime, client.NodeRuntimeChanged = withBridgeMTU(guard.Bridge, remote.nodeRuntime(db.NodeSettings, host.nodeRuntime(nodeState.report))), nodeState.changed
		client.ServerRuntime, client.ServerRuntimeChanged = manager.ServerRuntime, manager.ServerRuntimeChanged()
	}
	// SPEC-0004: node checks (the doctor's code), the node settings of Hello
	// and GetServer (D48), AppliedResources and MigrationStatus in Hello
	// (D74) and the resource report (D15).
	client.System = func() *daemonv1.SystemInfo {
		limit, imageDirs := scratch.current(ctx)
		checks := runChecks(ctx, facts, root, images.dataRoot, imageDirs, storage, db)
		if speaksRuntimeReports(contractVersion) {
			checks = append(checks, advisories.Result(ctx).Check())
		}
		// TASK-0240 (audit J-10): the doctor's read-only firewall check.
		checks = append(checks, linkFirewallChecks(ctx, contractVersion, remote.config().Config, hostFirewall)...)
		s := systemInfo(facts, modeName(storage.quota.Mode()), checks, rt.ServerVersion, legacyCount(ctx, db))
		// SPEC-0005 D3, D40.
		s.BridgeIpv6 = c.BridgeIPv6.IsValid()
		s.InstallerScratch = reportedScratch(contractVersion, limit)
		s.Deployment = reportedDeployment(contractVersion, c.ImageMode)
		rootless.system(contractVersion, s)
		return s
	}
	monitor := manager.NewMonitor()
	// SPEC-0014 D57: the disk figures of the console stats.
	monitor.Disk = diskFields(dirs)
	client.HelloExtra = func(ctx context.Context, r *daemonv1.HelloRequest) error {
		r.AppliedResources = manager.Applied(ctx)
		r.Migrations = migrationStatus(ctx, db)
		remote.announce(r) // the ports (SPEC-0005 D3, D40)
		// Resumable backup downloads are v1.13 (SPEC-0006 D124). A v1.11
		// panel ignores the field and warns about it, so the bump of
		// enroll.ContractVersion turns it on.
		r.SupportsBackupExports = backup.SupportsExports(contractVersion)
		return nil
	}
	client.Report = func(ctx context.Context) *daemonv1.ResourceReport {
		return monitor.Report(ctx, diskFields(dirs), host.nodeResources(nodeResources(dirs, db)))
	}
	defer manager.Close()
	// SPEC-0016 D27 (TASK-0615): the state of link tokens.
	client.Backend = link.WithLinkTokens(manager, &link.LinkTokens{Store: db, NodeID: state.NodeID, Logger: logger})
	verifier, err := tokens.NewDataPathVerifier(state.NodeID, state.SigningKeys, nil)
	if err != nil {
		return err
	}
	// Revocations (SPEC-0003 § 6): the durable watermark is loaded, and
	// RevokeSessions commands accepted before a crash are applied, before
	// any data-path work; the state is fresh only after the first Hello.
	authority, err := revocation.New(ctx, db, logger)
	if err != nil {
		return err
	}
	defer authority.Close()
	authority.Reconnect = client.Reconnect
	revoker := &revocation.Submitter{Authority: authority, Journal: db}
	if err = revoker.Resume(ctx); err != nil {
		return err
	}
	client.Revocations = authority
	job.Server = server.MigrationServer{M: manager}
	registry := roots.New(roots.Config{Denylists: denylists, Servers: manager, Storage: dirs, Layout: layouts, GetSpec: client.GetSpec, Options: fs.Options{Owner: fs.Owner{UID: owner.UID, GID: owner.GID}}, Ledger: ledger, Manifest: db.Manifest(), Logger: logger, HostReserve: int64(c.DiskReserve),
		CloseSessions: authority.CloseServer, WriteFenced: func(ctx context.Context, id string) bool {
			j, e := db.RestoreFence(ctx, id)
			return e != nil || j != nil || transfers.Fenced(ctx, id)
		}})
	defer registry.Close()
	job.Registry = registry
	// 7z and rar are decoded in a process of their own (SPEC-0003 D60).
	archives := archive.DefaultLimits()
	archives.Helper = helper.New(ctx, archiveGroups, logger)
	operations := &fileops.Manager{Store: db, Manifest: db.Manifest(), Roots: registry, Authority: authority, Limits: archives, Logger: logger}
	operations.Fenced = registry.FenceWrites
	// SPEC-0014 D13, D39, D76, D78: pulls from a URL.
	pulls, pullHTTP, err := pullClient(newPulls(remote, db.NodeSettings, rt, panelHost))
	if err != nil {
		return err
	}
	operations.Pull = fileops.PullConfig{Client: pulls, Limits: remote.pullLimits, Progress: func(op *store.FileOperation) {
		if p, ok := manager.Pipeline(op.ServerID); ok {
			p.PullProgress(pullProgress(op))
		}
	}}
	backups.SetRestoreDrain(func(ctx context.Context, id string) error {
		authority.DrainServer(id)
		return operations.DrainRestore(ctx, id)
	}, authority.DrainServer, nil)
	transfers.SetDrain(func(ctx context.Context, id string) error {
		authority.DrainServer(id)
		return operations.DrainRestore(ctx, id)
	}, authority.DrainServer)
	// File-operation cleanup resumes before the API starts (D29).
	if err = operations.Resume(ctx); err != nil {
		return err
	}
	operations.Start(ctx)
	defer operations.Close()
	// SPEC-0005 D47, D63: servers with a deletion record stay fenced across
	// restarts (sessions, roots, file operations) before the API starts;
	// then deletions resumed by the manager may run.
	if err = fenceDeleted(ctx, manager, authority, operations, registry); err != nil {
		return err
	}
	manager.EnableDeleteFiles(operations) // TASK-0622, before the link delivers commands
	manager.EnableDelete(server.DeleteOptions{Workers: operations, Sessions: authority, Roots: registry, Migration: job, Data: storage.quota, Forget: func(id string) {
		dirs.Forget(id)
		denylists.Forget(id)
		// SPEC-0014 D9: a deleted server's machine ID goes with it.
		if e := rp.accounts.RemoveMachineID(id); e != nil {
			logger.Warn("machine ID of a deleted server not removed", "server_id", id, "error", e.Error())
		}
	}})
	var sftpServer *sftp.Server
	var sftpListener net.Listener
	if err = remote.open(ctx); err != nil {
		return err
	}
	defer remote.close()
	if remote.usesSFTP() {
		signer, e := HostKey(c.StateDir)
		if e != nil {
			return e
		}
		sftpServer, e = sftp.New(sftp.Config{HostKey: signer, Limits: sftp.DefaultLimits(), RenewInterval: 5 * time.Minute, AuthzLeaseInterval: revocation.LeaseInterval, Logger: logger, Activity: recorder},
			link.Authenticator{Client: client}, registry, registry, link.SftpAuthorizer{Authority: authority})
		if e != nil {
			return e
		}
		// SPEC-0010 D29, D46: the stored read-only mode holds from the first session.
		if e = settingsController.attachSftp(ctx, sftpServer); e != nil {
			return e
		}
		// SPEC-0014 D3: over 20 % of the descriptor limit a new SFTP
		// connection is closed.
		sftpListener = connlimit.SFTP(remote.sftp.listener, rp.limits.SFTP)
		defer func() { _ = sftpListener.Close() }()
		remote.hostKey = sftpServer.HostKeyFingerprint()
	}
	var tlsConfig *tls.Config
	var cert *dataCert
	if c.TLSCert != "" {
		// SPEC-0011 D40: Hello reports the current certificate's SPKI and a
		// renewed certificate reconnects with a new Hello.
		if cert, err = loadDataCert(c.TLSCert, c.TLSKey, logger); err != nil {
			return err
		}
		cert.onChange = client.Reconnect
		client.DataSPKI = cert.SPKI
		tlsConfig = &tls.Config{GetCertificate: cert.GetCertificate, MinVersion: tls.VersionTLS12}
	}
	// SPEC-0012 D52, SPEC-0017 D12: --tls-acme-domain orders the certificate
	// by TLS-ALPN-01 on this listener (port 443, checked by config) once it
	// is up, or by HTTP-01 on --tls-acme-http-listen during the order.
	var acmeCert *acmeDataCert
	if c.TLSACMEDomain != "" {
		if acmeCert, err = newACMEDataCert(acmeDataConfig{Dir: c.TLSACMEDir, Domain: c.TLSACMEDomain, Challenge: c.TLSACMEChallenge, HTTPListen: c.TLSACMEHTTPListen, Listen: certificateHolders.listen, HTTPClient: publicACMEClient(public), Logger: logger}); err != nil {
			return err
		}
		acmeCert.onChange = client.Reconnect
		client.DataSPKI = acmeCert.SPKI
		tlsConfig = acmeCert.TLSConfig()
	}
	console := api.NewConsole(verifier, manager, state.PanelOrigin)
	console.Origins = origins
	console.Authority = authority
	console.Activity = recorder
	console.InstallLogDir, console.Installs = c.InstallLogDir, installStream
	origins.Extra = remote.extraOrigins
	files := &api.Files{Verifier: verifier, Authority: authority, Roots: registry, Ops: operations, Origin: state.PanelOrigin, Origins: origins, SingleUse: db.SingleUse(), Logger: logger}
	files.Backups, files.Exports = manager, manager
	files.Console = manager
	files.Activity = recorder
	files.Links = &api.Links{Store: db, NodeID: state.NodeID, UploadLimit: func(ctx context.Context) (int64, error) {
		s, e := db.NodeSettings(ctx)
		return int64(s.GetUploadLimitMib()) << 20, e
	}}
	files.WriteFenced = registry.FenceWrites
	files.TransferFenced = transfers.Fenced
	files.Transfers = transfers
	files.SearchSkip, files.InstallLogDir, files.PullHTTP = remote.searchSkip, c.InstallLogDir, pullHTTP
	files.UploadLimit = uploadLimit(db)
	files.PullDisabled = func() bool {
		if c.NoRemoteDownload {
			return true
		}
		// D67: the instance setting arrives as NodeSettings.pull_disabled;
		// an unreadable store fails closed.
		s, e := db.NodeSettings(ctx)
		return e != nil || s.GetPullDisabled()
	}
	files.EditorMaxBytes = editorMaxBytes(ctx, db)
	httpServer, err := httpserver.New(httpserver.Config{Handler: api.RealIP(proxyConfig{remote}, logger, api.Handler(console, files)), TLSConfig: tlsConfig, Dev: c.Dev})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, 3)
	done := make(chan struct{})
	authorityDone := make(chan struct{})
	go func() { defer close(authorityDone); authority.Run(ctx) }()
	// The recorder closes ended SFTP windows until ctx ends; the rest is
	// flushed below once SFTP and the API stopped, before the store closes.
	recorderDone := make(chan struct{})
	go func() { defer close(recorderDone); recorder.Run(ctx) }()
	// SPEC-0014 D24: the hourly sweep of stale pull and archive temp files.
	sweeper := &tempSweeper{manifest: db.Manifest(), roots: registry, recorder: recorder, logger: logger}
	sweepDone := make(chan struct{})
	go func() { defer close(sweepDone); sweeper.run(ctx) }()
	defer func() { cancel(); <-sweepDone }()
	sftpDone := make(chan struct{})
	go func() {
		defer close(sftpDone)
		if sftpServer != nil {
			if e := sftpServer.Serve(ctx, sftpListener); e != nil && ctx.Err() == nil {
				errs <- e
			}
		}
	}()
	slog.Info("halvod running", "node_id", state.NodeID, "panel", state.Panel, "listen", remote.config().Listen, "sftp_listen", remote.config().SftpListen, "dev", c.Dev, "disk_probe_path", probePath)
	// SPEC-0014 D3: the data path takes 40 % of the descriptor limit; over
	// it a connection waits up to 1 s, then gets 503.
	apiListener := remote.limitedData(rp.limits.HTTP, tlsConfig)
	go func() { defer close(done); errs <- httpServer.Serve(apiListener) }()
	// TASK-0581: disk usage, image prune and diagnostics for the panel. Closed
	// before the store, and after the link that submits to it.
	client.Operations = link.NewNodeOperations(ctx, nodeOperator{
		usage: rt.DiskUsage, pruner: imagePruner{rt: rt, set: policy.Images, db: db}, logger: logger,
		bundle: newDiagnostics(withSubnets(remote.config, guard.Subnets), state, rt, facts.Kernel, db.NodeSettings, func(ctx context.Context) []doctor.Check {
			_, imageDirs := scratch.current(ctx)
			checks := append(runChecks(ctx, facts, root, images.dataRoot, imageDirs, storage, db), advisories.Result(ctx).Check(), firewallCheck(ctx, remote.config().Config, hostFirewall), quotaDirectoryCheck(c))
			return append(append(checks, runtimeChecks(remote.config().Config)...), lifecycleChecks(c)...)
		}, tail),
	}, db, logger)
	defer client.Operations.Close()
	linkDone := make(chan struct{})
	var restoreResume sync.Once
	client.Connected = func(ctx context.Context) {
		restoreResume.Do(func() { manager.ResumeRestores(ctx) })
		if updates != nil {
			updates.Connected(ctx)
		}
		remote.connected()
	}
	client.Disconnected = func() {
		if updates != nil {
			updates.Disconnected()
		}
		remote.disconnected()
	}
	go func() { defer close(linkDone); errs <- client.Run(ctx) }()
	macvlanDone := make(chan struct{})
	go func() { defer close(macvlanDone); macvlans.Run(ctx) }()
	defer func() { <-macvlanDone }()
	hostNetworkDone := make(chan struct{})
	go func() { defer close(hostNetworkDone); hostNetwork.Run(ctx) }()
	defer func() { <-hostNetworkDone }()
	updatesDone := make(chan struct{})
	go func() {
		defer close(updatesDone)
		if updates != nil {
			updates.Run(ctx)
		}
	}()
	defer func() { <-updatesDone }()
	guardDone := make(chan struct{})
	go func() { defer close(guardDone); guard.Run(ctx) }()
	var monitorsDone sync.WaitGroup
	monitors(ctx, &monitorsDone, monitor, manager, dirs, remote, logger)
	monitorsDone.Go(func() { remote.run(ctx) })
	// SPEC-0014 D2: the orphan containers, listed every sample interval.
	monitorsDone.Go(func() {
		ticker := time.NewTicker(server.SampleInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				nodeState.refresh(ctx)
			}
		}
	})
	// SPEC-0012 D54: the advisory list at start and every 6 h; a changed
	// result is a new NodeRuntimeReport.
	monitorsDone.Go(func() {
		advisories.Refresh(ctx)
		advisories.Run(ctx)
	})
	monitorsDone.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-advisories.Changed():
				nodeState.signal()
			}
		}
	})
	// TASK-0580: the interfaces and the mounts of the host.
	monitorsDone.Go(func() { host.run(ctx) })
	monitorsDone.Go(func() { job.Run(ctx) })
	monitorsDone.Go(func() { cgroups.run(ctx) })
	if cert != nil {
		monitorsDone.Go(func() { cert.Run(ctx, 30*time.Second) })
	}
	if acmeCert != nil {
		monitorsDone.Go(func() { acmeCert.Run(ctx) })
	}
	defer monitorsDone.Wait()
	maintenanceDone := make(chan struct{})
	go func() {
		defer close(maintenanceDone)
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if e := db.Prune(ctx, now); e != nil {
					select {
					case errs <- e:
					case <-ctx.Done():
					}
					return
				}
			}
		}
	}()
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case err = <-errs:
	case err = <-manager.Errors:
	case err = <-remote.lost:
	}
	cancel()
	_ = httpServer.Close()
	if sftpListener != nil {
		_ = sftpListener.Close()
	}
	<-done
	<-linkDone
	<-guardDone
	<-maintenanceDone
	<-authorityDone
	<-sftpDone
	<-recorderDone
	flushCtx, stopFlush := context.WithTimeout(context.Background(), 10*time.Second)
	recorder.Close(flushCtx)
	stopFlush()
	if errors.Is(err, context.Canceled) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// scratchSpace is what is left for container layers on path's filesystem.
func scratchSpace(path string) (server.ScratchSpace, error) {
	free, err := FreeSpace(path)
	if err != nil {
		return server.ScratchSpace{}, err
	}
	var stat unix.Statfs_t
	if err = unix.Statfs(path, &stat); err != nil {
		return server.ScratchSpace{}, err
	}
	return server.ScratchSpace{Bytes: free, Inodes: stat.Ffree, TotalInodes: stat.Files}, nil
}

// reportedScratch is SystemInfo.installer_scratch, which exists from NodeLink
// v1.13 on.
func reportedScratch(contract string, s doctor.ScratchState) *daemonv1.InstallerScratch {
	var major, minor int
	if n, err := fmt.Sscanf(contract, "v%d.%d", &major, &minor); n != 2 || err != nil || major < 1 || major == 1 && minor < 13 {
		return nil
	}
	mode := daemonv1.InstallerScratchMode_INSTALLER_SCRATCH_MODE_MEASURED
	if s.Kernel {
		mode = daemonv1.InstallerScratchMode_INSTALLER_SCRATCH_MODE_KERNEL
	}
	return &daemonv1.InstallerScratch{Mode: mode, LimitBytes: s.LimitBytes}
}
