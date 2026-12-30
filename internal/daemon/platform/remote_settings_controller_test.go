package platform

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
)

// remoteController is a controller whose daemon speaks v1.13.
func remoteController(t *testing.T, args ...string) (*nodeSettingsController, *remoteTest, *store.Store) {
	t.Helper()
	c, _, db := settingsHarness(t)
	h := newRemoteTest(t, args...)
	c.remote, c.ownPorts, c.locked = h.remoteSettings, h.ownPorts, h.local.NoRemoteSettings
	c.stateDir, c.logger = h.dir, h.logger
	return c, h, db
}

// push sends the settings as a command and returns the journaled answer.
func push(t *testing.T, c *nodeSettingsController, h *remoteTest, db *store.Store, s *daemonv1.NodeSettings) *daemonv1.NodeSettingsOutcome {
	t.Helper()
	h.revision++
	s.SettingsRevision = h.revision
	if s.GetReservedSharedCores() == 0 {
		s.ReservedSharedCores, s.MemoryReserveMib = 1, 1024
	}
	sent := s
	if s.Daemon == nil && h.linked() { // as the link passes them on
		sent = proto.CloneOf(s)
		sent.Daemon = &daemonv1.DaemonSettings{}
	}
	manager := lockedManager(t, c, db)
	defer manager.Close()
	command := settingsPush(sent)
	reply, err := manager.Submit(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := db.Command(t.Context(), command.GetCommandId())
	if err != nil {
		t.Fatal(err)
	}
	result := reply.GetCommandResult()
	if result.GetErrorCode() != "" || !proto.Equal(stored.Result().GetNodeSettings(), result.GetNodeSettings()) {
		t.Fatalf("result %v, journaled %v", result, stored.Result())
	}
	return result.GetNodeSettings()
}

// The daemon block and the fields outside it do not hold back each other, and
// the answer names what was refused.
//
// Task: TASK-0582 AC-02
func TestOutcomeNamesEveryRefusedField(t *testing.T) {
	c, h, db := remoteController(t)
	good := func() *daemonv1.DaemonSettings { return block(parseSettings(t, `{"listen":":9443"}`)) }
	h.want("everything fits", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: good()}), statusApplied)
	stored, err := db.NodeSettings(t.Context())
	if err != nil || stored.Daemon != nil {
		t.Fatalf("the block is stored twice: %v, %v", stored, err)
	}

	h.want("refused grants", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: block(parseSettings(t, `{"listen":":9443","log_max_file":5}`)), DnsServers: []string{"127.0.0.53"},
		ContainerAccess: []*daemonv1.ContainerAccess{{Address: "127.0.0.1", Port: 3306}}}), statusRejected, "container_access=daemon_address_unavailable", "dns_servers=daemon_address_unavailable")
	if h.config().LogMaxFile != 5 {
		t.Error("a refused field outside the block held the block back")
	}

	h.want("refused block", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: block(parseSettings(t, `{"log_max_file":99}`)), DiskOverallocationPercent: 40}), statusRejected, "log_max_file=daemon_setting_out_of_range")
	if stored, _ = db.NodeSettings(t.Context()); stored.GetDiskOverallocationPercent() != 40 || h.config().LogMaxFile != 5 {
		t.Errorf("stored %v, %d files", stored, h.config().LogMaxFile)
	}

	h.want("an invalid field outside", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: good(), DiskOverallocationPercent: 9999, ReservedSharedCores: 1, MemoryReserveMib: 1024}), statusRejected, "disk_overallocation_percent=daemon_setting_out_of_range")
	if stored, _ = db.NodeSettings(t.Context()); stored.GetDiskOverallocationPercent() != 40 || h.config().LogMaxFile != 3 {
		t.Errorf("stored %v, %d files", stored, h.config().LogMaxFile)
	}
	h.want("corrected", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: good()}), statusApplied)
}

// A listener that stays open still keeps its port from containers.
//
// Task: TASK-0582 AC-02
func TestContainersReachNoPreviousPort(t *testing.T) {
	c, h, db := remoteController(t)
	const listen = `{"listen":":9443"}`
	h.want("change", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: block(parseSettings(t, listen))}), statusApplied)
	address := settingsAddress(t)
	for _, tc := range []struct {
		name    string
		port    uint32
		status  daemonv1.NodeSettingsStatus
		refused []string
	}{
		{"previous port", 8443, statusRejected, []string{"container_access=daemon_address_unavailable"}},
		{"current port", 9443, statusRejected, []string{"container_access=daemon_address_unavailable"}},
		{"another port", 3306, statusApplied, nil},
	} {
		h.want(tc.name, push(t, c, h, db, &daemonv1.NodeSettings{Daemon: block(parseSettings(t, listen)), ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}},
			ContainerAccess: []*daemonv1.ContainerAccess{{Address: address, Port: tc.port}}}), tc.status, tc.refused...)
	}
}

// --no-remote-settings keeps the fields that v1.13 adds, too, and a panel value
// that is not applied is in the log and in the doctor.
//
// Task: TASK-0582 AC-01
func TestNoRemoteSettingsSinceV113(t *testing.T) {
	c, h, db := remoteController(t, "--no-remote-settings")
	c.locked = false // before the operator turned it on
	local := &daemonv1.NodeSettings{Pids: 100, TmpfsExec: true, DnsServers: []string{"9.9.9.9"}, UploadLimitMib: new(uint32(50)), PullMaxRedirects: new(uint32(2))}
	if got := push(t, c, h, db, local); got.GetStatus() != statusApplied {
		t.Fatal(got)
	}
	c.locked = true
	remote := &daemonv1.NodeSettings{TmpfsSizeMib: 200, Pids: 200, DnsServers: []string{"1.1.1.1"}, BridgeMtu: 1400, ChownOnStart: true, ConsoleLinesPerSecond: 10, ConsoleBacklogLines: 10,
		UploadLimitMib: new(uint32(60)), PullPrivateAllowlist: []*daemonv1.PullAllowEntry{{Host: "10.0.0.5", Ports: []uint32{443}}}, PullPlainHttp: daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_ALL,
		PullMaxRedirects: new(uint32(9)), SftpReadOnly: true, Daemon: block(parseSettings(t, `{"log_max_file":5}`))}
	if got := push(t, c, h, db, remote); got.GetStatus() != statusApplied {
		t.Fatal(got)
	}
	stored, err := db.NodeSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := proto.CloneOf(local)
	want.SettingsRevision, want.SftpReadOnly = h.revision, true
	if !proto.Equal(stored, want) {
		t.Errorf("stored %v\nwant   %v", stored, want)
	}
	fields := append(slices.Clone(lockedSinceV113), "log_max_file")
	status, _ := os.ReadFile(filepath.Join(h.dir, remoteSettingsStatus))
	if want := "revision 2: " + strings.Join(fields, ", "); string(status) != want || !strings.Contains(h.logs.String(), "log_max_file") {
		t.Errorf("status %q, want %q", status, want)
	}
	if got := runtimeChecks(config.Config{StateDir: h.dir, NoRemoteSettings: true}); got[len(got)-1].Status != doctor.Warning {
		t.Errorf("doctor %+v", got[len(got)-1])
	}
	// A field that is always the panel's never appears.
	for _, name := range []string{"container_access", "protected_tuples", "sftp_read_only", "pull_disabled"} {
		if slices.Contains(lockedNodeSettings("v1.13"), name) {
			t.Errorf("%s is locked", name)
		}
	}
	if got := lockedNodeSettings("v1.12"); !slices.Equal(got, lockedFields) {
		t.Errorf("v1.12 locks %v", got)
	}
}

// A single value that is set on the node is reported, not refused.
//
// Task: TASK-0582
func TestIgnoredValuesAreReported(t *testing.T) {
	c, h, db := remoteController(t, "--log-max-file=4")
	h.want("change", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: block(parseSettings(t, `{"log_max_file":5,"log_max_size_mib":20}`))}), statusApplied)
	if got := h.config(); got.LogMaxFile != 4 || got.LogMaxSize != "20m" {
		t.Errorf("in force %d, %s", got.LogMaxFile, got.LogMaxSize)
	}
	local := h.local
	check := func() doctor.Check {
		return remoteSettingsCheck("v1.13", local, doctor.Check{ID: "remote_settings", Status: doctor.OK, Detail: "enabled"})
	}
	if got := check(); got.Status != doctor.Warning || !strings.Contains(got.Detail, "not applied at revision 1: log_max_file") {
		t.Errorf("doctor %+v", got)
	}
	if n := strings.Count(h.logs.String(), "panel values not applied"); n != 1 {
		t.Errorf("logged %d times", n)
	}
	h.want("without it", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: block(parseSettings(t, `{"log_max_size_mib":20}`))}), statusApplied)
	if got := check(); got.Status != doctor.OK {
		t.Errorf("doctor %+v", got)
	}
}

// halvod doctor is another process: it sees the values in force and what
// became of the last change.
//
// Task: TASK-0582 AC-02
func TestDoctorKnowsTheRemoteSettings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		check := func() doctor.Check {
			return remoteSettingsCheck("v1.13", h.local, doctor.Check{ID: "remote_settings", Status: doctor.OK})
		}
		h.want("change", h.deliver(`{"listen":":9443"}`), statusApplied)
		if got := firewallPorts(withStoredRemote("v1.13", h.local)); !slices.Equal(got, []int{9443, 2022}) || check().Status != doctor.OK {
			t.Errorf("firewall ports %v, check %+v", got, check())
		}
		if got := withStoredRemote("v1.12", h.local); got.Listen != ":8443" || remoteSettingsCheck("v1.12", h.local, doctor.Check{}).Detail != "" {
			t.Errorf("v1.12: %s", got.Listen)
		}
		h.net.refuse(":25565", syscall.EADDRINUSE)
		h.want("refused", h.deliver(`{"listen":":25565"}`), statusRejected, "listen=daemon_port_in_use")
		if got := check(); got.Status != doctor.Warning || !strings.Contains(got.Detail, "refused: listen (daemon_port_in_use)") {
			t.Errorf("after a refusal %+v", got)
		}
		h.want("change", h.deliver(`{"listen":":9444"}`), statusApplied)
		synctest.Sleep(linkReturn)
		h.tick(t.Context())
		if got := check(); got.Status != doctor.Warning || !strings.Contains(got.Detail, "taken back") {
			t.Errorf("after a rollback %+v", got)
		}
		if err := os.WriteFile(filepath.Join(h.dir, remoteStateFile), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := check(); got.Status != doctor.Warning || !strings.Contains(got.Detail, "not readable") || withStoredRemote("v1.13", h.local).Listen != ":8443" {
			t.Errorf("with a damaged file %+v", got)
		}
	})
}

// Every setting has one row with its source, and none shows a secret (S-13).
//
// Task: TASK-0582 AC-01
func TestEveryRowIsReportedWithItsSource(t *testing.T) {
	h := newRemoteTest(t, "--no-remote-download", "--log-max-file=4")
	h.local.Settings = append(slices.Clone(h.local.Settings), config.Setting{Flag: "token", Value: "halvo_secret", Secret: true}, config.Setting{Flag: "zz-two-lines", Value: "a\nb"})
	h.want("change", h.deliver(`{"listen":":9443"}`), statusApplied)
	stored := &daemonv1.NodeSettings{Pids: 100, DnsServers: []string{"9.9.9.9", "1.1.1.1"}, UploadLimitMib: new(uint32(0)), Macvlan: &daemonv1.MacvlanPool{Subnet: "192.0.2.0/24", Gateway: "192.0.2.1", IpRange: "192.0.2.128/25"},
		PullPrivateAllowlist: []*daemonv1.PullAllowEntry{{Host: "10.0.0.5", Ports: []uint32{80, 443}}}, PullPlainHttp: daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_PRIVATE}
	base := &daemonv1.NodeRuntimeReport{IoWeightSupported: true}
	report := h.nodeRuntime(func(context.Context) (*daemonv1.NodeSettings, error) { return stored, nil }, func(context.Context) *daemonv1.NodeRuntimeReport { return base })(t.Context())
	if !report.GetIoWeightSupported() || !slices.Equal(report.GetLockedFields(), []string{"log_max_file"}) || !proto.Equal(report.GetNodeSettingsOutcome(), h.answer(h.revision)) {
		t.Errorf("report %v", report)
	}
	got := map[string]string{}
	for _, r := range report.GetDaemonSettings() {
		if _, twice := got[r.GetKey()]; twice || !regexp.MustCompile(`^[a-z0-9_]{1,64}$`).MatchString(r.GetKey()) {
			t.Errorf("row %q", r.GetKey())
		}
		value := "(none)"
		if r.Value != nil {
			value = r.GetValue()
		}
		got[r.GetKey()] = strings.ToLower(strings.TrimPrefix(r.GetSource().String(), "DAEMON_SETTING_SOURCE_")) + " " + value
	}
	for key, want := range map[string]string{
		"listen": "remote :9443", "sftp_listen": "default :2022", "log_max_file": "flag 4", "timezone": "default " + ResolveTimezone("").Name, "installer_memory_mib": "default 1024m", "disk_check_interval_seconds": "default 60s", "edge": "default none", "trusted_proxies": "default ",
		"no_remote_download": "flag true", "disk_reserve": "default 1GiB", "token": "default (none)", "registry_auth_file": "default (none)",
		"pids": "remote 100", "tmpfs_size_mib": "default 100", "tmpfs_exec": "default false", "dns_servers": "remote 9.9.9.9,1.1.1.1", "upload_limit_mib": "remote 0",
		"macvlan": "remote 192.0.2.0/24,192.0.2.1,192.0.2.128/25", "pull_private_allowlist": "remote 10.0.0.5 80,10.0.0.5 443", "pull_plain_http": "remote private", "pull_max_redirects": "default 5",
		"disk_overallocation_percent": "default 0",
	} {
		if got[key] != want {
			t.Errorf("%s: %q, want %q", key, got[key], want)
		}
	}
	for _, name := range slices.Concat(daemonsettings.Fields(), lockedNodeSettings("v1.13")) {
		if _, ok := got[name]; !ok {
			t.Errorf("%s has no row; there are %v", name, slices.Sorted(maps.Keys(got)))
		}
	}
	if _, ok := got["zz_two_lines"]; ok {
		t.Error("a value the panel would refuse the whole report for")
	}
	for _, flag := range slices.Collect(maps.Keys(got)) {
		if strings.Contains(got[flag], "secret") {
			t.Errorf("%s shows a secret", flag)
		}
	}
	long := strings.Repeat("x", maxSettingValue)
	rows := []*daemonv1.EffectiveDaemonSetting{row("a", long, 1), row("b", long+"x", 1), row("c", "line\nbreak", 1), row("d", long, 1), row("e", long, 1), row("f", long, 1), row("g", "ok", 1)}
	var keys []string
	for _, r := range boundedRows(rows) {
		keys = append(keys, r.GetKey())
	}
	if !slices.Equal(keys, []string{"a", "d", "e", "g"}) {
		t.Errorf("bounded rows %v", keys)
	}
}

// The level of the process logger follows the panel.
//
// Task: TASK-0582 AC-01
func TestLogLevelChangesLive(t *testing.T) {
	var out bytes.Buffer
	logger, _, err := ConfigureLogger(&out, "", slog.LevelInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer processLevel.Set(slog.LevelInfo)
	logger.Debug("before")
	processLevel.Set(slog.LevelDebug)
	logger.Debug("after")
	if strings.Contains(out.String(), "before") || !strings.Contains(out.String(), "after") {
		t.Errorf("log %q", out.String())
	}
}

// Task: TASK-0582 AC-01
func TestDiskCheckIntervalChangesLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		rounds := 0
		go h.everyDiskCheck(ctx, func() { rounds++ })
		synctest.Sleep(3 * time.Minute)
		if rounds != 3 {
			t.Fatalf("%d rounds in 3 minutes", rounds)
		}
		h.want("change", h.deliver(`{"disk_check_interval_seconds":10}`), statusApplied)
		synctest.Sleep(time.Minute)
		if rounds != 9 {
			t.Fatalf("%d rounds after a minute of 10 seconds each", rounds)
		}
	})
}

// A pull never reaches the ports the daemon has at that moment: those of the
// setting, the previous ones while they are open, and a new one after a change.
//
// Task: TASK-0582 AC-02
func TestPullsReachNoPortOfTheDaemon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		public := &publicPulls{own: h.ownPorts}
		denied := func(what string, ports ...uint16) {
			t.Helper()
			if _, err := public.client(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, port := range ports {
				for _, address := range []netip.Addr{netip.IPv4Unspecified(), netip.IPv6Unspecified()} {
					if want := netip.AddrPortFrom(address, port).String(); !slices.Contains(strings.Split(public.key, ","), want) {
						t.Errorf("%s: a pull may reach %s; denied are %s", what, want, public.key)
					}
				}
			}
		}
		denied("at the start", 8443, 2022)
		h.want("change", h.deliver(`{"listen":":9443","sftp_listen":":2222"}`), statusApplied)
		denied("after a change", 8443, 2022, 9443, 2222)
		h.runs()
		h.link()
		synctest.Sleep(listenerOverlap)
		denied("after the overlap", 9443, 2222)
		if strings.Contains(public.key, "0.0.0.0:8443") {
			t.Error("a port the daemon gave up is still denied")
		}
	})
}
