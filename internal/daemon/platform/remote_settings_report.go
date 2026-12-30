package platform

import (
	"cmp"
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
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"google.golang.org/protobuf/proto"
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
		if report == nil || !r.linked() { // an older panel refuses names that it does not know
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
		if !r.local.NoRemoteSettings {
			report.LockedFields = append(report.LockedFields, lockedPulls(r.local)...)
		}
		report.LockedFields = append(report.LockedFields, r.locked...)
		report.NodeSettingsOutcome = r.state.outcome()
		report.DaemonSettings = slices.Concat(r.daemonRows(), localRows(r.local.Settings))
		if err == nil {
			report.DaemonSettings = append(report.DaemonSettings, r.nodeSettingRows(settings)...)
		}
		report.DaemonSettings = boundedRows(report.DaemonSettings)
		return report
	}
}

// withBridgeMTU puts the MTU that the halvo network has into the reports of next,
// in place of the one in the node settings: a network in use keeps its former MTU
// (TASK-0675). Without a network that servers can use, and before the first check
// of it, there is no row.
func withBridgeMTU(bridge func() (network.BridgeStatus, bool), next func(context.Context) *daemonv1.NodeRuntimeReport) func(context.Context) *daemonv1.NodeRuntimeReport {
	return func(ctx context.Context) *daemonv1.NodeRuntimeReport {
		report := next(ctx)
		i := slices.IndexFunc(report.GetDaemonSettings(), func(r *daemonv1.EffectiveDaemonSetting) bool { return r.GetKey() == "bridge_mtu" })
		if i < 0 {
			return report
		}
		s, ok := bridge()
		if !ok || s.State == network.BridgeUnusable {
			report.DaemonSettings = slices.Delete(report.DaemonSettings, i, i+1)
			return report
		}
		source := daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT
		if s.MTU != 0 && (s.Want != 0 || s.State != network.BridgeCurrent) { // else Docker chose it
			source = daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE
		}
		report.DaemonSettings[i] = row("bridge_mtu", strconv.FormatUint(uint64(s.MTU), 10), source)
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
	values, remote := r.config().texts(), r.state.Applied.Changed(daemonsettings.Settings{})
	var rows []*daemonv1.EffectiveDaemonSetting
	for _, name := range daemonsettings.Fields() {
		source := daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE
		if !slices.Contains(remote, name) {
			local, _ := r.local.Setting(daemonsettings.Flag(name))
			source = settingSources[local.Source]
		}
		rows = append(rows, row(name, values[name], source))
	}
	return rows
}

// texts are the values in force as their flags take them. A size or a time is a
// whole number in the unit of its field with one letter for the unit, wherever
// it was set, so that the panel can compare it.
func (l liveSettings) texts() map[string]string {
	logSize, _ := config.Bytes(l.LogMaxSize) // checked at the start
	var proxies []string
	for _, p := range l.TrustedProxies {
		proxies = append(proxies, p.String())
	}
	return map[string]string{
		daemonsettings.Listen:                   l.Listen,
		daemonsettings.SFTPListen:               l.SftpListen,
		daemonsettings.LogLevel:                 strings.ToLower(l.LogLevel.String()),
		daemonsettings.LogMaxSizeMiB:            sizeText(logSize),
		daemonsettings.LogMaxFile:               strconv.Itoa(l.LogMaxFile),
		daemonsettings.InstallerMemoryMiB:       sizeText(l.InstallerMemory),
		daemonsettings.Timezone:                 l.zone,
		daemonsettings.CPUBurst:                 strconv.FormatBool(l.CPUBurst),
		daemonsettings.DiskCheckIntervalSeconds: secondsText(l.DiskCheckInterval),
		daemonsettings.SearchSkip:               strings.Join(l.SearchSkip, ","),
		daemonsettings.PullTimeoutSeconds:       secondsText(l.PullTimeout),
		daemonsettings.PullMaxBytes:             strconv.FormatInt(l.PullMaxBytes, 10),
		daemonsettings.TrustedProxies:           strings.Join(proxies, ","),
		daemonsettings.Edge:                     cmp.Or(l.Edge, daemonsettings.EdgeNone),
		daemonsettings.ExtraOrigins:             strings.Join(l.ExtraOrigins, ","),
	}
}

func sizeText(n uint64) string {
	if n%(1<<20) == 0 {
		return strconv.FormatUint(n>>20, 10) + "m"
	}
	return strconv.FormatUint(n, 10)
}

func secondsText(d time.Duration) string {
	if d%time.Second == 0 {
		return strconv.FormatInt(int64(d/time.Second), 10) + "s"
	}
	return d.String()
}

// localRows are the other flags of the daemon, without the values of secrets
// (S-13).
func localRows(settings []config.Setting) []*daemonv1.EffectiveDaemonSetting {
	remote := map[string]bool{}
	for _, name := range daemonsettings.Fields() {
		remote[daemonsettings.Flag(name)] = true
	}
	for _, name := range pullFields {
		remote[pullFlag(name)] = true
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

// nodeSettingDefaults are the values in force for a NodeSettings field that is
// not set, where that is not the zero value.
var nodeSettingDefaults = map[string]string{
	"tmpfs_size_mib": "100", "pids": "512", "console_lines_per_second": "2000", "console_backlog_lines": "500",
	"pull_plain_http": "off", "pull_max_redirects": "5",
}

// nodeSettingRows are the operator-tunable NodeSettings fields. halvod has a
// flag only for those of a pull, so the others come from the panel or are the
// default.
func (r *remoteSettings) nodeSettingRows(s *daemonv1.NodeSettings) []*daemonv1.EffectiveDaemonSetting {
	m := s.ProtoReflect()
	var rows []*daemonv1.EffectiveDaemonSetting
	locked := lockedPulls(r.local)
	for _, name := range slices.Concat(lockedFields, lockedSinceV113) {
		if slices.Contains(locked, name) {
			local, _ := r.local.Setting(pullFlag(name))
			rows = append(rows, row(name, local.Value, settingSources[local.Source]))
			continue
		}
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

// stored asks for a report when the node settings that were just stored change a
// row. The report for the answer to their revision is asked for before that, so
// it can have the former values.
func (r *remoteSettings) stored(before, after *daemonv1.NodeSettings) {
	if !r.linked() {
		return
	}
	if !slices.EqualFunc(r.nodeSettingRows(before), r.nodeSettingRows(after), func(a, b *daemonv1.EffectiveDaemonSetting) bool { return proto.Equal(a, b) }) {
		r.report()
	}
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
	if err != nil || stored.Waiting {
		check.Status, check.Fix = doctor.Warning, "check that halvod runs and reaches the panel, which sends its settings again"
		check.Detail += "; the stored settings of the panel are not readable; a listener that is not set on this node stays closed until the panel sends them"
	}
	if err != nil {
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
	for _, f := range stored.Failed {
		check.Status, check.Fix = doctor.Failed, "make the address of the listener available, or change it; halvod tries again at least once a minute"
		check.Detail += "; not open: " + terminalSafe(f.Field+" ("+f.Code+")")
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
