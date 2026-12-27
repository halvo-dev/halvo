package platform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Bounds of NodeRuntimeReport.daemon_settings (node_link.proto, S-07).
const (
	maxSettingRows  = 128
	maxSettingValue = 16 << 10
	maxSettingBytes = 64 << 10
)

// nodeRuntime adds to the reports of next what the panel's daemon settings
// became (SPEC-0017 D9): the locked fields, the last answer and the values in
// force. stored returns the node settings in force.
func (r *remoteSettings) nodeRuntime(stored func(context.Context) (*daemonv1.NodeSettings, error), next func(context.Context) *daemonv1.NodeRuntimeReport) func(context.Context) *daemonv1.NodeRuntimeReport {
	return func(ctx context.Context) *daemonv1.NodeRuntimeReport {
		report := next(ctx)
		if report == nil || !r.on() {
			return report
		}
		settings, err := stored(ctx)
		if err != nil {
			r.logger.Warn("node settings not readable for the runtime report", "error", err.Error())
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.local.NoRemoteSettings {
			report.LockedFields = append(report.LockedFields, lockedSinceV113...)
		}
		report.LockedFields = append(report.LockedFields, r.locked...)
		report.NodeSettingsOutcome = r.state.outcome()
		report.DaemonSettings = slices.Concat(r.daemonRows(), localRows(r.local.Settings))
		if err == nil {
			report.DaemonSettings = append(report.DaemonSettings, nodeSettingRows(settings)...)
		}
		report.DaemonSettings = boundedRows(report.DaemonSettings)
		return report
	}
}

func row(key, value string, source daemonv1.DaemonSettingSource) *daemonv1.EffectiveDaemonSetting {
	return &daemonv1.EffectiveDaemonSetting{Key: key, Value: &value, Source: source}
}

var settingSources = map[config.Source]daemonv1.DaemonSettingSource{
	config.SourceDefault: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT,
	config.SourceEnv:     daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_ENV,
	config.SourceFlag:    daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_FLAG,
}

// daemonRows are the settings the panel may change.
func (r *remoteSettings) daemonRows() []*daemonv1.EffectiveDaemonSetting {
	remote := remoteValues(r.current)
	var rows []*daemonv1.EffectiveDaemonSetting
	for _, name := range daemonsettings.Fields() {
		if value, ok := remote[name]; ok {
			rows = append(rows, row(name, value, daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE))
			continue
		}
		local, _ := r.local.Setting(daemonsettings.Flag(name))
		if name == daemonsettings.Edge {
			local.Value = daemonsettings.EdgeNone
		}
		rows = append(rows, row(name, local.Value, settingSources[local.Source]))
	}
	return rows
}

// localRows are the other flags of the daemon, without the values of secrets
// (S-13).
func localRows(settings []config.Setting) []*daemonv1.EffectiveDaemonSetting {
	remote := map[string]bool{}
	for _, name := range daemonsettings.Fields() {
		remote[daemonsettings.Flag(name)] = true
	}
	var rows []*daemonv1.EffectiveDaemonSetting
	for _, s := range settings {
		if remote[s.Flag] {
			continue
		}
		next := row(strings.ReplaceAll(s.Flag, "-", "_"), s.Value, settingSources[s.Source])
		if s.Secret {
			next.Value = nil
		}
		rows = append(rows, next)
	}
	return rows
}

// remoteValues are the values of the panel as their flags take them.
func remoteValues(s daemonsettings.Settings) map[string]string {
	values := map[string]string{}
	text := func(name string, v *string) {
		if v != nil {
			values[name] = *v
		}
	}
	number := func(name string, v *int64, format func(int64) string) {
		if v != nil {
			values[name] = format(*v)
		}
	}
	list := func(name string, v *[]string) {
		if v != nil {
			values[name] = strings.Join(*v, ",")
		}
	}
	mib := func(n int64) string { return strconv.FormatInt(n, 10) + "m" }
	seconds := func(n int64) string { return (time.Duration(n) * time.Second).String() }
	plain := func(n int64) string { return strconv.FormatInt(n, 10) }
	text(daemonsettings.Listen, s.Listen)
	text(daemonsettings.SFTPListen, s.SFTPListen)
	text(daemonsettings.LogLevel, s.LogLevel)
	text(daemonsettings.Timezone, s.Timezone)
	text(daemonsettings.Edge, s.Edge)
	number(daemonsettings.LogMaxSizeMiB, s.LogMaxSizeMiB, mib)
	number(daemonsettings.LogMaxFile, s.LogMaxFile, plain)
	number(daemonsettings.InstallerMemoryMiB, s.InstallerMemoryMiB, mib)
	number(daemonsettings.DiskCheckIntervalSeconds, s.DiskCheckIntervalSeconds, seconds)
	number(daemonsettings.PullTimeoutSeconds, s.PullTimeoutSeconds, seconds)
	number(daemonsettings.PullMaxBytes, s.PullMaxBytes, plain)
	list(daemonsettings.SearchSkip, s.SearchSkip)
	list(daemonsettings.TrustedProxies, s.TrustedProxies)
	list(daemonsettings.ExtraOrigins, s.ExtraOrigins)
	if s.CPUBurst != nil {
		values[daemonsettings.CPUBurst] = strconv.FormatBool(*s.CPUBurst)
	}
	return values
}

// nodeSettingDefaults are the values in force for a NodeSettings field that is
// not set, where that is not the zero value.
var nodeSettingDefaults = map[string]string{
	"tmpfs_size_mib": "100", "pids": "512", "console_lines_per_second": "2000", "console_backlog_lines": "500",
	"pull_plain_http": "off", "pull_max_redirects": "5",
}

// nodeSettingRows are the operator-tunable NodeSettings fields. halvod has no
// flag for them, so they come from the panel or are the default.
func nodeSettingRows(s *daemonv1.NodeSettings) []*daemonv1.EffectiveDaemonSetting {
	m := s.ProtoReflect()
	var rows []*daemonv1.EffectiveDaemonSetting
	for _, name := range slices.Concat(lockedFields, lockedSinceV113) {
		field := m.Descriptor().Fields().ByName(protoreflect.Name(name))
		if m.Has(field) {
			rows = append(rows, row(name, nodeSettingText(s, m, field), daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE))
			continue
		}
		value, ok := nodeSettingDefaults[name]
		if !ok && !field.IsList() && field.Message() == nil {
			value = fmt.Sprint(field.Default().Interface())
		}
		rows = append(rows, row(name, value, daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT))
	}
	return rows
}

func nodeSettingText(s *daemonv1.NodeSettings, m protoreflect.Message, field protoreflect.FieldDescriptor) string {
	switch field.Name() {
	case "macvlan":
		p := s.GetMacvlan()
		return strings.Join([]string{p.GetSubnet(), p.GetGateway(), p.GetIpRange()}, ",")
	case "dns_servers":
		return strings.Join(s.GetDnsServers(), ",")
	case "pull_private_allowlist":
		var entries []string
		for _, e := range s.GetPullPrivateAllowlist() {
			for _, port := range e.GetPorts() {
				entries = append(entries, e.GetHost()+" "+strconv.FormatUint(uint64(port), 10))
			}
		}
		return strings.Join(entries, ",")
	case "pull_plain_http":
		return strings.ToLower(strings.TrimPrefix(s.GetPullPlainHttp().String(), "PULL_PLAIN_HTTP_"))
	}
	return fmt.Sprint(m.Get(field).Interface())
}

// remoteSettingsCheck is the doctor's check of the panel's daemon settings
// (SPEC-0017 D9): what the panel set that is not in force.
func remoteSettingsCheck(contract string, c config.Config, check doctor.Check) doctor.Check {
	if !speaksDaemonSettings(contract) {
		return check
	}
	if b, err := os.ReadFile(filepath.Join(c.StateDir, remoteSettingsStatus)); err == nil && len(b) > 0 && len(b) < 4096 {
		check.Status, check.Fix = doctor.Warning, "a value that is set on this node wins; remove its flag or HALVOD_ key to use the panel's value"
		check.Detail += "; panel values not applied at " + terminalSafe(string(b))
	}
	stored, err := readRemoteState(c.StateDir)
	if err != nil {
		check.Status, check.Fix = doctor.Warning, "restart halvod; the panel sends its settings again"
		check.Detail += "; the stored settings of the panel are not readable"
		return check
	}
	var refused []string
	for _, f := range slices.Concat(stored.Refused, stored.Outside) {
		refused = append(refused, f.Field+" ("+f.Code+")")
	}
	if len(refused) > 0 {
		check.Status, check.Fix = doctor.Warning, "correct the settings of this node in the panel"
		check.Detail += "; refused: " + terminalSafe(strings.Join(refused, ", "))
	}
	if stored.Status == daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK {
		check.Status, check.Fix = doctor.Warning, "correct the settings of this node in the panel"
		check.Detail += "; the last change was taken back, because the panel was not reachable after it"
	}
	return check
}

// boundedRows leaves out what is outside the bounds of the contract.
func boundedRows(rows []*daemonv1.EffectiveDaemonSetting) []*daemonv1.EffectiveDaemonSetting {
	size := 0
	rows = slices.DeleteFunc(rows, func(r *daemonv1.EffectiveDaemonSetting) bool {
		n := len(r.GetKey()) + len(r.GetValue())
		if len(r.GetValue()) > maxSettingValue || size+n > maxSettingBytes || !utf8.ValidString(r.GetValue()) ||
			strings.ContainsFunc(r.GetValue(), func(c rune) bool { return c < ' ' || c == 0x7f }) {
			return true
		}
		size += n
		return false
	})
	return rows[:min(len(rows), maxSettingRows)]
}
