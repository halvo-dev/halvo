package platform

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/advisory"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/shared/logredact"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Bounds of the diagnostics bundle (S-07). With them and those of the log tail
// it stays below the 1 MiB of node_link.proto (TestDiagnosticsFitTheirBound),
// so the log never has to be cut to fit.
const (
	maxBundleContainers = 500
	bundlePart          = 15 * time.Second // each question to Docker
)

// diagnostics collects the text that an admin of the node may hand to somebody
// else (CollectDiagnostics, SPEC-0010 D58, S-13).
//
// It is built from an allowlist: every line below is written on purpose, from
// a number, a boolean, a word of Halvo's own code, or a text that has to match
// a narrow grammar. Free text never gets in, neither an error nor the detail
// of a check. Environment variables, server variables, container labels,
// console output and file names are not even read. What was left out is named
// in the bundle and in its result, without its value.
//
// The text exists in memory only.
type diagnostics struct {
	config config.Config
	// live returns the values in force for each bundle; nil keeps config.
	live  func() liveSettings
	panel enroll.State
	// The sources; each may fail, and then its part says so.
	versions   func(context.Context) advisory.Versions
	checks     func(context.Context) []doctor.Check
	settings   func(context.Context) (*daemonv1.NodeSettings, error)
	containers func(context.Context) ([]docker.ContainerSummary, int, error)
	addresses  func() []*daemonv1.InterfaceAddress
	log        *logTail
}

// bundle is the text while it is written, and what was left out of it.
type bundle struct {
	strings.Builder
	redacted map[string]bool
}

func (b *bundle) section(title string) { b.line("\n== %s ==", title) }

// line writes a line. Its arguments are constants, numbers and values that
// passed one of the checks below.
func (b *bundle) line(format string, args ...any) {
	_, _ = fmt.Fprintf(b, format+"\n", args...) // a strings.Builder never fails
}

// withheld marks name as redacted and returns the text for its value.
func (b *bundle) withheld(name string) string {
	b.redacted[name] = true
	return logredact.Redacted
}

// checked returns value if it matches; name is what it is redacted as.
func (b *bundle) checked(name, value string, grammar *regexp.Regexp) string {
	switch {
	case value == "" || value == "unknown":
		return "unknown"
	case grammar.MatchString(value):
		return value
	}
	return b.withheld(name)
}

// choice says whether a setting has its default. It does not show another
// value, because that is free text of the operator.
func (b *bundle) choice(name, value, standard string) string {
	switch value {
	case standard:
		return "default"
	case "":
		return "not set"
	}
	return "custom " + b.withheld(name)
}

// count shows how many entries a list has.
func (b *bundle) count(name string, n int) string {
	if n == 0 {
		return "none"
	}
	return strconv.Itoa(n) + " " + b.withheld(name)
}

// list is count for a list that has a default.
func (b *bundle) list(name string, value, standard []string) string {
	if slices.Equal(value, standard) {
		return "default"
	}
	return b.count(name, len(value))
}

func (b *bundle) present(name string, set bool) string {
	if !set {
		return "not set"
	}
	return "set " + b.withheld(name)
}

var (
	checkID        = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	containerID    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	containerName  = regexp.MustCompile(`^halvo-[a-z0-9_-]{1,120}$`)
	containerState = regexp.MustCompile(`^(created|running|paused|restarting|removing|exited|dead)$`)
	imageID        = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	hostName       = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252}[A-Za-z0-9])?$`)
	interfaceName  = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,15}$`)
	buildCommit    = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

// collect writes the bundle and returns the names of what it left out.
func (d *diagnostics) collect(ctx context.Context, options *daemonv1.CollectDiagnostics) (string, []string) {
	if d.live != nil {
		current := *d
		current.config = d.live().Config
		d = &current
	}
	b := &bundle{redacted: map[string]bool{}}
	b.line("Halvo node diagnostics")
	b.line("collected: %s", time.Now().UTC().Format(time.RFC3339))
	b.line("node: %s", d.nodeID(b))
	b.line("%s stands for a value that was left out.", logredact.Redacted)
	d.writeVersions(ctx, b)
	d.writeChecks(ctx, b)
	d.writeEndpoints(b, options.GetIncludeEndpoints())
	d.writeConfig(b)
	d.writeSettings(ctx, b)
	d.writeContainers(ctx, b)
	if options.GetIncludeLogs() {
		d.writeLog(b, int(options.GetLogLines()))
	}
	// A second look for the shapes of credentials, should one ever pass the
	// allowlist.
	text := logredact.New().String(b.String())
	if text != b.String() {
		b.redacted["credentials"] = true
	}
	names := make([]string, 0, len(b.redacted))
	for name := range b.redacted {
		names = append(names, name)
	}
	slices.Sort(names)
	return text, names
}

func (d *diagnostics) nodeID(b *bundle) string {
	if halvoID(d.panel.NodeID) {
		return d.panel.NodeID
	}
	return b.withheld("node_id")
}

func (d *diagnostics) writeVersions(ctx context.Context, b *bundle) {
	b.section("Versions")
	v := CurrentVersion()
	b.line("halvod: %s", b.checked("versions", v.Version, versionText))
	b.line("commit: %s", b.checked("versions", v.Commit, buildCommit))
	b.line("nodelink: %s", b.checked("versions", v.ContractVersion, versionText))
	b.line("platform: %s/%s", v.OS, v.Arch)
	ctx, cancel := context.WithTimeout(ctx, bundlePart)
	defer cancel()
	host := d.versions(ctx)
	b.line("docker: %s", b.checked("versions", host.Docker, versionText))
	b.line("containerd: %s", b.checked("versions", host.Containerd, versionText))
	b.line("runc: %s", b.checked("versions", host.Runc, versionText))
	b.line("kernel: %s", b.checked("versions", host.Kernel, versionText))
}

// writeChecks shows the checks of halvod doctor without their texts, which can
// name paths, servers and foreign containers.
func (d *diagnostics) writeChecks(ctx context.Context, b *bundle) {
	b.section("Checks")
	ctx, cancel := context.WithTimeout(ctx, bundlePart)
	defer cancel()
	for _, c := range d.checks(ctx) {
		status := c.Status
		if status != doctor.OK && status != doctor.Warning && status != doctor.Failed {
			status = "unknown"
		}
		b.line("%s: %s", b.checked("check_details", c.ID, checkID), status)
		if c.Status != doctor.OK && c.Detail != "" {
			b.withheld("check_details")
		}
		for _, port := range c.FirewallBlockedPorts {
			b.line("  blocked port: %d", port)
		}
	}
	if b.redacted["check_details"] {
		b.line("The details are on the node: halvod doctor")
	}
}

func (d *diagnostics) writeEndpoints(b *bundle, include bool) {
	b.section("Endpoints")
	if !include {
		b.line("panel: %s", b.withheld("panel_url"))
		b.line("node addresses: %s", b.withheld("node_addresses"))
		return
	}
	b.line("panel: %s", origin(b, d.panel.PanelOrigin))
	b.line("listen: %s", listener(b, d.config.Listen))
	if d.config.SftpListen != "" {
		b.line("sftp_listen: %s", listener(b, d.config.SftpListen))
	}
	if d.config.TLSACMEDomain != "" {
		b.line("tls_acme_domain: %s", b.checked("node_addresses", d.config.TLSACMEDomain, hostName))
	}
	for _, p := range []netip.Prefix{d.config.BridgeIPv4, d.config.BridgeIPv6} {
		if p.IsValid() {
			b.line("bridge: %s", p)
		}
	}
	addresses := d.addresses()
	for _, a := range addresses[:min(len(addresses), maxInterfaceAddresses)] {
		addr, err := netip.ParseAddr(a.GetAddress())
		if err != nil || addr.Zone() != "" {
			b.withheld("node_addresses")
			continue
		}
		b.line("%s: %s", b.checked("node_addresses", a.GetInterface(), interfaceName), addr)
	}
}

// origin is the scheme and host of a URL, never its user, path or query.
func origin(b *bundle, raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" {
		return b.withheld("panel_url")
	}
	host := strings.Trim(u.Hostname(), "[]")
	if _, err = netip.ParseAddr(host); err != nil && !hostName.MatchString(host) {
		return b.withheld("panel_url")
	}
	return u.Scheme + "://" + u.Host
}

// listener is the address and port of a listener.
func listener(b *bundle, address string) string {
	if port, ok := strings.CutPrefix(address, ":"); ok {
		if n, err := strconv.ParseUint(port, 10, 16); err == nil {
			return ":" + strconv.FormatUint(n, 10)
		}
	}
	if ap, err := netip.ParseAddrPort(address); err == nil {
		return ap.String()
	}
	return b.withheld("node_addresses")
}

// writeConfig shows the flags of halvod run, but no path, URL, image name or
// other text of the operator.
func (d *diagnostics) writeConfig(b *bundle) {
	c := d.config
	b.section("Configuration")
	b.line("dev: %t", c.Dev)
	b.line("state_dir: %s", b.choice("state_dir", c.StateDir, config.DefaultStateDir))
	b.line("servers_dir: %s", b.choice("servers_dir", c.ServersDir, config.DefaultStateDir+"/servers"))
	b.line("backups_dir: %s", b.choice("backups_dir", c.BackupsDir, config.DefaultStateDir+"/backups"))
	b.line("install_log_dir: %s", b.choice("install_log_dir", c.InstallLogDir, config.DefaultStateDir+"/install-logs"))
	b.line("update_dir: %s", b.choice("update_dir", c.UpdateDir, config.DefaultUpdateDir))
	b.line("log_file: %s", b.choice("log_file", c.LogFile, ""))
	b.line("log_level: %s", c.LogLevel)
	b.line("sftp: %t", c.SftpListen != "")
	b.line("certificate: %s", certificateSource(c))
	b.line("container_uid: %d", c.UID)
	b.line("container_gid: %d", c.GID)
	b.line("allowed_images: %s", b.count("allowed_images", len(c.Images)))
	b.line("allowed_image_prefixes: %s", b.list("allowed_image_prefixes", c.ImagePrefixes, image.DefaultPrefixes()))
	b.line("registry_auth: %s", b.present("registry_auth", c.RegistryAuth != nil))
	b.line("image_max_compressed_bytes: %d", c.ImageMaxCompressed)
	b.line("container_log_max_bytes: %d", c.LogBytes)
	b.line("container_log_max_files: %d", c.LogMaxFile)
	b.line("disk_reserve_bytes: %d", c.DiskReserve)
	b.line("disk_check_interval: %s", c.DiskCheckInterval)
	b.line("installer_memory_bytes: %d", c.InstallerMemory)
	b.line("project_ids: %d-%d", c.ProjectFirstID, c.ProjectLastID)
	b.line("cpu_burst: %t", c.CPUBurst)
	b.line("repair_max_entries: %d", c.RepairMaxEntries)
	b.line("repair_max_duration: %s", c.RepairMaxDuration)
	b.line("mount_roots: %s", b.count("mount_roots", len(c.MountRoots)))
	b.line("mount_owner_uids: %s", b.count("mount_owner_uids", len(c.MountOwners)))
	b.line("macvlan_parent: %s", b.present("macvlan_parent", c.MacvlanParent != ""))
	b.line("release_url: %s", b.choice("release_url", c.ReleaseURL, config.DefaultReleaseURL))
	b.line("self_update: %t", !c.SelfUpdateDisabled)
	b.line("timezone: %s", b.present("timezone", c.Timezone != ""))
	b.line("remote_settings: %t", !c.NoRemoteSettings)
	b.line("remote_download: %t", !c.NoRemoteDownload)
	b.line("search_skip: %s", b.list("search_skip", c.SearchSkip, fs.DefaultSearchSkip()))
	b.line("pull_timeout: %s", c.PullTimeout)
	b.line("pull_max_bytes: %d", c.PullMaxBytes)
}

func certificateSource(c config.Config) string {
	switch {
	case c.TLSACMEDomain != "":
		return "acme"
	case c.TLSCert != "":
		return "file"
	}
	return "none"
}

// shownSettings are the numbers, switches and choices of NodeSettings that the
// bundle shows, and countedSettings the lists and blocks of which it only says
// that they exist. TestDiagnosticsKnowEveryNodeSetting asks for each new field.
var (
	shownSettings = []protoreflect.Name{
		"settings_revision", "disk_overallocation_percent", "memory_overallocation_percent", "reserved_shared_cores", "memory_reserve_mib",
		"backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes", "backup_export_max_bytes", "backup_archive_digest",
		"sftp_read_only", "sftp_key_only", "sftp_max_sessions_per_user_server", "sftp_max_authenticating_connections_per_ip",
		"pull_disabled", "pull_plain_http", "pull_max_redirects", "upload_limit_mib", "editor_max_bytes", "tmpfs_size_mib", "tmpfs_exec", "pids", "bridge_mtu",
		"chown_on_start", "console_lines_per_second", "console_backlog_lines",
	}
	countedSettings = []protoreflect.Name{"container_access", "protected_tuples", "macvlan", "panel_origins", "dns_servers", "pull_private_allowlist", "daemon"}
)

func (d *diagnostics) writeSettings(ctx context.Context, b *bundle) {
	b.section("Node settings")
	s, err := d.settings(ctx)
	if err != nil || s == nil {
		b.line("not available")
		return
	}
	m := s.ProtoReflect()
	fields := m.Descriptor().Fields()
	for _, name := range shownSettings {
		f := fields.ByName(name)
		switch value := m.Get(f); {
		case f.HasPresence() && !m.Has(f):
			b.line("%s: not set", name)
		case f.Kind() == protoreflect.BoolKind:
			b.line("%s: %t", name, value.Bool())
		case f.Kind() == protoreflect.Uint32Kind, f.Kind() == protoreflect.Uint64Kind:
			b.line("%s: %d", name, value.Uint())
		case f.Kind() == protoreflect.EnumKind:
			b.line("%s: %d", name, value.Enum())
		}
	}
	for _, name := range countedSettings {
		if f := fields.ByName(name); f.IsList() {
			b.line("%s: %s", name, b.count(string(name), m.Get(f).List().Len()))
		} else {
			b.line("%s: %s", name, b.present(string(name), m.Has(f)))
		}
	}
}

func (d *diagnostics) writeContainers(ctx context.Context, b *bundle) {
	b.section("Containers")
	ctx, cancel := context.WithTimeout(ctx, bundlePart)
	defer cancel()
	list, others, err := d.containers(ctx)
	if err != nil {
		b.line("not available")
		return
	}
	for _, c := range list[:min(len(list), maxBundleContainers)] {
		id := b.checked("container_names", c.ID, containerID)
		b.line("%s %s %s image=%s created=%s", id[:min(len(id), 12)], b.checked("container_names", c.Name, containerName),
			b.checked("container_states", c.State, containerState), imageName(b, c.Image), c.Created.UTC().Format(time.RFC3339))
	}
	if more := len(list) - maxBundleContainers; more > 0 {
		b.line("and %d more", more)
	}
	b.line("containers of other software: %d", others)
}

func imageName(b *bundle, name string) string {
	if imageID.MatchString(name) {
		return name
	}
	if ref, err := image.Parse(name); err == nil {
		return ref.String()
	}
	return b.withheld("image_names")
}

func (d *diagnostics) writeLog(b *bundle, lines int) {
	b.section("Log")
	b.line("The tail goes back to the start of the daemon at most; the whole log is on the node.")
	for _, line := range d.log.last(lines) {
		if strings.Contains(line, logredact.Redacted) {
			b.withheld("log_values")
		}
		b.line("%s", line)
	}
}

// newDiagnostics is the bundle of a running daemon.
func newDiagnostics(live func() liveSettings, panel enroll.State, rt *docker.Runtime, kernel string, settings func(context.Context) (*daemonv1.NodeSettings, error), checks func(context.Context) []doctor.Check, log *logTail) *diagnostics {
	return &diagnostics{
		live: live, panel: panel, settings: settings, checks: checks, containers: rt.Containers, addresses: nodeAddresses, log: log,
		versions: func(ctx context.Context) advisory.Versions { return runtimeVersions(ctx, rt, kernel) },
	}
}

// nodeAddresses are the addresses that the node reports to the panel.
func nodeAddresses() []*daemonv1.InterfaceAddress {
	list, err := hostInterfaces()
	if err != nil {
		return nil
	}
	return interfaceAddresses(list)
}
