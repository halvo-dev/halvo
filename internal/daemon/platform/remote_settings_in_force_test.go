package platform

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

// panelView is what the panel shows: the last report, with the node settings
// that were stored when it was asked for. The NodeLink may take them at any time
// from then on, so this is the oldest report that the panel can be left with.
type panelView struct {
	*remoteTest
	seen *daemonv1.NodeSettings
}

func watchReports(t *testing.T, h *remoteTest, db *store.Store) *panelView {
	t.Helper()
	v := &panelView{remoteTest: h}
	h.report = func() {
		h.reports.Add(1)
		stored, err := db.NodeSettings(t.Context())
		if err != nil {
			t.Error(err)
		}
		v.seen = stored
	}
	return v
}

func (v *panelView) shown() map[string]*daemonv1.EffectiveDaemonSetting {
	report := v.nodeRuntime(func(context.Context) (*daemonv1.NodeSettings, error) { return v.seen, nil },
		func(context.Context) *daemonv1.NodeRuntimeReport { return &daemonv1.NodeRuntimeReport{} })(v.t.Context())
	rows := map[string]*daemonv1.EffectiveDaemonSetting{}
	for _, r := range report.GetDaemonSettings() {
		rows[r.GetKey()] = r
	}
	return rows
}

// wantShown compares every row with the settings that are stored now, and the
// row of field with value.
func (v *panelView) wantShown(what string, db *store.Store, field, value string) {
	v.t.Helper()
	stored, err := db.NodeSettings(v.t.Context())
	if err != nil {
		v.t.Fatal(err)
	}
	shown := v.shown()
	for _, r := range v.nodeSettingRows(stored) {
		if !proto.Equal(shown[r.GetKey()], r) {
			v.t.Errorf("%s: the panel shows %v, in force is %v", what, shown[r.GetKey()], r)
		}
	}
	if got := shown[field].GetValue(); got != value {
		v.t.Errorf("%s: the panel shows %s = %q, want %q", what, field, got, value)
	}
}

var nodeSettingSamples = []struct {
	field, value string
	settings     *daemonv1.NodeSettings
}{
	{"disk_overallocation_percent", "40", &daemonv1.NodeSettings{DiskOverallocationPercent: 40}},
	{"memory_overallocation_percent", "30", &daemonv1.NodeSettings{MemoryOverallocationPercent: 30}},
	{"reserved_shared_cores", "2", &daemonv1.NodeSettings{ReservedSharedCores: 2, MemoryReserveMib: 1024}},
	{"memory_reserve_mib", "2048", &daemonv1.NodeSettings{ReservedSharedCores: 1, MemoryReserveMib: 2048}},
	{"backup_upload_limit_kib", "2000", &daemonv1.NodeSettings{BackupUploadLimitKib: 2000}},
	{"backup_download_limit_kib", "3000", &daemonv1.NodeSettings{BackupDownloadLimitKib: 3000}},
	{"backup_local_max_bytes", "1073741824", &daemonv1.NodeSettings{BackupLocalMaxBytes: 1 << 30}},
	{"macvlan", "192.0.2.0/24,192.0.2.1,192.0.2.128/25", &daemonv1.NodeSettings{Macvlan: &daemonv1.MacvlanPool{Subnet: "192.0.2.0/24", Gateway: "192.0.2.1", IpRange: "192.0.2.128/25"}}},
	{"tmpfs_size_mib", "200", &daemonv1.NodeSettings{TmpfsSizeMib: 200}},
	{"tmpfs_exec", "true", &daemonv1.NodeSettings{TmpfsExec: true}},
	{"pids", "300", &daemonv1.NodeSettings{Pids: 300}},
	{"dns_servers", "9.9.9.9", &daemonv1.NodeSettings{DnsServers: []string{"9.9.9.9"}}},
	{"bridge_mtu", "1400", &daemonv1.NodeSettings{BridgeMtu: 1400}},
	{"chown_on_start", "true", &daemonv1.NodeSettings{ChownOnStart: true}},
	{"console_lines_per_second", "100", &daemonv1.NodeSettings{ConsoleLinesPerSecond: 100}},
	{"console_backlog_lines", "200", &daemonv1.NodeSettings{ConsoleBacklogLines: 200}},
	{"upload_limit_mib", "50", &daemonv1.NodeSettings{UploadLimitMib: new(uint32(50))}},
	{"pull_private_allowlist", "10.0.0.5 443", &daemonv1.NodeSettings{PullPrivateAllowlist: []*daemonv1.PullAllowEntry{{Host: "10.0.0.5", Ports: []uint32{443}}}}},
	{"pull_plain_http", "private", &daemonv1.NodeSettings{PullPlainHttp: daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_PRIVATE}},
	{"pull_max_redirects", "2", &daemonv1.NodeSettings{PullMaxRedirects: new(uint32(2))}},
}

// After a change of any node setting, and after it is taken back, the last
// report has the values in force.
//
// Task: TASK-0722 AC-01, AC-03
func TestTheReportAfterAChangeHasTheValuesInForce(t *testing.T) {
	covered := []string{}
	for _, tc := range nodeSettingSamples {
		covered = append(covered, tc.field)
		t.Run(tc.field, func(t *testing.T) {
			c, h, db := remoteController(t)
			v := watchReports(t, h, db)
			h.want("start", push(t, c, h, db, &daemonv1.NodeSettings{}), statusApplied)
			before := v.shown()[tc.field].GetValue()
			if before == tc.value {
				t.Fatal("the sample is the default")
			}
			for _, step := range []struct {
				what, value string
				settings    *daemonv1.NodeSettings
				reports     int32
			}{
				// One for the answer to the revision, one for the values.
				{"change", tc.value, tc.settings, 2},
				{"the same values again", tc.value, proto.CloneOf(tc.settings), 1},
				{"taken back", before, &daemonv1.NodeSettings{}, 2},
			} {
				h.reports.Store(0)
				h.want(step.what, push(t, c, h, db, step.settings), statusApplied)
				v.wantShown(step.what, db, tc.field, step.value)
				if got := h.reports.Load(); got != step.reports {
					t.Errorf("%s: %d reports, want %d", step.what, got, step.reports)
				}
			}
			// The same snapshot arrives again with every Hello.
			h.reports.Store(0)
			if _, err := c.Apply(t.Context(), &daemonv1.NodeSettings{SettingsRevision: h.revision, ReservedSharedCores: 1, MemoryReserveMib: 1024}); err != nil || h.reports.Load() != 0 {
				t.Errorf("a repeated snapshot: %d reports, %v", h.reports.Load(), err)
			}
		})
	}
	if fields := lockedNodeSettings("v1.13"); !slices.Equal(covered, fields) {
		t.Errorf("samples for %v, rows for %v", covered, fields)
	}
}

// What a snapshot changes is reported also when parts of it are refused.
//
// Task: TASK-0722 AC-02, AC-03
func TestTheReportAfterARefusedChangeHasTheValuesInForce(t *testing.T) {
	good := func() *daemonv1.DaemonSettings { return block(parseSettings(t, `{"log_max_file":5}`)) }
	for _, tc := range []struct {
		name         string
		settings     *daemonv1.NodeSettings
		refused      []string
		pids         string
		pidsInForce  uint32
		mostReported int32
	}{
		{"a field outside the block", &daemonv1.NodeSettings{Daemon: good(), Pids: 300, DnsServers: []string{"127.0.0.53"}},
			[]string{"dns_servers=daemon_address_unavailable"}, "300", 300, 3},
		{"the block", &daemonv1.NodeSettings{Daemon: block(parseSettings(t, `{"log_max_file":99}`)), Pids: 300},
			[]string{"log_max_file=daemon_setting_out_of_range"}, "300", 300, 3},
		{"the whole rest", &daemonv1.NodeSettings{Daemon: good(), Pids: 300, DiskOverallocationPercent: 9999},
			[]string{"disk_overallocation_percent=daemon_setting_out_of_range", "pids=daemon_setting_out_of_range"}, "100", 100, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h, db := remoteController(t)
			v := watchReports(t, h, db)
			h.want("start", push(t, c, h, db, &daemonv1.NodeSettings{Daemon: good(), Pids: 100}), statusApplied)
			h.reports.Store(0)
			h.want("change", push(t, c, h, db, tc.settings), statusRejected, tc.refused...)
			v.wantShown("change", db, "pids", tc.pids)
			if stored, err := db.NodeSettings(t.Context()); err != nil || stored.GetPids() != tc.pidsInForce {
				t.Errorf("stored %v, %v", stored, err)
			}
			if got := v.shown()["log_max_file"].GetValue(); got != "5" {
				t.Errorf("log_max_file is shown as %s", got)
			}
			if got := h.reports.Load(); got > tc.mostReported {
				t.Errorf("%d reports, want at most %d", got, tc.mostReported)
			}
		})
	}
}

// A value of the node stays in the report, and the rest follows the panel.
//
// Task: TASK-0722 AC-02, AC-03
func TestTheReportWithLockedFieldsHasTheValuesInForce(t *testing.T) {
	change := func() *daemonv1.NodeSettings {
		return &daemonv1.NodeSettings{Pids: 300, PullMaxRedirects: new(uint32(9))}
	}
	t.Run("all of them", func(t *testing.T) {
		c, h, db := remoteController(t, "--no-remote-settings")
		v := watchReports(t, h, db)
		c.locked = false // before the operator turned it on
		h.want("start", push(t, c, h, db, &daemonv1.NodeSettings{Pids: 100}), statusApplied)
		c.locked = true
		h.reports.Store(0)
		h.want("change", push(t, c, h, db, change()), statusApplied)
		v.wantShown("change", db, "pids", "100")
		if got := h.reports.Load(); got != 1 {
			t.Errorf("%d reports although no value changed, want 1", got)
		}
	})
	t.Run("one of them", func(t *testing.T) {
		c, h, db := remoteController(t, "--pull-max-redirects=3")
		v := watchReports(t, h, db)
		h.want("change", push(t, c, h, db, change()), statusApplied)
		v.wantShown("the free field", db, "pids", "300")
		v.wantShown("the locked field", db, "pull_max_redirects", "3")
	})
}
