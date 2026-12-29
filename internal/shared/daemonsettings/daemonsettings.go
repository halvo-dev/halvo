// Package daemonsettings holds the daemon settings the panel may change
// (NodeSettings.daemon, SPEC-0017 D9 to D11): their names, their bounds and
// the one check of a value that needs no host. The panel applies it to a
// request and the daemon applies it again to what it receives, so both refuse
// the same values; what depends on the host (the address, the port, the time
// zone, the RAM) only the daemon can check. daemonsettingstest has the test
// vectors of both sides.
package daemonsettings

import (
	"math"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// The fields, by their name in DaemonSettings and in the API.
const (
	Listen                   = "listen"
	SFTPListen               = "sftp_listen"
	LogLevel                 = "log_level"
	LogMaxSizeMiB            = "log_max_size_mib"
	LogMaxFile               = "log_max_file"
	InstallerMemoryMiB       = "installer_memory_mib"
	Timezone                 = "timezone"
	CPUBurst                 = "cpu_burst"
	DiskCheckIntervalSeconds = "disk_check_interval_seconds"
	SearchSkip               = "search_skip"
	PullTimeoutSeconds       = "pull_timeout_seconds"
	PullMaxBytes             = "pull_max_bytes"
	TrustedProxies           = "trusted_proxies"
	Edge                     = "edge"
	ExtraOrigins             = "extra_origins"
)

// Defaults of the listeners, which decide about ports without a value.
const (
	DefaultListen     = ":8443"
	DefaultSFTPListen = ":2022"
)

// EdgeNone and EdgeCloudflare are the values of Edge.
const (
	EdgeNone       = "none"
	EdgeCloudflare = "cloudflare"
)

// Bounds (S-07); those of the numbers are in Invalid.
const (
	maxListenBytes    = 64
	maxTimezoneBytes  = 64
	maxSearchSkip     = 32
	maxNameBytes      = 255
	maxTrustedProxies = 64
	maxExtraOrigins   = 16
	maxOriginBytes    = 255
)

// Settings are the values set in the panel. Nil is not set: the node uses its
// local value or its default. The JSON form is that of the API.
type Settings struct {
	Listen                   *string   `json:"listen,omitempty"`
	SFTPListen               *string   `json:"sftp_listen,omitempty"`
	LogLevel                 *string   `json:"log_level,omitempty"`
	LogMaxSizeMiB            *int64    `json:"log_max_size_mib,omitempty"`
	LogMaxFile               *int64    `json:"log_max_file,omitempty"`
	InstallerMemoryMiB       *int64    `json:"installer_memory_mib,omitempty"`
	Timezone                 *string   `json:"timezone,omitempty"`
	CPUBurst                 *bool     `json:"cpu_burst,omitempty"`
	DiskCheckIntervalSeconds *int64    `json:"disk_check_interval_seconds,omitempty"`
	SearchSkip               *[]string `json:"search_skip,omitempty"`
	PullTimeoutSeconds       *int64    `json:"pull_timeout_seconds,omitempty"`
	PullMaxBytes             *int64    `json:"pull_max_bytes,omitempty"`
	TrustedProxies           *[]string `json:"trusted_proxies,omitempty"`
	Edge                     *string   `json:"edge,omitempty"`
	ExtraOrigins             *[]string `json:"extra_origins,omitempty"`
}

// fields are the names in the order of Settings and of DaemonSettings.
var fields = func() []string {
	t := reflect.TypeFor[Settings]()
	names := make([]string, t.NumField())
	for i := range names {
		names[i], _, _ = strings.Cut(t.Field(i).Tag.Get("json"), ",")
	}
	return names
}()

// Fields returns every field name, in the order of DaemonSettings.
func Fields() []string { return slices.Clone(fields) }

// IsField reports whether name is a daemon setting.
func IsField(name string) bool { return slices.Contains(fields, name) }

// RootOnly reports whether only a root administrator in sudo mode may change
// the field (SPEC-0017 D9.7).
func RootOnly(name string) bool {
	return name == TrustedProxies || name == Edge || name == ExtraOrigins
}

// flags are the flags of halvod that set a field locally. The root-only fields
// have none yet.
var flags = map[string]string{
	Listen: "listen", SFTPListen: "sftp-listen", LogLevel: "log-level", LogMaxSizeMiB: "log-max-size", LogMaxFile: "log-max-file",
	InstallerMemoryMiB: "installer-memory", Timezone: "timezone", CPUBurst: "cpu-burst", DiskCheckIntervalSeconds: "disk-check-interval",
	SearchSkip: "search-skip", PullTimeoutSeconds: "pull-timeout", PullMaxBytes: "pull-max-bytes",
}

// Flag returns the flag of halvod that sets the field locally, without its
// dashes; "" for a field without one.
func Flag(name string) string { return flags[name] }

// IsZero reports whether no field is set.
func (s Settings) IsZero() bool { return s == Settings{} }

// Changed returns the fields whose values differ, in the order of Fields.
func (s Settings) Changed(old Settings) []string {
	var changed []string
	a, b := reflect.ValueOf(s), reflect.ValueOf(old)
	for i, name := range fields {
		if !reflect.DeepEqual(a.Field(i).Interface(), b.Field(i).Interface()) {
			changed = append(changed, name)
		}
	}
	return changed
}

// Merge returns s with the named fields of v; a field that is nil in v is no
// longer set.
func (s Settings) Merge(v Settings, names []string) Settings {
	dst, src := reflect.ValueOf(&s).Elem(), reflect.ValueOf(v)
	for i, name := range fields {
		if slices.Contains(names, name) {
			dst.Field(i).Set(src.Field(i))
		}
	}
	return s
}

// Invalid returns the fields whose value is outside its bounds, in the order
// of Fields.
func (s Settings) Invalid() []string {
	valid := map[string]bool{
		Listen:                   s.Listen == nil || validListen(*s.Listen),
		SFTPListen:               s.SFTPListen == nil || *s.SFTPListen == "" || validListen(*s.SFTPListen),
		LogLevel:                 s.LogLevel == nil || logLevels[*s.LogLevel] != 0,
		LogMaxSizeMiB:            between(s.LogMaxSizeMiB, 1, 100),
		LogMaxFile:               between(s.LogMaxFile, 1, 10),
		InstallerMemoryMiB:       between(s.InstallerMemoryMiB, 256, 16384),
		Timezone:                 s.Timezone == nil || len(*s.Timezone) <= maxTimezoneBytes && timezoneName.MatchString(*s.Timezone),
		CPUBurst:                 true,
		DiskCheckIntervalSeconds: between(s.DiskCheckIntervalSeconds, 10, 3600),
		SearchSkip:               list(s.SearchSkip, maxSearchSkip, validName),
		PullTimeoutSeconds:       between(s.PullTimeoutSeconds, 60, 86400),
		PullMaxBytes:             between(s.PullMaxBytes, 1<<20, 1<<40),
		TrustedProxies:           list(s.TrustedProxies, maxTrustedProxies, validProxy),
		Edge:                     s.Edge == nil || *s.Edge == EdgeNone || *s.Edge == EdgeCloudflare,
		ExtraOrigins:             list(s.ExtraOrigins, maxExtraOrigins, validOrigin),
	}
	var invalid []string
	for _, name := range fields {
		if !valid[name] {
			invalid = append(invalid, name)
		}
	}
	return invalid
}

func between(v *int64, lo, hi int64) bool { return v == nil || *v >= lo && *v <= hi }

// list checks the number of entries, each entry and that none is repeated.
func list(v *[]string, most int, valid func(string) bool) bool {
	if v == nil {
		return true
	}
	if len(*v) > most {
		return false
	}
	for i, e := range *v {
		if !valid(e) || slices.Contains((*v)[:i], e) {
			return false
		}
	}
	return true
}

// ParseListen reads the value of a listener: "[address]:port" with a literal
// address in its canonical form or none for all, and a port from 1 to 65535.
// The address is invalid (netip.Addr{}) for all.
func ParseListen(s string) (netip.Addr, uint16, bool) {
	if len(s) > maxListenBytes {
		return netip.Addr{}, 0, false
	}
	if digits, ok := strings.CutPrefix(s, ":"); ok {
		port, ok := parsePort(digits)
		return netip.Addr{}, port, ok
	}
	ap, err := netip.ParseAddrPort(s)
	a := ap.Addr()
	if err != nil || ap.String() != s || ap.Port() == 0 || a.Zone() != "" || a.Is4In6() || a.IsUnspecified() || a.IsMulticast() {
		return netip.Addr{}, 0, false
	}
	return a, ap.Port(), true
}

func validListen(s string) bool {
	_, _, ok := ParseListen(s)
	return ok
}

// parsePort accepts a decimal port without a sign or leading zeros.
func parsePort(s string) (uint16, bool) {
	n, err := strconv.ParseUint(s, 10, 16)
	return uint16(n), err == nil && n > 0 && strconv.FormatUint(n, 10) == s
}

// timezoneName is an IANA zone name and never a path: no leading slash and no
// dot at all (S-12).
var timezoneName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9][A-Za-z0-9_+-]*){0,2}$`)

// validName accepts the name of one directory. A comma separates the names in
// the flag and in the runtime report.
func validName(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= maxNameBytes && utf8.ValidString(s) &&
		!strings.ContainsFunc(s, func(r rune) bool { return r == '/' || r == ',' || r < ' ' || r == 0x7f })
}

// validProxy accepts a canonical CIDR that is not the whole address space.
func validProxy(s string) bool {
	p, err := netip.ParsePrefix(s)
	return err == nil && p.Bits() > 0 && p.String() == s && p.Masked() == p && !p.Addr().Is4In6()
}

// validOrigin accepts an exact https origin.
func validOrigin(s string) bool { return ExactOrigin(s, false) }

// ExactOrigin reports whether s is an https origin exactly as a browser sends
// it: lower case, without the default port, a path or a wildcard. With
// plainHTTP it may be an http origin too (compat.cors_origins of the panel,
// SPEC-0016 D37).
func ExactOrigin(s string, plainHTTP bool) bool {
	host, ok := strings.CutPrefix(s, "https://")
	defaultPort := 443
	if !ok && plainHTTP {
		host, ok = strings.CutPrefix(s, "http://")
		defaultPort = 80
	}
	if !ok || len(s) > maxOriginBytes {
		return false
	}
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.HasSuffix(host, "]") {
		if port, ok := parsePort(host[i+1:]); !ok || int(port) == defaultPort {
			return false
		}
		host = host[:i]
	}
	if inner, ok := strings.CutPrefix(host, "["); ok {
		inner, ok = strings.CutSuffix(inner, "]")
		a, err := netip.ParseAddr(inner)
		return ok && err == nil && a.Is6() && !a.Is4In6() && a.Zone() == "" && a.String() == inner
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Is4()
	}
	return validDNSName(host)
}

// validDNSName accepts a lower-case DNS name that no browser reads as an IPv4
// address (a last label that is a number).
func validDNSName(s string) bool {
	if len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' ||
			strings.ContainsFunc(l, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' }) {
			return false
		}
	}
	last := labels[len(labels)-1]
	return !strings.HasPrefix(last, "0x") && strings.Trim(last, "0123456789") != ""
}

var logLevels = map[string]daemonv1.DaemonLogLevel{
	"debug": daemonv1.DaemonLogLevel_DAEMON_LOG_LEVEL_DEBUG,
	"info":  daemonv1.DaemonLogLevel_DAEMON_LOG_LEVEL_INFO,
	"warn":  daemonv1.DaemonLogLevel_DAEMON_LOG_LEVEL_WARN,
	"error": daemonv1.DaemonLogLevel_DAEMON_LOG_LEVEL_ERROR,
}

// Proto returns the settings for NodeSettings.daemon; nil without a value,
// which means the same as an empty block. The settings must be valid.
func (s Settings) Proto() *daemonv1.DaemonSettings {
	if s.IsZero() {
		return nil
	}
	out := &daemonv1.DaemonSettings{
		Listen: s.Listen, SftpListen: s.SFTPListen, Timezone: s.Timezone, CpuBurst: s.CPUBurst,
		LogMaxSizeMib: unsigned(s.LogMaxSizeMiB), LogMaxFile: unsigned(s.LogMaxFile), InstallerMemoryMib: unsigned(s.InstallerMemoryMiB),
		DiskCheckIntervalSeconds: unsigned(s.DiskCheckIntervalSeconds), PullTimeoutSeconds: unsigned(s.PullTimeoutSeconds),
	}
	if s.LogLevel != nil {
		out.LogLevel = logLevels[*s.LogLevel]
	}
	if s.SearchSkip != nil {
		out.SearchSkip = &daemonv1.DaemonSearchSkip{Names: *s.SearchSkip}
	}
	if s.PullMaxBytes != nil {
		n := uint64(*s.PullMaxBytes) //nolint:gosec // valid, so positive
		out.PullMaxBytes = &n
	}
	if s.TrustedProxies != nil {
		out.TrustedProxies = *s.TrustedProxies
	}
	if s.Edge != nil && *s.Edge == EdgeCloudflare {
		out.Edge = daemonv1.DaemonEdge_DAEMON_EDGE_CLOUDFLARE
	}
	if s.ExtraOrigins != nil {
		out.ExtraOrigins = *s.ExtraOrigins
	}
	return out
}

func unsigned(v *int64) *uint32 {
	if v == nil {
		return nil
	}
	n := uint32(*v) //nolint:gosec // valid, so positive and at most 86400
	return &n
}

// FromProto returns the settings of NodeSettings.daemon. A value the API does
// not have, such as an unknown log level, stays invalid. An empty list of
// proxies or origins is the same as none.
func FromProto(p *daemonv1.DaemonSettings) Settings {
	if p == nil {
		return Settings{}
	}
	s := Settings{
		Listen: p.Listen, SFTPListen: p.SftpListen, Timezone: p.Timezone, CPUBurst: p.CpuBurst,
		LogMaxSizeMiB: signed(p.LogMaxSizeMib), LogMaxFile: signed(p.LogMaxFile), InstallerMemoryMiB: signed(p.InstallerMemoryMib),
		DiskCheckIntervalSeconds: signed(p.DiskCheckIntervalSeconds), PullTimeoutSeconds: signed(p.PullTimeoutSeconds),
	}
	if level := p.GetLogLevel(); level != daemonv1.DaemonLogLevel_DAEMON_LOG_LEVEL_UNSPECIFIED {
		name := level.String()
		for n, l := range logLevels {
			if l == level {
				name = n
			}
		}
		s.LogLevel = &name
	}
	if p.SearchSkip != nil {
		names := append([]string{}, p.GetSearchSkip().GetNames()...)
		s.SearchSkip = &names
	}
	if p.PullMaxBytes != nil {
		n := int64(min(p.GetPullMaxBytes(), math.MaxInt64))
		s.PullMaxBytes = &n
	}
	if len(p.GetTrustedProxies()) > 0 {
		proxies := slices.Clone(p.GetTrustedProxies())
		s.TrustedProxies = &proxies
	}
	if edge := p.GetEdge(); edge != daemonv1.DaemonEdge_DAEMON_EDGE_UNSPECIFIED {
		name := edge.String()
		if edge == daemonv1.DaemonEdge_DAEMON_EDGE_CLOUDFLARE {
			name = EdgeCloudflare
		}
		s.Edge = &name
	}
	if len(p.GetExtraOrigins()) > 0 {
		origins := slices.Clone(p.GetExtraOrigins())
		s.ExtraOrigins = &origins
	}
	return s
}

func signed(v *uint32) *int64 {
	if v == nil {
		return nil
	}
	n := int64(*v)
	return &n
}
