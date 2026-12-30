package platform

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/accounts"
	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// runtimePlatform is the start part of SPEC-0014 D3, D8 and D9.
type runtimePlatform struct {
	limits   connlimit.Limits
	timezone Timezone
	accounts *accounts.Files
}

// raiseLimits is connlimit.Raise; tests replace it.
var raiseLimits = connlimit.Raise

// setupRuntimePlatform raises RLIMIT_NOFILE and computes the connection
// caps (D3), resolves the container time zone (D8) and writes the account
// files (D9).
func setupRuntimePlatform(c config.Config, logger *slog.Logger) (*runtimePlatform, error) {
	limits, err := raiseLimits()
	if err != nil {
		return nil, fmt.Errorf("halvod: RLIMIT_NOFILE: %w", err)
	}
	tz := ResolveTimezone(c.Timezone)
	if tz.Warning != "" {
		logger.Warn("container time zone", "timezone", tz.Name, "source", tz.Source, "warning", tz.Warning)
	}
	files, err := accounts.Write(c.StateDir, uint32(c.UID), uint32(c.GID)) //nolint:gosec // config bounds the IDs to 32 bits
	if err != nil {
		return nil, fmt.Errorf("halvod: container account files: %w", err)
	}
	recordDaemonPID(c.StateDir)
	logger.Info("runtime platform", "nofile", limits.NoFile, "http_connection_cap", limits.HTTP, "sftp_connection_cap", limits.SFTP, "timezone", tz.Name, "timezone_source", tz.Source, "remote_settings_disabled", c.NoRemoteSettings)
	return &runtimePlatform{limits: limits, timezone: tz, accounts: files}, nil
}

// nodeRuntimeReport is the remote-settings part of NodeRuntimeReport
// (D37, D59); nodeRuntime adds the orphans and the IO weight probe.
func nodeRuntimeReport(remoteSettingsDisabled bool) *daemonv1.NodeRuntimeReport {
	r := &daemonv1.NodeRuntimeReport{RemoteSettingsDisabled: remoteSettingsDisabled, UnsupportedNodeSettings: runtime.UnsupportedNodeSettings()}
	if remoteSettingsDisabled {
		r.LockedFields = slices.Clone(lockedFields)
	}
	return r
}

// contractVersion is the contract the daemon works with. What an older panel does
// not know, the link leaves out (link.Client).
const contractVersion = enroll.ContractVersion

// speaksRuntimeReports reports whether the daemon's NodeLink contract has
// ConnectRequest.node_runtime (v1.10, SPEC-0014 D55). A v1.9 panel refuses
// the unknown frame and closes the stream, so a v1.9 daemon never sends it;
// TASK-0132's bump of enroll.ContractVersion turns the report on.
func speaksRuntimeReports(contract string) bool { return speaks(contract, 10) }

// speaksDaemonSettings reports whether the contract has NodeSettings.daemon
// (v1.13, SPEC-0017 D9). Below it the daemon ignores the block and reports
// nothing of it.
func speaksDaemonSettings(contract string) bool { return speaks(contract, 13) }

// speaks reports whether a contract is at least v1.<want>.
func speaks(contract string, want int) bool {
	major, minor, ok := strings.Cut(strings.TrimPrefix(contract, "v"), ".")
	if !ok {
		return false
	}
	a, err1 := strconv.Atoi(major)
	b, err2 := strconv.Atoi(minor)
	return err1 == nil && err2 == nil && (a > 1 || a == 1 && b >= want)
}

// runtimeChecks are the doctor's checks of D3, D8 and D9.
func runtimeChecks(c config.Config) []doctor.Check {
	checks := []doctor.Check{directoryCheck(c), connectionLimitsCheck(c.StateDir)}
	tz := ResolveTimezone(c.Timezone)
	tzCheck := doctor.Check{ID: "timezone", Status: doctor.OK, Detail: tz.Name + " (" + tz.Source + ")"}
	if tz.Warning != "" {
		tzCheck.Status, tzCheck.Detail, tzCheck.Fix = doctor.Warning, tz.Warning, "set --timezone (HALVOD_TIMEZONE) to an IANA name such as Europe/Berlin"
	}
	checks = append(checks, tzCheck)
	remote := doctor.Check{ID: "remote_settings", Status: doctor.OK, Detail: "enabled"}
	if c.NoRemoteSettings {
		remote.Detail = "disabled (--no-remote-settings): " + strings.Join(lockedFields, ", ") + " keep their local values"
		// Review M3: the last revision whose panel values were not applied.
		if b, err := os.ReadFile(filepath.Join(c.StateDir, remoteSettingsStatus)); err == nil && len(b) > 0 && len(b) < 4096 {
			remote.Status, remote.Fix = doctor.Warning, "the panel's values for these fields are ignored on this node; change them locally or remove --no-remote-settings"
			remote.Detail += "; panel values not applied at " + string(b)
		}
		return append(checks, remote)
	}
	return append(checks, remoteSettingsCheck(contractVersion, c, remote))
}

// limitsState is the state file halvod run writes with its PID, so the
// doctor reports the limit in force for the daemon, not its own (review m4).
const limitsState = "halvod.pid"

// procRoot is /proc; tests replace it.
var procRoot = "/proc"

// recordDaemonPID writes the running daemon's PID for the doctor.
func recordDaemonPID(stateDir string) {
	_ = persistStateFile(stateDir, limitsState, strconv.Itoa(os.Getpid()))
}

// daemonNoFile reads the soft RLIMIT_NOFILE of the running halvod from
// /proc/<pid>/limits; ok is false when no daemon runs (or not on Linux).
func daemonNoFile(stateDir string) (pid int, nofile uint64, ok bool) {
	b, err := os.ReadFile(filepath.Join(stateDir, limitsState)) //nolint:gosec // daemon state file
	if err != nil || len(b) > 32 {
		return 0, 0, false
	}
	pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid < 1 {
		return 0, 0, false
	}
	limits, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "limits"))
	if err != nil {
		return 0, 0, false
	}
	if cmdline, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline")); err != nil || !strings.Contains(filepath.Base(strings.SplitN(string(cmdline), "\x00", 2)[0]), "halvod") {
		return 0, 0, false // a reused PID
	}
	for line := range strings.SplitSeq(string(limits), "\n") {
		if rest, found := strings.CutPrefix(line, "Max open files"); found {
			fields := strings.Fields(rest)
			if len(fields) < 1 {
				return 0, 0, false
			}
			if fields[0] == "unlimited" {
				return pid, 1 << 62, true
			}
			n, err := strconv.ParseUint(fields[0], 10, 64)
			return pid, n, err == nil
		}
	}
	return 0, 0, false
}

// connectionLimitsCheck reports the caps of the running daemon (D3); with
// no daemon running, the caps this process would get, saying so.
func connectionLimitsCheck(stateDir string) doctor.Check {
	if pid, nofile, ok := daemonNoFile(stateDir); ok {
		l := connlimit.FromNoFile(nofile)
		return doctor.Check{ID: "connection_limits", Status: doctor.OK, Detail: fmt.Sprintf("halvod (pid %d) nofile %d: http %d, sftp %d", pid, l.NoFile, l.HTTP, l.SFTP)}
	}
	limits, err := raiseLimits()
	if err != nil {
		return doctor.Check{ID: "connection_limits", Status: doctor.Warning, Detail: "RLIMIT_NOFILE cannot be read", Fix: "check the service's LimitNOFILE="}
	}
	return doctor.Check{ID: "connection_limits", Status: doctor.OK, Detail: fmt.Sprintf("halvod not running; computed for this process: nofile %d: http %d, sftp %d (the unit's LimitNOFILE= applies to the service)", limits.NoFile, limits.HTTP, limits.SFTP)}
}
