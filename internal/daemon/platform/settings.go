package platform

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// nodeSettingsController orders every transport snapshot and separates the
// durable desired revision from the nft-verified applied revision.
type nodeSettingsController struct {
	mu          sync.Mutex
	origins     *api.OriginSet
	db          *store.Store
	guard       *network.Guard
	ownPorts    []uint16
	initialized bool
	applied     uint64
	sftp        sftpMode // nil without an SFTP listener
	// macvlan receives NodeSettings.macvlan (SPEC-0013 D28); nil in tests
	// without the macvlan mode.
	macvlan *macvlan.Manager
	// console receives the console rate and backlog (TASK-0560); nil in
	// tests without a console.
	console *console.Limits
	// locked is --no-remote-settings (SPEC-0014 D7, D59): lockedFields
	// keep their local values in every snapshot.
	locked bool
	// stateDir receives remote-settings.status, the last revision's
	// panel values that were not applied (the doctor shows it); "" writes
	// none (tests). logger nil is slog.Default.
	stateDir string
	logger   *slog.Logger
	// noticed is the last revision whose substituted fields were logged.
	noticed uint64
}

// remoteSettingsStatus is the state file of the substituted fields.
const remoteSettingsStatus = "remote-settings.status"

// overriddenFields are the locked fields whose panel value differs from the
// local value in force.
func overriddenFields(remote, local *daemonv1.NodeSettings) []string {
	var out []string
	r, l := remote.ProtoReflect(), local.ProtoReflect()
	fields := r.Descriptor().Fields()
	for _, name := range lockedFields {
		fd := fields.ByName(protoreflect.Name(name))
		if !r.Get(fd).Equal(l.Get(fd)) {
			out = append(out, name)
		}
	}
	return out
}

// notice makes a substitution visible (review M3): the acknowledgement
// stays (D59), but every revision whose panel values were not applied is
// logged once with the field names, and the last one is kept for the
// doctor. The values themselves are numbers and a subnet, never secrets.
func (c *nodeSettingsController) notice(revision uint64, fields []string) {
	if revision == c.noticed && revision != 0 {
		return
	}
	c.noticed = revision
	status := ""
	if len(fields) > 0 {
		logger := c.logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("remote settings disabled: panel values not applied", "settings_revision", revision, "fields", fields)
		status = "revision " + strconv.FormatUint(revision, 10) + ": " + strings.Join(fields, ", ")
	}
	if c.stateDir != "" {
		_ = persistStateFile(c.stateDir, remoteSettingsStatus, status)
	}
}

// ValidSnapshot is the UpdateResources check of server.Options (review
// m1): under --no-remote-settings the snapshot is checked after the locked
// fields are substituted, as apply does, so a locked field never fails a
// server command.
func (c *nodeSettingsController) ValidSnapshot(s *daemonv1.NodeSettings) bool {
	if !api.ValidPanelOrigins(s.GetPanelOrigins()) {
		return false
	}
	if c.locked {
		return resources.ValidNodeSettings(localSettings(s, nil))
	}
	return resources.ValidNodeSettings(s)
}

// lockedBackupLimits are the backup limits in force under
// --no-remote-settings (review M2): the stored local values replace the
// limits of each backup, restore and download command.
// A store read error falls back to the command's limits (the store is the
// same one every snapshot was just persisted to).
func lockedBackupLimits(db *store.Store) func(context.Context) (upload, download uint32, ok bool) {
	return func(ctx context.Context) (uint32, uint32, bool) {
		stored, err := db.NodeSettings(ctx)
		if err != nil {
			return 0, 0, false
		}
		local := localSettings(&daemonv1.NodeSettings{}, stored)
		return local.GetBackupUploadLimitKib(), local.GetBackupDownloadLimitKib(), true
	}
}

// lockedFields are the operator-tunable NodeSettings fields
// --no-remote-settings keeps at their local values (SPEC-0014 D59), in
// NodeRuntimeReport.locked_fields. container_access, protected_tuples,
// sftp_read_only and pull_disabled are never locked: they are always
// applied (fail closed, or they only restrict; TASK-0128 review m1).
var lockedFields = []string{"disk_overallocation_percent", "memory_overallocation_percent", "reserved_shared_cores", "memory_reserve_mib", "backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes", "macvlan"}

// localSettings substitutes the local values of lockedFields into a
// snapshot: the values the daemon persisted before (they stay as they were
// when the switch was turned on), or the panel's defaults on a node that
// never stored valid ones, so a locked field never makes the snapshot
// invalid (SPEC-0007 D69: it never fails a server command).
func localSettings(s, previous *daemonv1.NodeSettings) *daemonv1.NodeSettings {
	out := proto.Clone(s).(*daemonv1.NodeSettings)
	local := &daemonv1.NodeSettings{ReservedSharedCores: 1, MemoryReserveMib: 1024}
	if previous != nil {
		local = previous
		if !resources.ValidNodeSettings(previous) {
			local = proto.Clone(previous).(*daemonv1.NodeSettings)
			local.DiskOverallocationPercent, local.MemoryOverallocationPercent, local.ReservedSharedCores, local.MemoryReserveMib = 0, 0, 1, 1024
		}
	}
	out.DiskOverallocationPercent = local.GetDiskOverallocationPercent()
	out.MemoryOverallocationPercent = local.GetMemoryOverallocationPercent()
	out.ReservedSharedCores = local.GetReservedSharedCores()
	out.MemoryReserveMib = local.GetMemoryReserveMib()
	out.BackupUploadLimitKib = local.GetBackupUploadLimitKib()
	out.BackupDownloadLimitKib = local.GetBackupDownloadLimitKib()
	out.BackupLocalMaxBytes = local.GetBackupLocalMaxBytes()
	out.Macvlan = nil
	if local.GetMacvlan() != nil {
		out.Macvlan = proto.Clone(local.GetMacvlan()).(*daemonv1.MacvlanPool)
	}
	return out
}

// sftpMode is the SFTP server's read-only switch (SPEC-0010 D29, D46).
type sftpMode interface{ SetReadOnly(on bool) }

// attachSftp sets the stored sftp_read_only before the SFTP server serves
// its first session, so a restart never opens a writable window before
// Hello; every later accepted snapshot sets it again (Hello, GetServer,
// UpdateResources and ApplyNodeSettings all pass through apply).
func (c *nodeSettingsController) attachSftp(ctx context.Context, m sftpMode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored, err := c.db.NodeSettings(ctx)
	if err != nil {
		return err
	}
	m.SetReadOnly(stored.GetSftpReadOnly())
	c.sftp = m
	return nil
}

func nodeSettingsHandler(db *store.Store, guard *network.Guard, ownPorts []uint16, _ string) func(context.Context, *daemonv1.NodeSettings) error {
	return (&nodeSettingsController{db: db, guard: guard, ownPorts: ownPorts}).Snapshot
}

// Snapshot keeps node-level firewall failures out of server operations.
func (c *nodeSettingsController) Snapshot(ctx context.Context, s *daemonv1.NodeSettings) error {
	_, err := c.Apply(ctx, s)
	if errors.Is(err, network.ErrUnavailable) || errors.Is(err, network.ErrAccessProtected) {
		return nil
	}
	return err
}

func (c *nodeSettingsController) Apply(ctx context.Context, s *daemonv1.NodeSettings) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Settings reconciliation and its durable marker must outlive the short
	// GetServer budget. Each delivery still has a bounded local lifetime.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), network.EgressTimeout)
	defer cancel()
	revision, err := c.apply(ctx, s)
	if err != nil {
		// Keep the durable desired fence, but retain neither grants nor start
		// admission after failure. The next settings delivery can repair it.
		cleanup, finishCleanup := context.WithTimeout(context.WithoutCancel(ctx), network.EgressTimeout)
		defer finishCleanup()
		c.guard.SuspendSettings()
		_ = c.guard.SetContainerAccess(cleanup, nil, c.ownPorts)
		c.applied = 0
		_ = c.db.SetAppliedSettingsRevision(cleanup, 0)
		c.guard.ReportAccessStatus(network.ErrUnavailable)
		return 0, err
	}
	return revision, nil
}

func (c *nodeSettingsController) apply(ctx context.Context, s *daemonv1.NodeSettings) (uint64, error) {
	s = runtime.SupportedNodeSettings(s)
	if !c.initialized {
		if err := c.db.SetAppliedSettingsRevision(ctx, 0); err != nil {
			return 0, err
		}
		c.initialized = true
	}
	previous, err := c.db.NodeSettings(ctx)
	if err != nil {
		_ = c.guard.SetContainerAccess(ctx, nil, c.ownPorts)
		return c.applied, err
	}
	if s.GetSettingsRevision() < previous.GetSettingsRevision() {
		c.guard.ReportStaleSettings(s.GetSettingsRevision(), c.applied)
		if c.applied < previous.GetSettingsRevision() {
			c.guard.ReportAccessStatus(network.ErrUnavailable)
		}
		return c.applied, nil
	}
	if !api.ValidPanelOrigins(s.GetPanelOrigins()) {
		return c.applied, errors.New("platform: invalid panel origins")
	}
	revision := s.GetSettingsRevision()
	if c.locked {
		// SPEC-0014 D59: the snapshot is applied, persisted and
		// acknowledged with the local values of the locked fields; the
		// security fields come from the panel as always.
		local := localSettings(s, previous)
		c.notice(revision, overriddenFields(s, local))
		s = local
	}
	if !resources.ValidNodeSettings(s) {
		panelOrigins := append([]string(nil), s.GetPanelOrigins()...)
		if previous == nil {
			previous = &daemonv1.NodeSettings{}
		}
		s = proto.Clone(previous).(*daemonv1.NodeSettings)
		s.PanelOrigins = panelOrigins
		s.ContainerAccess, s.ProtectedTuples = nil, nil
		s.SettingsRevision = revision
	}
	validated, refusal := c.guard.ValidatedSettings(s, c.ownPorts)
	if !runtime.ValidContainerDefaults(validated) {
		return c.applied, runtime.Failure("validation_failed")
	}
	// A resolver the node must not use, such as an address of this host, is
	// dropped like a refused container access: the panel cannot know the
	// addresses of the host, and refusing the snapshot would stop every start
	// on the node and hold back the security fields.
	dns, err := c.guard.ValidateDNS(validated)
	if err != nil {
		dns, refusal = nil, network.ErrAccessProtected
		c.guard.ReportRefusedDNS()
	}
	validated.DnsServers = nil
	for _, addr := range dns {
		validated.DnsServers = append(validated.DnsServers, addr.String())
	}
	if validated.GetBridgeMtu() != previous.GetBridgeMtu() {
		c.guard.SuspendSettings()
	}
	if err = c.db.SetNodeSettings(ctx, validated); err != nil {
		_ = c.guard.SetContainerAccess(ctx, nil, c.ownPorts)
		return c.applied, err
	}
	c.guard.SetBridgeMTU(validated.GetBridgeMtu())
	if c.origins != nil {
		if err := c.origins.Replace(validated.GetPanelOrigins()); err != nil {
			return c.applied, err
		}
	}
	// The SFTP mode follows the durable desired settings, independent of
	// the firewall result below; SetReadOnly(true) returns only after every
	// SFTP mutation that saw the old mode has completed, so the
	// acknowledgement never precedes the switch.
	if c.sftp != nil {
		c.sftp.SetReadOnly(validated.GetSftpReadOnly())
	}
	c.console.Set(validated.GetConsoleLinesPerSecond(), validated.GetConsoleBacklogLines())
	// SPEC-0013 D28: the pool of every accepted snapshot (lower revisions
	// returned above), installed before the snapshot is acknowledged and,
	// from Hello, before any server start.
	if c.macvlan != nil {
		c.macvlan.SetPool(ctx, validated.GetMacvlan())
	}
	err = c.guard.SetContainerAccess(ctx, validated, c.ownPorts)
	if err != nil && !errors.Is(err, network.ErrAccessProtected) {
		c.guard.ReportAccessStatus(err)
		return c.applied, err
	}
	if err == nil {
		c.guard.ReportAccessStatus(refusal)
	}
	if err = c.guard.VerifySettings(ctx); err != nil {
		return c.applied, err
	}
	if err = c.db.SetAppliedSettingsRevision(ctx, revision); err != nil {
		return c.applied, err
	}
	c.applied = revision
	c.guard.ConfirmSettings()
	return c.applied, nil
}

func (c *nodeSettingsController) Hello(ctx context.Context, s *daemonv1.NodeSettings) error {
	_, err := c.Apply(ctx, s)
	return err
}
