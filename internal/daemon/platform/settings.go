package platform

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/sftp"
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
	ownPorts    func() []uint16 // nil: none (tests)
	initialized bool
	applied     uint64
	sftp        sftpMode // nil without an SFTP listener
	// macvlan receives NodeSettings.macvlan (SPEC-0013 D28); nil in tests
	// without the macvlan mode.
	macvlan *macvlan.Manager
	// console receives the console rate and backlog (TASK-0560); nil in
	// tests without a console.
	console *console.Limits
	// remote processes NodeSettings.daemon (SPEC-0017 D9); nil ignores it.
	remote *remoteSettings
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
func overriddenFields(names []string, remote, local *daemonv1.NodeSettings) []string {
	var out []string
	r, l := remote.ProtoReflect(), local.ProtoReflect()
	fields := r.Descriptor().Fields()
	for _, name := range names {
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
		c.log().Warn("panel values not applied: this node keeps its local values", "settings_revision", revision, "fields", fields)
		status = "revision " + strconv.FormatUint(revision, 10) + ": " + strings.Join(fields, ", ")
	}
	if c.stateDir != "" {
		_ = persistStateFile(c.stateDir, remoteSettingsStatus, status)
	}
}

func (c *nodeSettingsController) log() *slog.Logger {
	if c.logger == nil {
		return slog.Default()
	}
	return c.logger
}

// ports are the ports the daemon itself accepts connections on.
func (c *nodeSettingsController) ports() []uint16 {
	if c.ownPorts == nil {
		return nil
	}
	return c.ownPorts()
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
		return resources.ValidNodeSettings(c.local(s, nil))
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

// uploadLimit is the limit in force for one file written through the File API,
// in bytes; 0 is none (NodeSettings.upload_limit_mib, TASK-0578). The stored
// snapshot has the local value of a locked field already, and an absent limit
// is none, as from a panel below v1.12.
func uploadLimit(db *store.Store) func(context.Context) (int64, error) {
	return func(ctx context.Context) (int64, error) {
		stored, err := db.NodeSettings(ctx)
		return int64(stored.GetUploadLimitMib()) << 20, err
	}
}

// editorMaxBytes is the panel's editor limit in force (TASK-0691); 0 without
// one or when the store cannot be read, which is the daemon's default.
func editorMaxBytes(ctx context.Context, db *store.Store) func() uint32 {
	return func() uint32 {
		s, err := db.NodeSettings(ctx)
		if err != nil {
			return 0
		}
		return s.GetEditorMaxBytes()
	}
}

// lockedFields are the operator-tunable NodeSettings fields
// --no-remote-settings keeps at their local values (SPEC-0014 D59), in
// NodeRuntimeReport.locked_fields. container_access, protected_tuples,
// sftp_read_only and pull_disabled are never locked: they are always
// applied (fail closed, or they only restrict; TASK-0128 review m1). Nor is
// editor_max_bytes, a setting of the instance and not of the node (TASK-0691).
var lockedFields = []string{"disk_overallocation_percent", "memory_overallocation_percent", "reserved_shared_cores", "memory_reserve_mib", "backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes", "macvlan"}

// lockedSinceV113 are the fields --no-remote-settings locks in addition since
// v1.13 (SPEC-0017 D9.2, SPEC-0014 D78). The three of a pull have flags, which
// give their local value (pullRules). The others have none, so their local value
// is the one that was in force when the switch was turned on.
var lockedSinceV113 = []string{"tmpfs_size_mib", "tmpfs_exec", "pids", "dns_servers", "bridge_mtu", "chown_on_start", "console_lines_per_second", "console_backlog_lines", "upload_limit_mib", "pull_private_allowlist", "pull_plain_http", "pull_max_redirects"}

// lockedNodeSettings are the NodeSettings fields --no-remote-settings locks on
// the contract the daemon speaks.
func lockedNodeSettings(contract string) []string {
	if speaksDaemonSettings(contract) {
		return slices.Concat(lockedFields, lockedSinceV113)
	}
	return slices.Clone(lockedFields)
}

// local substitutes the local values of the locked fields into a snapshot.
func (c *nodeSettingsController) local(s, previous *daemonv1.NodeSettings) *daemonv1.NodeSettings {
	out := localSettings(s, previous)
	if !c.remote.on() {
		return out
	}
	dst, src := out.ProtoReflect(), proto.CloneOf(previous).ProtoReflect()
	for _, name := range lockedSinceV113 {
		field := dst.Descriptor().Fields().ByName(protoreflect.Name(name))
		if previous != nil && src.Has(field) {
			dst.Set(field, src.Get(field))
		} else {
			dst.Clear(field)
		}
	}
	return out
}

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

// sftpMode is what the node settings switch on the SFTP server: read-only
// mode (SPEC-0010 D29, D46), limits and key-only logins (TASK-0574).
type sftpMode interface {
	SetReadOnly(on bool)
	SetAccess(a sftp.Access)
}

func sftpAccess(s *daemonv1.NodeSettings) sftp.Access {
	return sftp.Access{SessionsPerUserServer: int(s.GetSftpMaxSessionsPerUserServer()), PreAuthPerIP: int(s.GetSftpMaxAuthenticatingConnectionsPerIp()), KeyOnly: s.GetSftpKeyOnly()}
}

// attachSftp sets the stored SFTP settings before the SFTP server serves its
// first session, so a restart never opens a writable window, or one for
// password logins on a key-only node, before Hello; every later accepted snapshot sets it again (Hello, GetServer,
// UpdateResources and ApplyNodeSettings all pass through apply).
func (c *nodeSettingsController) attachSftp(ctx context.Context, m sftpMode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored, err := c.db.NodeSettings(ctx)
	if err != nil {
		return err
	}
	m.SetReadOnly(stored.GetSftpReadOnly())
	m.SetAccess(sftpAccess(stored))
	c.sftp = m
	return nil
}

func nodeSettingsHandler(db *store.Store, guard *network.Guard, ownPorts []uint16, _ string) func(context.Context, *daemonv1.NodeSettings) error {
	return (&nodeSettingsController{db: db, guard: guard, ownPorts: func() []uint16 { return ownPorts }}).Snapshot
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
	return c.applyBounded(ctx, s)
}

// Outcome applies a snapshot and returns the answer of an ApplyNodeSettings
// command (SPEC-0007 D67, SPEC-0017 D9).
func (c *nodeSettingsController) Outcome(ctx context.Context, s *daemonv1.NodeSettings) (*daemonv1.NodeSettingsOutcome, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	revision, err := c.applyBounded(ctx, s)
	if err != nil {
		return nil, err
	}
	return c.remote.answer(revision), nil
}

func (c *nodeSettingsController) applyBounded(ctx context.Context, s *daemonv1.NodeSettings) (uint64, error) {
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
		_ = c.guard.SetContainerAccess(cleanup, nil, c.ports())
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
		_ = c.guard.SetContainerAccess(ctx, nil, c.ports())
		return c.applied, err
	}
	if s.GetSettingsRevision() < previous.GetSettingsRevision() {
		c.guard.ReportStaleSettings(s.GetSettingsRevision(), c.applied)
		if c.applied < previous.GetSettingsRevision() {
			c.guard.ReportAccessStatus(network.ErrUnavailable)
		}
		return c.applied, nil
	}
	// SPEC-0017 D9: the daemon block and the fields outside it do not hold
	// back each other. The block comes first, because its listeners decide
	// which ports a container never reaches.
	// Without a stored revision the settings of the panel count here, too: it was
	// restored, or enrolled the node again (store.PanelRestored).
	if err := c.remote.apply(ctx, s, previous.GetSettingsRevision() == 0); err != nil {
		c.log().Error("daemon settings of the panel not processed", "settings_revision", s.GetSettingsRevision(), "error", err.Error())
	}
	if !api.ValidPanelOrigins(s.GetPanelOrigins()) {
		return c.applied, errors.New("platform: invalid panel origins")
	}
	revision := s.GetSettingsRevision()
	notApplied := c.remote.ignored(s.GetDaemon())
	var refused []refusedSetting // fields outside the block
	sent := s
	if c.locked {
		// SPEC-0014 D59: the snapshot is applied, persisted and
		// acknowledged with the local values of the locked fields; the
		// security fields come from the panel as always.
		local := c.local(s, previous)
		names := lockedFields
		if c.remote.on() {
			names = slices.Concat(lockedFields, lockedSinceV113)
		}
		notApplied = slices.Concat(overriddenFields(names, s, local), notApplied)
		s = local
	}
	for _, name := range c.remote.ignoredPulls(sent) {
		if !slices.Contains(notApplied, name) {
			notApplied = append(notApplied, name)
		}
	}
	if c.locked || c.remote.on() {
		c.notice(revision, notApplied)
	}
	if !resources.ValidNodeSettings(s) {
		invalid := s
		panelOrigins := append([]string(nil), s.GetPanelOrigins()...)
		if previous == nil {
			previous = &daemonv1.NodeSettings{}
		}
		s = proto.Clone(previous).(*daemonv1.NodeSettings)
		s.PanelOrigins = panelOrigins
		s.ContainerAccess, s.ProtectedTuples = nil, nil
		s.SettingsRevision = revision
		refused = substitutedFields(invalid, s)
	}
	validated, refusal := c.guard.ValidatedSettings(s, c.ports())
	if refusal != nil {
		refused = refuse(refused, "container_access", apierrors.DaemonAddressUnavailable)
	}
	validated.Daemon = nil // remoteSettings keeps the block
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
		refused = refuse(refused, "dns_servers", apierrors.DaemonAddressUnavailable)
	}
	validated.DnsServers = nil
	for _, addr := range dns {
		validated.DnsServers = append(validated.DnsServers, addr.String())
	}
	for _, name := range c.remote.dropInvalidPulls(validated) {
		refused = refuse(refused, name, apierrors.DaemonSettingOutOfRange)
	}
	if err = c.db.SetNodeSettings(ctx, validated); err != nil {
		_ = c.guard.SetContainerAccess(ctx, nil, c.ports())
		return c.applied, err
	}
	c.remote.stored(previous, validated)
	c.guard.SetBridgeMTU(validated.GetBridgeMtu())
	if c.origins != nil {
		if err := c.origins.Replace(validated.GetPanelOrigins()); err != nil {
			return c.applied, err
		}
	}
	// The SFTP settings follow the durable desired settings, independent of
	// the firewall result below; SetReadOnly(true) returns only after every
	// SFTP mutation that saw the old mode has completed, so the
	// acknowledgement never precedes the switch.
	if c.sftp != nil {
		c.sftp.SetReadOnly(validated.GetSftpReadOnly())
		c.sftp.SetAccess(sftpAccess(validated))
	}
	c.console.Set(validated.GetConsoleLinesPerSecond(), validated.GetConsoleBacklogLines())
	// SPEC-0013 D28: the pool of every accepted snapshot (lower revisions
	// returned above), installed before the snapshot is acknowledged and,
	// from Hello, before any server start.
	if c.macvlan != nil {
		c.macvlan.SetPool(ctx, validated.GetMacvlan())
	}
	err = c.guard.SetContainerAccess(ctx, validated, c.ports())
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
	if err = c.remote.settle(revision, refused); err != nil {
		c.log().Error("answer to the node settings not stored", "settings_revision", revision, "error", err.Error())
	}
	return c.applied, nil
}

// refuse adds a field once.
func refuse(refused []refusedSetting, field string, code apierrors.Code) []refusedSetting {
	if slices.ContainsFunc(refused, func(r refusedSetting) bool { return r.Field == field }) {
		return refused
	}
	return append(refused, refusedSetting{Field: field, Code: string(code)})
}

// substitutedFields are the fields of an invalid snapshot whose previous value
// stays in force. The daemon block has its own answer.
func substitutedFields(invalid, used *daemonv1.NodeSettings) []refusedSetting {
	var refused []refusedSetting
	a, b := invalid.ProtoReflect(), used.ProtoReflect()
	fields := a.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if field.Name() != "daemon" && !a.Get(field).Equal(b.Get(field)) {
			refused = refuse(refused, string(field.Name()), apierrors.DaemonSettingOutOfRange)
		}
	}
	return refused
}

func (c *nodeSettingsController) Hello(ctx context.Context, s *daemonv1.NodeSettings) error {
	_, err := c.Apply(ctx, s)
	return err
}
