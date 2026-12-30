package runtime

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
	"github.com/halvo/halvo/internal/daemon/egg/template"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Limits of SPEC-0002 § Limits enforced by the daemon policy.
const (
	MaxArgv            = 64
	MaxEnvironmentKeys = 64
	MaxEnvironment     = 128 << 10
	MaxValueBytes      = 4096
	MaxConfigFiles     = 32
	MaxEditsPerFile    = 128
	MaxEdits           = 512
	MaxScript          = 256 << 10
	MaxSpecBytes       = 1 << 20
)

var environmentKey = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

// Policy is local authority, independent of the panel's desired
// configuration (D24, T-P04): the trusted image set, the program rule, the
// environment rules and the template grammar.
type Policy struct{ Images *image.Set }

// Validate rejects unsafe or unsupported specs before any runtime effect.
// Templates fail with template_invalid and untrusted images with image_not_allowed.
func (p Policy) Validate(s *daemonv1.ServerSpec) error {
	if s == nil || !ids.Valid(ids.Server, s.GetServerId()) || s.GetGeneration() == 0 || proto.Size(s) > MaxSpecBytes {
		return Failure("validation_failed")
	}
	if p.Images == nil || !p.Images.Allowed(s.GetImage()) {
		return Failure("image_not_allowed")
	}
	if err := validateEnvironment(s); err != nil {
		return err
	}
	if err := validateStartup(s); err != nil {
		return err
	}
	l := s.GetLimits()
	if l == nil || l.GetMemoryBytes() < 128<<20 || l.GetMemoryBytes() > resources.MaxMemoryMiB<<20 || l.GetCpuPercent() < resources.MinCPUPercent || l.GetCpuPercent() > resources.MaxCPUPercent || l.GetDiskBytes() < 256<<20 || l.GetDiskBytes() > 1048576<<20 {
		return Failure("validation_failed")
	}
	if l.GetSwapMib() < -1 || l.GetSwapMib() > resources.MaxSwapMiB || l.GetPids() > 32768 ||
		(s.TmpfsSizeMib != nil && (s.GetTmpfsSizeMib() < 1 || s.GetTmpfsSizeMib() > 4096)) ||
		!validDockerLabels(s.GetDockerLabels()) {
		return Failure("validation_failed")
	}
	// SPEC-0004: runtime, JVM settings, CPU placement and unlimited flags
	// (D14, D20, D23, D40, D53, D59; T-P04).
	if err := resources.ValidateSpec(s); err != nil {
		return Failure("validation_failed")
	}
	if s.GetStartupTimeoutSeconds() < 1 || s.GetStartupTimeoutSeconds() > 600 || s.GetStopTimeoutSeconds() < 1 || s.GetStopTimeoutSeconds() > 600 {
		return Failure("validation_failed")
	}
	if s.GetContainerPort() < 1024 || s.GetContainerPort() > 65535 {
		return Failure("validation_failed")
	}
	if err := validatePorts(s); err != nil {
		return err
	}
	// SPEC-0014 D15, D36: the egg file denylist is compiled here once so a
	// spec the fs matcher refuses (over 256 patterns, a pattern over 512
	// bytes, NUL, a line break, over fs.MaxDenylistSegments) never becomes
	// the server's spec.
	if _, err := fs.CompileDenylist(s.GetFileDenylist()); err != nil {
		return Failure("validation_failed")
	}
	if err := ValidateNetwork(s); err != nil {
		return err
	}
	if err := validateMounts(s); err != nil {
		return err
	}
	// SPEC-0014 D23, D49: io_weight is 0 (the default 500) or 10–1000.
	if w := s.GetIoWeight(); w != 0 && (w < 10 || w > 1000) {
		return Failure("validation_failed")
	}
	// S-07: one bound for all patterns of the egg.
	var patterns configfile.Patterns
	if err := validateStarted(s, &patterns); err != nil {
		return err
	}
	switch method := s.GetStop().GetMethod().(type) {
	case *daemonv1.StopMethod_StdinCommand:
		if !ValidLine(method.StdinCommand) {
			return Failure("validation_failed")
		}
	case *daemonv1.StopMethod_Signal:
		switch method.Signal {
		case daemonv1.StopSignal_STOP_SIGNAL_SIGTERM, daemonv1.StopSignal_STOP_SIGNAL_SIGINT,
			daemonv1.StopSignal_STOP_SIGNAL_SIGABRT, daemonv1.StopSignal_STOP_SIGNAL_SIGKILL:
		default:
			return Failure("validation_failed")
		}
	case *daemonv1.StopMethod_Native: // no parameters
	default:
		return Failure("validation_failed")
	}
	if err := validateConfigFiles(s, &patterns); err != nil {
		return err
	}
	return p.validateInstall(s)
}

// ValidateNew is Validate for a spec from the panel that replaces held (nil:
// none). A started pattern beyond the panel's limit of one pattern is refused
// unless held has it: servers of an egg from before that limit go on (S-07).
func (p Policy) ValidateNew(s, held *daemonv1.ServerSpec) error {
	if err := p.Validate(s); err != nil {
		return err
	}
	for _, re := range s.GetStarted().GetRegexes() {
		if !slices.Contains(held.GetStarted().GetRegexes(), re) && configfile.TooLarge(re) {
			return Failure("validation_failed")
		}
	}
	return nil
}

// ShellMode reports a spec whose egg runs in shell mode (SPEC-0002 D63).
func ShellMode(s *daemonv1.ServerSpec) bool {
	return s.GetStartupMode() == daemonv1.StartupMode_STARTUP_MODE_SHELL
}

// WritableInstaller reports an installer in package mode (SPEC-0002 D68).
func WritableInstaller(in *daemonv1.InstallSpec) bool {
	return in.GetRootfs() == daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE
}

// validateStartup checks the startup of either mode (SPEC-0002 D72). A panel
// of an older contract sends no mode, which reads as argv; a mode that this
// daemon does not know is refused. Neither mode is a fallback for the other.
func validateStartup(s *daemonv1.ServerSpec) error {
	argv := s.GetStartupArgv()
	switch s.GetStartupMode() {
	case daemonv1.StartupMode_STARTUP_MODE_UNSPECIFIED, daemonv1.StartupMode_STARTUP_MODE_ARGV:
	case daemonv1.StartupMode_STARTUP_MODE_SHELL:
		if !ShellLineAllowed(argv) || s.GetRuntime() != daemonv1.EggRuntime_EGG_RUNTIME_NONE || shellSensitive(s.GetEnvironment()) {
			return Failure("validation_failed")
		}
		if err := template.ValidateShell(argv[0], s.GetEnvironment()); err != nil {
			return Failure(template.Code)
		}
		return nil
	default:
		return Failure("validation_failed")
	}
	if len(argv) < 1 || len(argv) > MaxArgv || !ProgramAllowed(argv) {
		return Failure("validation_failed")
	}
	runtimeName := ""
	if resources.IsJVM(s) {
		runtimeName = template.RuntimeJVM
	}
	// The splice placement of SPEC-0004 egg rules 11 and 12 and every other
	// element's grammar (D20).
	if err := template.ValidateStartup(argv, s.GetEnvironment(), runtimeName); err != nil {
		return Failure(template.Code)
	}
	return nil
}

// ShellLineAllowed is the program rule of shell mode, on the template and on
// the rendered line alike: exactly one non-empty line of UTF-8 text without
// control characters other than tabs (D63, D67).
func ShellLineAllowed(argv []string) bool {
	return len(argv) == 1 && strings.Trim(argv[0], " \t") != "" && utf8.ValidString(argv[0]) && !hasControl(strings.ReplaceAll(argv[0], "\t", " "))
}

// shellSensitive reports a variable that changes how a shell starts or
// expands (D66): the image's shell in shell mode and the install script's
// tools in package mode would obey it.
func shellSensitive(env map[string]string) bool {
	for _, name := range egg.ShellReservedEnv() {
		if _, ok := env[name]; ok {
			return true
		}
	}
	return false
}

// unsupportedNodeSettings names the NodeSettings overrides this build cannot
// apply. It is empty since TASK-0560; a field that arrives with a new contract
// before its implementation goes here.
var unsupportedNodeSettings []string

// UnsupportedNodeSettings lists the overrides this build cannot apply.
// The same list drives filtering and every NodeRuntimeReport (TASK-0508).
func UnsupportedNodeSettings() []string { return slices.Clone(unsupportedNodeSettings) }

// SupportedNodeSettings leaves the caller's snapshot intact. Zero values
// select today's defaults. Keep the revision and all supported settings,
// including protection and access changes, even when overrides are refused.
func SupportedNodeSettings(s *daemonv1.NodeSettings) *daemonv1.NodeSettings {
	return withoutNodeSettings(s, unsupportedNodeSettings)
}

// withoutNodeSettings returns s with the named fields cleared, as a copy if
// one of them was set.
func withoutNodeSettings(s *daemonv1.NodeSettings, names []string) *daemonv1.NodeSettings {
	if s == nil {
		return nil
	}
	out := s
	fields := s.ProtoReflect().Descriptor().Fields()
	for _, name := range names {
		field := fields.ByName(protoreflect.Name(name))
		if s.ProtoReflect().Has(field) {
			if out == s {
				out = proto.CloneOf(s)
			}
			out.ProtoReflect().Clear(field)
		}
	}
	return out
}

func validDockerLabels(labels map[string]string) bool {
	if len(labels) > 32 {
		return false
	}
	for key, value := range labels {
		if len(key) == 0 || len(key) > 128 || len(value) > 256 ||
			strings.HasPrefix(key, "halvo.") || strings.HasPrefix(key, "com.docker.") ||
			strings.HasPrefix(key, "io.containerd.") || strings.HasPrefix(key, "org.opencontainers.") {
			return false
		}
	}
	return true
}

// ValidContainerDefaults checks the numeric NodeSettings knobs for game
// containers. Zero asks for the built-in default.
func ValidContainerDefaults(s *daemonv1.NodeSettings) bool {
	mtu := s.GetBridgeMtu()
	return s.GetTmpfsSizeMib() <= 4096 && s.GetPids() <= 32768 &&
		(mtu == 0 || mtu >= 1280 && mtu <= 65535)
}

// validateEnvironment: egg variable names follow the variable pattern, are
// not reserved, values are ≤ 4 KiB UTF-8 without control characters (D19);
// ≤ 64 keys and 128 KiB with the base environment.
func validateEnvironment(s *daemonv1.ServerSpec) error {
	env := s.GetEnvironment()
	if len(env) > MaxEnvironmentKeys {
		return Failure("validation_failed")
	}
	reserved := egg.ReservedEnv()
	total := 0
	for key, value := range env {
		if !environmentKey.MatchString(key) || slices.Contains(reserved, key) || len(value) > MaxValueBytes || !utf8.ValidString(value) || hasControl(value) {
			return Failure("validation_failed")
		}
		total += len(key) + len(value) + 2
	}
	if total > MaxEnvironment-1024 {
		return Failure("validation_failed")
	}
	redacted := s.GetRedactedVariables()
	if len(redacted) > MaxEnvironmentKeys {
		return Failure("validation_failed")
	}
	for _, key := range redacted {
		if _, ok := env[key]; !ok {
			return Failure("validation_failed")
		}
	}
	return nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// IsMacvlan reports a spec in network mode MACVLAN (SPEC-0013 D1).
func IsMacvlan(s *daemonv1.ServerSpec) bool {
	return s.GetNetwork().GetMode() == daemonv1.NetworkMode_NETWORK_MODE_MACVLAN
}

// IsHost reports a spec in network mode HOST (SPEC-0017 D3).
func IsHost(s *daemonv1.ServerSpec) bool {
	return s.GetNetwork().GetMode() == daemonv1.NetworkMode_NETWORK_MODE_HOST
}

// IsCustom reports a spec in network mode CUSTOM (SPEC-0017 D4).
func IsCustom(s *daemonv1.ServerSpec) bool {
	return s.GetNetwork().GetMode() == daemonv1.NetworkMode_NETWORK_MODE_CUSTOM
}

// OffBridge reports a spec whose server is not on the Halvo bridge: a guard of
// its own has to be in place before it starts.
func OffBridge(s *daemonv1.ServerSpec) bool { return IsMacvlan(s) || IsHost(s) || IsCustom(s) }

// Endpoint is the address and port the game binds, in SERVER_IP and SERVER_PORT
// and in the template keys server.ip and server.container_port. In network mode
// HOST nothing is mapped, so they are those of the primary allocation; without
// one, and in every other mode, they are the wildcard and container_port.
func Endpoint(s *daemonv1.ServerSpec) (ip string, port uint32) {
	if IsHost(s) {
		for _, p := range s.GetPorts() {
			if p.GetPrimary() {
				return p.GetHostIp(), p.GetHostPort()
			}
		}
	}
	return "0.0.0.0", s.GetContainerPort()
}

// ValidateNetwork is the configuration-free part of ServerSpec.network
// (SPEC-0013 D1, D3, D32(2); SPEC-0017 D3, D4; fail closed): an unknown mode
// and fields that do not belong to the mode are validation_failed. BRIDGE and
// HOST have no address, only CUSTOM has a network name, and only BRIDGE an
// egress address. MACVLAN has a canonical IPv4 address and gateway and no
// ports; CUSTOM either that or neither address, depending on the driver of the
// network. Whether the node offers the mode, the network and the address is
// decided at the start (macvlan_unavailable, network_mode_unavailable, T-P04).
func ValidateNetwork(s *daemonv1.ServerSpec) error {
	n := s.GetNetwork()
	mode := n.GetMode()
	addressed := n.GetAddressV4() != "" || n.GetGateway() != ""
	switch mode {
	case daemonv1.NetworkMode_NETWORK_MODE_UNSPECIFIED, daemonv1.NetworkMode_NETWORK_MODE_BRIDGE:
		if addressed || n.GetNetworkName() != "" {
			return Failure("validation_failed")
		}
		return nil
	case daemonv1.NetworkMode_NETWORK_MODE_HOST:
		if addressed || n.GetNetworkName() != "" || s.GetEgressIp() != "" {
			return Failure("validation_failed")
		}
		return nil
	case daemonv1.NetworkMode_NETWORK_MODE_CUSTOM:
		if !network.ValidCustomName(n.GetNetworkName()) || s.GetEgressIp() != "" {
			return Failure("validation_failed")
		}
		if !addressed {
			return nil
		}
	case daemonv1.NetworkMode_NETWORK_MODE_MACVLAN:
		if n.GetNetworkName() != "" {
			return Failure("validation_failed")
		}
	default:
		return Failure("validation_failed")
	}
	if len(s.GetPorts()) > 0 || s.GetEgressIp() != "" {
		return Failure("validation_failed")
	}
	for _, text := range []string{n.GetAddressV4(), n.GetGateway()} {
		a, err := netip.ParseAddr(text)
		if err != nil || !a.Is4() || a.String() != text || !a.IsGlobalUnicast() {
			return Failure("validation_failed")
		}
	}
	if n.GetAddressV4() == n.GetGateway() {
		return Failure("validation_failed")
	}
	return nil
}

// MaxMounts bounds ServerSpec.mounts (SPEC-0011 D19).
const MaxMounts = 32

// validateMounts is the structural part of SPEC-0011 D19: at most 32
// entries with valid, distinct mount IDs; a spec beyond that is refused.
// The path rules (D16, D31–D34) are checked at every start by the mount
// stager, which skips a failing entry and reports it in skipped_mounts.
func validateMounts(s *daemonv1.ServerSpec) error {
	if len(s.GetMounts()) > MaxMounts {
		return Failure("validation_failed")
	}
	seen := make(map[string]bool, len(s.GetMounts()))
	for _, m := range s.GetMounts() {
		if m == nil || !ids.Valid(ids.Mount, m.GetMountId()) || seen[m.GetMountId()] {
			return Failure("validation_failed")
		}
		seen[m.GetMountId()] = true
	}
	return nil
}

// validatePorts is the configuration-free part of SPEC-0005 D12 on the
// spec itself: the bindings and the egress address are well-formed and the
// primary maps to container_port (D6). The daemon's own ports and the
// bridge's IPv6 are checked by ValidateBindings on the start path.
func validatePorts(s *daemonv1.ServerSpec) error {
	b, err := ValidateBindings(s.GetPorts(), nil, true)
	if err != nil {
		return err
	}
	for _, p := range b {
		if p.Primary && uint32(p.ContainerPort) != s.GetContainerPort() {
			return Failure("validation_failed")
		}
	}
	_, err = ValidateEgress(s.GetEgressIp(), b, true)
	return err
}

func validateStarted(s *daemonv1.ServerSpec, patterns *configfile.Patterns) error {
	d := s.GetStarted()
	if d == nil || s.GetStartedPattern() != "" {
		return Failure("validation_failed")
	}
	if len(d.GetSubstrings()) > 8 || len(d.GetRegexes()) > 8 || len(d.GetSubstrings())+len(d.GetRegexes()) == 0 {
		return Failure("validation_failed")
	}
	for _, sub := range d.GetSubstrings() {
		if len(sub) < 1 || len(sub) > 1024 || !utf8.ValidString(sub) {
			return Failure("validation_failed")
		}
	}
	for _, re := range d.GetRegexes() {
		if len(re) < 1 || len(re) > 1024 || !utf8.ValidString(re) {
			return Failure("validation_failed")
		}
		if patterns.Check(re) != nil {
			return Failure("validation_failed")
		}
	}
	return nil
}

// validConfigPath checks the path of a config file, or with path_template the
// text around its placeholders (S-12).
func validConfigPath(f *daemonv1.ConfigFile) bool {
	if f.GetPathTemplate() {
		return configfile.ValidPathTemplate(f.GetPath())
	}
	return configfile.ValidPath(f.GetPath())
}

// UnknownConfigParser reports a parser value this daemon has no editor for
// (SPEC-0014 D56): the file is skipped at the start with the warning
// config_patch_failed instead of failing the spec. UNSPECIFIED is never
// unknown; it stays validation_failed.
func UnknownConfigParser(p daemonv1.ConfigParser) bool {
	_, ok := ConfigParser(p)
	return !ok && p != daemonv1.ConfigParser_CONFIG_PARSER_UNSPECIFIED
}

// ConfigParser maps the contract enum; UNSPECIFIED and unknown values fail.
func ConfigParser(p daemonv1.ConfigParser) (configfile.Parser, bool) {
	switch p {
	case daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES:
		return configfile.Properties, true
	case daemonv1.ConfigParser_CONFIG_PARSER_FILE:
		return configfile.File, true
	case daemonv1.ConfigParser_CONFIG_PARSER_JSON:
		return configfile.JSON, true
	case daemonv1.ConfigParser_CONFIG_PARSER_YAML:
		return configfile.YAML, true
	case daemonv1.ConfigParser_CONFIG_PARSER_INI:
		// SPEC-0014 D58: TASK-0134's bounded editors.
		return configfile.INI, true
	case daemonv1.ConfigParser_CONFIG_PARSER_XML:
		return configfile.XML, true
	case daemonv1.ConfigParser_CONFIG_PARSER_TOML:
		return configfile.TOML, true
	}
	return 0, false
}

// ConfigValueType maps the contract enum; UNSPECIFIED and unknown values fail.
func ConfigValueType(t daemonv1.ConfigValueType) (configfile.ValueType, bool) {
	switch t {
	case daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_STRING:
		return configfile.TypeString, true
	case daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_INTEGER:
		return configfile.TypeInteger, true
	case daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_BOOLEAN:
		return configfile.TypeBoolean, true
	case daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO:
		return configfile.TypeAuto, true
	}
	return 0, false
}

func validateConfigFiles(s *daemonv1.ServerSpec, patterns *configfile.Patterns) error {
	files := s.GetConfigFiles()
	if len(files) > MaxConfigFiles {
		return Failure("validation_failed")
	}
	seen := map[string]bool{}
	edits := 0
	for _, f := range files {
		parser, ok := ConfigParser(f.GetParser())
		// D56: a parser this daemon does not know is skipped at the start;
		// the rest of the entry is bounded as for every other parser.
		unknown := UnknownConfigParser(f.GetParser())
		if (!ok && !unknown) || !validConfigPath(f) || seen[f.GetPath()] || len(f.GetEdits()) < 1 || len(f.GetEdits()) > MaxEditsPerFile {
			return Failure("validation_failed")
		}
		seen[f.GetPath()] = true
		if f.GetPathTemplate() {
			if err := template.Validate(f.GetPath(), s.GetEnvironment()); err != nil {
				return Failure(template.Code)
			}
		}
		edits += len(f.GetEdits())
		for _, e := range f.GetEdits() {
			validKey := configfile.ValidKey(parser, e.GetKey())
			if unknown {
				validKey = e.GetKey() != "" && len(e.GetKey()) <= 255
			}
			if _, ok := ConfigValueType(e.GetType()); !ok || !validKey || !utf8.ValidString(e.GetKey()) || (e.WhenCurrentEquals != nil && (len(e.GetWhenCurrentEquals()) > 4096 || !utf8.ValidString(e.GetWhenCurrentEquals()))) {
				return Failure("validation_failed")
			}
			if e.WhenCurrentMatches != nil && (e.WhenCurrentEquals != nil || patterns.CheckEdit(e.GetWhenCurrentMatches()) != nil) {
				return Failure("validation_failed")
			}
			if err := template.Validate(e.GetValue(), s.GetEnvironment()); err != nil {
				return Failure(template.Code)
			}
		}
	}
	if edits > MaxEdits {
		return Failure("validation_failed")
	}
	return nil
}

func (p Policy) validateInstall(s *daemonv1.ServerSpec) error {
	in := s.GetInstall()
	if in == nil {
		return nil
	}
	if !p.Images.Allowed(in.GetImage()) {
		return Failure("image_not_allowed")
	}
	switch in.GetShell() {
	case daemonv1.InstallShell_INSTALL_SHELL_BASH, daemonv1.InstallShell_INSTALL_SHELL_ASH, daemonv1.InstallShell_INSTALL_SHELL_SH:
	default:
		return Failure("validation_failed")
	}
	script := in.GetScript()
	if len(script) < 1 || len(script) > MaxScript || !utf8.ValidString(script) || strings.ContainsAny(script, "\r\x00") {
		return Failure("validation_failed")
	}
	if in.GetTimeoutSeconds() < 60 || in.GetTimeoutSeconds() > 3600 {
		return Failure("validation_failed")
	}
	// SPEC-0002 D66, D72: no value is a read-only installer.
	switch in.GetRootfs() {
	case daemonv1.InstallRootfs_INSTALL_ROOTFS_UNSPECIFIED, daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY:
	case daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE:
		if shellSensitive(s.GetEnvironment()) {
			return Failure("validation_failed")
		}
	default:
		return Failure("validation_failed")
	}
	return nil
}

// ShellPath is the installer command's interpreter for a validated shell.
func ShellPath(shell daemonv1.InstallShell) string {
	switch shell {
	case daemonv1.InstallShell_INSTALL_SHELL_BASH:
		return "/bin/bash"
	case daemonv1.InstallShell_INSTALL_SHELL_ASH:
		return "/bin/ash"
	}
	return "/bin/sh"
}

// ValidLine is shared by stop methods and console commands.
func ValidLine(line string) bool {
	if len(line) == 0 || len(line) > 2048 || !utf8.ValidString(line) {
		return false
	}
	for _, r := range line {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

// NewPolicy builds the policy from the configured exact images and prefixes.
func NewPolicy(exact, prefixes []string) (Policy, error) {
	set, err := image.NewSet(exact, prefixes)
	if err != nil {
		return Policy{}, err
	}
	return Policy{Images: set}, nil
}

// DiskBytes is the spec's disk limit as a signed size; the policy bounds it
// to 256 MiB–1 TiB, and anything outside fails closed as 0.
func DiskBytes(s *daemonv1.ServerSpec) int64 {
	d := s.GetLimits().GetDiskBytes()
	if d > 1048576<<20 {
		return 0
	}
	return int64(d)
}
