package infra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
)

// Node runtime state (SPEC-0014 D2, D7, D23, D37, D59): the latest
// NodeRuntimeReport of a v1.10 node, a sample (the latest wins) sent after
// every connect and on every change.

// Bounds of a NodeRuntimeReport (S-07).
const (
	MaxOrphanContainers = 100
	maxContainerIDBytes = 64
	maxContainerName    = 128
	maxOrphanServerID   = 30
)

// LockedFields are the NodeSettings fields a node may keep at its local
// values: the operator-tunable ones, never container_access, protected_tuples,
// sftp_read_only or pull_disabled. A node locks all of them, and every daemon
// setting (daemonsettings.Fields), under --no-remote-settings (SPEC-0014 D59);
// since v1.13 it also locks single ones that its operator set locally
// (SPEC-0017 D9.2). The first legacyLockedFields are those of v1.10.
var LockedFields = []string{
	"disk_overallocation_percent", "memory_overallocation_percent", "reserved_shared_cores", "memory_reserve_mib",
	"backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes", "macvlan",
	"tmpfs_size_mib", "tmpfs_exec", "pids", "dns_servers", "bridge_mtu", "chown_on_start",
	"console_lines_per_second", "console_backlog_lines", "upload_limit_mib",
	"pull_private_allowlist", "pull_plain_http", "pull_max_redirects",
}

const legacyLockedFields = 8

// lockable are all names of NodeRuntimeReport.locked_fields.
var lockable = slices.Concat(LockedFields, daemonsettings.Fields())

// ErrInvalidRuntimeReport is a NodeRuntimeReport outside its bounds.
var ErrInvalidRuntimeReport = errors.New("infra: invalid node runtime report")

// SupportsLifecycleSettings reports whether the node carries out a server's
// time zone, autostart false, and a crash policy with another lock window or
// excerpt than the defaults (v1.13, TASK-0557, TASK-0558). The panel refuses
// such a value for an older node instead of storing it without effect.
func (n Node) SupportsLifecycleSettings() bool {
	return n.LastSeenAt != nil && n.knowsContract(DeleteFilesContractVersion)
}

// The crash policy that every node applies without a v1.13 field.
const (
	DefaultCrashLockSeconds  = 60
	DefaultCrashExcerptLines = 2
)

// CrashPolicy is a complete crash policy (SPEC-0014 D1, SPEC-0017 D2).
type CrashPolicy struct {
	Enabled          bool
	CleanExitIsCrash bool
	// LockSeconds is the lock window; 0: the server is never locked.
	LockSeconds int32
	// ExcerptLines are the last console lines the node keeps with a crash.
	ExcerptLines int32
}

// CrashDefaults returns NodeSettings.crash_defaults: the crash policy of every
// server of the node without its own value. The node never gets it, only the
// resolved policy of each server.
func (s *Service) CrashDefaults(ctx context.Context, dbtx db.DBTX, nodeID string) (CrashPolicy, error) {
	var p CrashPolicy
	err := dbtx.QueryRow(ctx, `SELECT crash_default_enabled, crash_default_clean_exit, crash_default_lock_seconds, crash_default_excerpt_lines
FROM infra.nodes WHERE id = $1`, nodeID).Scan(&p.Enabled, &p.CleanExitIsCrash, &p.LockSeconds, &p.ExcerptLines)
	if db.IsNoRows(err) {
		return CrashPolicy{}, ErrNodeNotFound
	}
	if err != nil {
		return CrashPolicy{}, fmt.Errorf("infra: crash defaults: %w", err)
	}
	return p, nil
}

// SetCrashDefaults stores the crash defaults; the caller holds the node row.
func (s *Service) SetCrashDefaults(ctx context.Context, tx pgx.Tx, nodeID string, p CrashPolicy) error {
	if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET crash_default_enabled = $2, crash_default_clean_exit = $3,
crash_default_lock_seconds = $4, crash_default_excerpt_lines = $5 WHERE id = $1`,
		nodeID, p.Enabled, p.CleanExitIsCrash, p.LockSeconds, p.ExcerptLines); err != nil {
		return fmt.Errorf("infra: set crash defaults: %w", err)
	}
	return nil
}

// OrphanContainer is a container with the Halvo labels whose server the
// node does not know (D2); Halvo never touches it.
type OrphanContainer struct {
	ContainerID string `json:"container_id"`
	Name        string `json:"name"`
	ServerID    string `json:"server_id"`
}

// NodeRuntime is the stored NodeRuntimeReport; Reported is false until a
// v1.10 node reported one (the API fields stay null).
type NodeRuntime struct {
	Reported               bool
	Orphans                []OrphanContainer
	RemoteSettingsDisabled bool
	// LockedFields are the locked fields of NodeSettings, LockedDaemonFields
	// those of its daemon settings.
	LockedFields       []string
	LockedDaemonFields []string
	IOWeightSupported  bool
	// Advisories is the SPEC-0012 D54 part; nil until a node that checks
	// advisories reported it.
	Advisories *RuntimeAdvisories
	// InterfaceAddresses is nil and SwapAccounting empty until a v1.13 node
	// reported them (TASK-0580); callers check Node.SupportsHostFacts too.
	InterfaceAddresses []InterfaceAddress
	SwapAccounting     string
}

// RuntimeAdvisories is the D54 part of a NodeRuntimeReport (S-14).
type RuntimeAdvisories struct {
	Versions RuntimeVersions
	Matches  []AdvisoryMatch
	List     string     // verified, outdated, missing or keys_missing
	IssuedAt *time.Time // nil without a verified list
}

// RuntimeVersions are the reported runtime component versions.
type RuntimeVersions struct {
	Docker     string `json:"docker"`
	Containerd string `json:"containerd"`
	Runc       string `json:"runc"`
	Kernel     string `json:"kernel"`
}

// AdvisoryMatch is one matched advisory.
type AdvisoryMatch struct {
	ID       string           `json:"id"`
	Severity string           `json:"severity"`
	Matches  []ComponentMatch `json:"matches"`
}

// ComponentMatch is one matched component of an advisory.
type ComponentMatch struct {
	Component string `json:"component"`
	Installed string `json:"installed"`
	Fixed     string `json:"fixed"`
}

// Vulnerable reports a matched advisory.
func (a *RuntimeAdvisories) Vulnerable() bool { return a != nil && len(a.Matches) > 0 }

// IDs are the matched advisory IDs in list order.
func (a *RuntimeAdvisories) IDs() []string {
	if a == nil {
		return nil
	}
	ids := make([]string, 0, len(a.Matches))
	for _, m := range a.Matches {
		ids = append(ids, m.ID)
	}
	return ids
}

// CheckStatus is the runtime_advisories node check the report implies:
// warning on a match or without a verified list, never failed (ADR-0030).
func (a *RuntimeAdvisories) CheckStatus() string {
	if a.Vulnerable() || a.List != "verified" {
		return "warning"
	}
	return "ok"
}

// Bounds of the D54 fields (S-07).
const (
	MaxRuntimeAdvisories  = 32
	maxAdvisoryMatches    = 4
	maxRuntimeVersionSize = 64
)

var advisoryIDPattern = regexp.MustCompile(`^(CVE-[0-9]{4}-[0-9]{4,7}|GHSA(-[23456789cfghjmpqrvwx]{4}){3})$`)

var runtimeComponents = map[daemonv1.RuntimeComponent]string{
	daemonv1.RuntimeComponent_RUNTIME_COMPONENT_DOCKER: "docker", daemonv1.RuntimeComponent_RUNTIME_COMPONENT_CONTAINERD: "containerd",
	daemonv1.RuntimeComponent_RUNTIME_COMPONENT_RUNC: "runc", daemonv1.RuntimeComponent_RUNTIME_COMPONENT_KERNEL: "kernel",
}

var advisorySeverities = map[daemonv1.AdvisorySeverity]string{
	daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_LOW: "low", daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_MEDIUM: "medium",
	daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH: "high", daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_CRITICAL: "critical",
}

var advisoryListStates = map[daemonv1.AdvisoryListState]string{
	daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_VERIFIED: "verified", daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_OUTDATED: "outdated",
	daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_MISSING: "missing", daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_KEYS_MISSING: "keys_missing",
}

func versionText(s string) bool {
	if len(s) > maxRuntimeVersionSize {
		return false
	}
	for i := range len(s) {
		if s[i] < '!' || s[i] > '~' {
			return false
		}
	}
	return true
}

// validateAdvisories checks the D54 fields: an unset advisory_list (a node
// that does not check advisories) carries none of them.
func validateAdvisories(r *daemonv1.NodeRuntimeReport) error {
	if r.GetAdvisoryList() == daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_UNSPECIFIED {
		if r.GetRuntimeVersions() != nil || len(r.GetRuntimeAdvisories()) > 0 || r.GetAdvisoriesIssuedAt() != nil {
			return ErrInvalidRuntimeReport
		}
		return nil
	}
	if _, ok := advisoryListStates[r.GetAdvisoryList()]; !ok {
		return ErrInvalidRuntimeReport
	}
	v := r.GetRuntimeVersions()
	if !versionText(v.GetDocker()) || !versionText(v.GetContainerd()) || !versionText(v.GetRunc()) || !versionText(v.GetKernel()) {
		return ErrInvalidRuntimeReport
	}
	if at := r.GetAdvisoriesIssuedAt(); at != nil && at.CheckValid() != nil {
		return ErrInvalidRuntimeReport
	}
	verified := r.GetAdvisoryList() == daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_VERIFIED || r.GetAdvisoryList() == daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_OUTDATED
	if verified != (r.GetAdvisoriesIssuedAt() != nil) || (!verified && len(r.GetRuntimeAdvisories()) > 0) {
		return ErrInvalidRuntimeReport
	}
	if len(r.GetRuntimeAdvisories()) > MaxRuntimeAdvisories {
		return ErrInvalidRuntimeReport
	}
	seen := map[string]bool{}
	for _, a := range r.GetRuntimeAdvisories() {
		if !advisoryIDPattern.MatchString(a.GetId()) || seen[a.GetId()] || len(a.GetMatches()) < 1 || len(a.GetMatches()) > maxAdvisoryMatches {
			return ErrInvalidRuntimeReport
		}
		seen[a.GetId()] = true
		if _, ok := advisorySeverities[a.GetSeverity()]; !ok {
			return ErrInvalidRuntimeReport
		}
		components := map[daemonv1.RuntimeComponent]bool{}
		for _, m := range a.GetMatches() {
			if _, ok := runtimeComponents[m.GetComponent()]; !ok || components[m.GetComponent()] {
				return ErrInvalidRuntimeReport
			}
			components[m.GetComponent()] = true
			if m.GetInstalled() == "" || m.GetFixed() == "" || !versionText(m.GetInstalled()) || !versionText(m.GetFixed()) {
				return ErrInvalidRuntimeReport
			}
		}
	}
	return nil
}

func advisoriesOf(r *daemonv1.NodeRuntimeReport) *RuntimeAdvisories {
	if r.GetAdvisoryList() == daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_UNSPECIFIED {
		return nil
	}
	v := r.GetRuntimeVersions()
	out := &RuntimeAdvisories{List: advisoryListStates[r.GetAdvisoryList()], Matches: []AdvisoryMatch{},
		Versions: RuntimeVersions{Docker: v.GetDocker(), Containerd: v.GetContainerd(), Runc: v.GetRunc(), Kernel: v.GetKernel()}}
	if at := r.GetAdvisoriesIssuedAt(); at != nil {
		t := at.AsTime().UTC()
		out.IssuedAt = &t
	}
	for _, a := range r.GetRuntimeAdvisories() {
		m := AdvisoryMatch{ID: a.GetId(), Severity: advisorySeverities[a.GetSeverity()]}
		for _, c := range a.GetMatches() {
			m.Matches = append(m.Matches, ComponentMatch{Component: runtimeComponents[c.GetComponent()], Installed: c.GetInstalled(), Fixed: c.GetFixed()})
		}
		out.Matches = append(out.Matches, m)
	}
	return out
}

func printable(s string) bool {
	return utf8.ValidString(s) && !hasControl(s)
}

// Container overrides introduced in NodeLink v1.11 (TASK-0508).
var containerSettings = []string{"tmpfs_size_mib", "tmpfs_exec", "pids", "dns_servers",
	"bridge_mtu", "chown_on_start", "console_lines_per_second", "console_backlog_lines"}

// Settings reserved for NodeLink v1.12 (TASK-0509).
var waveTwoNodeSettings = []string{"upload_limit_mib", "sftp_max_sessions_per_user_server",
	"sftp_max_authenticating_connections_per_ip", "sftp_key_only"}

// Settings of NodeLink v1.13: those of TASK-0511 and the daemon settings.
var waveThreeNodeSettings = []string{"pull_private_allowlist", "pull_plain_http", "pull_max_redirects",
	"backup_export_max_bytes", "backup_archive_digest", nodesettings.DaemonField}

// reportableNodeSettings are all names of
// NodeRuntimeReport.unsupported_node_settings.
var reportableNodeSettings = slices.Concat(containerSettings, waveTwoNodeSettings, waveThreeNodeSettings)

// UnsupportedNodeSettings returns the fields the node cannot apply. Only
// older contracts have a known answer without an active runtime report.
func (s *Service) UnsupportedNodeSettings(n Node) ([]string, bool) {
	if n.ContractVersion == nil {
		return nil, false
	}
	if !n.Current() {
		return slices.Clone(containerSettings), true
	}
	registry, ok := s.closer.(interface {
		UnsupportedNodeSettings(string, int64, int64) ([]string, bool)
	})
	if !ok || !n.Online(s.Now()) {
		return nil, false
	}
	return registry.UnsupportedNodeSettings(n.ID, n.Epoch, n.HelloSession)
}

// ValidateNodeRuntime checks a NodeRuntimeReport's bounds (S-07): at most
// 100 orphans with bounded, printable fields, and only distinct known names of
// locked fields and of unsupported settings. The host facts and the values in
// force only inform and never refuse the report (CheckHostFacts,
// nodesettings.CheckDaemonRows).
func ValidateNodeRuntime(r *daemonv1.NodeRuntimeReport) error {
	if len(r.GetOrphans()) > MaxOrphanContainers {
		return ErrInvalidRuntimeReport
	}
	for _, o := range r.GetOrphans() {
		if len(o.GetContainerId()) > maxContainerIDBytes || len(o.GetName()) > maxContainerName || len(o.GetServerId()) > maxOrphanServerID ||
			!printable(o.GetContainerId()) || !printable(o.GetName()) || !printable(o.GetServerId()) {
			return ErrInvalidRuntimeReport
		}
	}
	if !distinctNames(r.GetLockedFields(), lockable) || !distinctNames(r.GetUnsupportedNodeSettings(), reportableNodeSettings) {
		return ErrInvalidRuntimeReport
	}
	return validateAdvisories(r)
}

// distinctNames reports whether every name is one of known and none repeats.
func distinctNames(names, known []string) bool {
	if len(names) > len(known) {
		return false
	}
	for i, n := range names {
		if !slices.Contains(known, n) || slices.Contains(names[:i], n) {
			return false
		}
	}
	return true
}

// SetNodeRuntimeTx stores the node's latest NodeRuntimeReport (validated by
// the caller) in the caller's transaction, bound to the node's epoch.
func (s *Service) SetNodeRuntimeTx(ctx context.Context, tx pgx.Tx, nodeID string, r *daemonv1.NodeRuntimeReport) error {
	orphans := make([]OrphanContainer, 0, len(r.GetOrphans()))
	for _, o := range r.GetOrphans() {
		orphans = append(orphans, OrphanContainer{ContainerID: o.GetContainerId(), Name: o.GetName(), ServerID: o.GetServerId()})
	}
	raw, err := json.Marshal(orphans)
	if err != nil {
		return err
	}
	locked, legacy := []string{}, []string{}
	for i, f := range lockable {
		if !slices.Contains(r.GetLockedFields(), f) {
			continue
		}
		locked = append(locked, f)
		// The previous release reads only its own fields, from the node row.
		if i < legacyLockedFields && r.GetRemoteSettingsDisabled() {
			legacy = append(legacy, f)
		}
	}
	if err := nodesettings.SetReportTx(ctx, tx, nodeID, r, locked); err != nil {
		return err
	}
	addresses, swap, err := hostFactsOf(r)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET runtime_reported_at = $2, orphan_containers = $3, remote_settings_disabled = $4,
remote_settings_locked_fields = $5, io_weight_supported = $6, interface_addresses = $7, swap_accounting = $8 WHERE id = $1`,
		nodeID, s.clock.Now(), raw, r.GetRemoteSettingsDisabled(), legacy, r.GetIoWeightSupported(), addresses, swap); err != nil {
		return fmt.Errorf("infra: node runtime: %w", err)
	}
	return s.setAdvisoriesTx(ctx, tx, nodeID, advisoriesOf(r))
}

// setAdvisoriesTx stores the D54 part (nil clears it) and keeps the
// runtime_advisories entry of Node.checks current, so `halvo doctor` and
// the node page show the latest result without a new Hello (SPEC-0012
// D23, D54).
func (s *Service) setAdvisoriesTx(ctx context.Context, tx pgx.Tx, nodeID string, a *RuntimeAdvisories) error {
	var versions, matches []byte
	var list *string
	var issued *time.Time
	if a != nil {
		var err error
		if versions, err = json.Marshal(a.Versions); err != nil {
			return err
		}
		if matches, err = json.Marshal(a.Matches); err != nil {
			return err
		}
		list, issued = &a.List, a.IssuedAt
	}
	var rawChecks []byte
	if err := tx.QueryRow(ctx, `UPDATE infra.nodes SET runtime_versions = $2, runtime_advisories = $3, advisory_list = $4, advisories_issued_at = $5
WHERE id = $1 RETURNING checks`, nodeID, versions, matches, list, issued).Scan(&rawChecks); err != nil {
		return fmt.Errorf("infra: node advisories: %w", err)
	}
	if a == nil || rawChecks == nil {
		return nil
	}
	var checks []Check
	if json.Unmarshal(rawChecks, &checks) != nil {
		checks = nil // a malformed stored list is replaced; the next Hello restores the rest
	}
	entry := Check{ID: "runtime_advisories", Status: a.CheckStatus()}
	i := slices.IndexFunc(checks, func(c Check) bool { return c.ID == entry.ID })
	switch {
	case i >= 0 && checks[i].Equal(entry):
		return nil
	case i >= 0:
		checks[i] = entry
	case len(checks) < MaxChecks:
		checks = append(checks, entry)
	default:
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET checks = $2 WHERE id = $1`, nodeID, encodeJSON(checks)); err != nil {
		return fmt.Errorf("infra: node checks: %w", err)
	}
	return nil
}

// NodeRuntimeOf returns the node's stored runtime state.
func (s *Service) NodeRuntimeOf(ctx context.Context, dbtx db.DBTX, nodeID string) (NodeRuntime, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	var at, issued *time.Time
	var raw, versions, matches, addresses []byte
	var disabled, io *bool
	var locked []string
	var list, swap *string
	err := dbtx.QueryRow(ctx, `SELECT runtime_reported_at, orphan_containers, remote_settings_disabled, coalesce(d.locked_fields, remote_settings_locked_fields), io_weight_supported,
runtime_versions, runtime_advisories, advisory_list, advisories_issued_at, interface_addresses, swap_accounting
FROM infra.nodes n LEFT JOIN infra.node_daemon_settings d ON d.node_id = n.id WHERE n.id = $1`, nodeID).Scan(&at, &raw, &disabled, &locked, &io, &versions, &matches, &list, &issued, &addresses, &swap)
	if db.IsNoRows(err) {
		return NodeRuntime{}, ErrNodeNotFound
	}
	if err != nil {
		return NodeRuntime{}, fmt.Errorf("infra: node runtime: %w", err)
	}
	if at == nil {
		return NodeRuntime{}, nil
	}
	out := NodeRuntime{Reported: true, Orphans: []OrphanContainer{}, LockedFields: []string{}, LockedDaemonFields: []string{}}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out.Orphans); err != nil {
			return NodeRuntime{}, fmt.Errorf("infra: node orphans: %w", err)
		}
	}
	if disabled != nil {
		out.RemoteSettingsDisabled = *disabled
	}
	if io != nil {
		out.IOWeightSupported = *io
	}
	for _, f := range locked {
		if daemonsettings.IsField(f) {
			out.LockedDaemonFields = append(out.LockedDaemonFields, f)
		} else {
			out.LockedFields = append(out.LockedFields, f)
		}
	}
	if len(addresses) > 0 {
		if err := json.Unmarshal(addresses, &out.InterfaceAddresses); err != nil {
			return NodeRuntime{}, fmt.Errorf("infra: node interface addresses: %w", err)
		}
	}
	if swap != nil {
		out.SwapAccounting = *swap
	}
	if list != nil {
		if issued != nil {
			u := issued.UTC()
			issued = &u
		}
		a := &RuntimeAdvisories{List: *list, IssuedAt: issued, Matches: []AdvisoryMatch{}}
		if err := json.Unmarshal(versions, &a.Versions); err != nil {
			return NodeRuntime{}, fmt.Errorf("infra: node runtime versions: %w", err)
		}
		if err := json.Unmarshal(matches, &a.Matches); err != nil {
			return NodeRuntime{}, fmt.Errorf("infra: node advisories: %w", err)
		}
		out.Advisories = a
	}
	return out, nil
}
