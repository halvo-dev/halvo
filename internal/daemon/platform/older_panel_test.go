package platform

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/link"
)

// The names that the panel of 1.0.0-beta.1 knows in a runtime report. It drops
// the whole report over any other.
var lockedInBeta1 = []string{
	"disk_overallocation_percent", "memory_overallocation_percent", "reserved_shared_cores", "memory_reserve_mib",
	"backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes", "macvlan",
}

// With the panel rolled back, the daemon keeps the settings that the newer panel
// gave it: the older one sends no block, and that is no order to go back to the
// defaults, which would move the listeners. Its reports have only what that
// panel knows. A restart changes nothing, also when a server reads its spec, and
// the node settings with it, before the first Hello; nor does such an answer of a
// panel that was updated and still has the older version of the node. The next
// update of the panel takes over again.
//
// Task: TASK-0674 AC-02, AC-04
func TestAnOlderPanelLeavesTheDaemonSettings(t *testing.T) {
	for name, args := range map[string][]string{"set in the panel": nil, "locked on the node": {"--log-max-file=7"}} {
		t.Run(name, func(t *testing.T) {
			c, h, db := remoteController(t, args...)
			spoken := "v1.13"
			h.contract = func() string { return spoken }
			h.want("the newer panel", push(t, c, h, db, &daemonv1.NodeSettings{Pids: 100, PullMaxRedirects: new(uint32(2)), Daemon: block(parseSettings(t, `{"listen":":9443","sftp_listen":":2222","trusted_proxies":["192.0.2.0/24"]}`))}), statusApplied)
			h.link()
			both := []string{":2022", ":2222", ":8443", ":9443"} // the former ports stay open for a while
			h.wantOpen("the newer panel", both...)
			before, onDisk := h.config(), h.onDisk()

			spoken = "v1.12"
			report := func() *daemonv1.NodeRuntimeReport {
				return h.nodeRuntime(db.NodeSettings, func(context.Context) *daemonv1.NodeRuntimeReport { return nodeRuntimeReport(false) })(t.Context())
			}
			if got := push(t, c, h, db, &daemonv1.NodeSettings{Pids: 200, SftpReadOnly: true}); !proto.Equal(got, &daemonv1.NodeSettingsOutcome{SettingsRevision: h.revision}) {
				t.Errorf("answer to the older panel %v", got)
			}
			h.wantOpen("the older panel", both...)
			if got := h.config(); got.Listen != before.Listen || got.SftpListen != before.SftpListen {
				t.Errorf("now %s and %s", got.Listen, got.SftpListen)
			}
			if got := h.onDisk(); got.Revision != onDisk.Revision || got.Applied.Listen == nil {
				t.Errorf("stored %+v, was %+v", got, onDisk)
			}
			if stored, err := db.NodeSettings(t.Context()); err != nil || stored.GetPids() != 200 || !stored.GetSftpReadOnly() {
				t.Errorf("the rest of the settings: %v, %v", stored, err)
			}
			if got := report(); !proto.Equal(got, nodeRuntimeReport(false)) {
				t.Errorf("report %v", got)
			}

			h.start(h.local, "v1.13", "node_a", 1)
			h.wantOpen("after a restart", ":2222", ":9443")
			c.remote, h.contract = h.remoteSettings, (&link.Client{}).Contract // no Hello yet
			if err := c.Snapshot(t.Context(), &daemonv1.NodeSettings{SettingsRevision: h.revision, ReservedSharedCores: 1, MemoryReserveMib: 1024, Pids: 300}); err != nil {
				t.Fatal(err)
			}
			h.wantOpen("GetServer before the first Hello", ":2222", ":9443")
			if got := h.config(); got.Listen != before.Listen || got.SftpListen != before.SftpListen || !slices.Equal(got.TrustedProxies, before.TrustedProxies) {
				t.Errorf("after GetServer %s, %s and %v", got.Listen, got.SftpListen, got.TrustedProxies)
			}
			if got := h.onDisk(); got.Revision != onDisk.Revision || got.Applied.Listen == nil || got.Applied.TrustedProxies == nil {
				t.Errorf("after GetServer stored %+v, was %+v", got, onDisk)
			}
			if stored, err := db.NodeSettings(t.Context()); err != nil || stored.GetPids() != 300 {
				t.Errorf("the rest of the settings of GetServer: %v, %v", stored, err)
			}
			if got := report(); !proto.Equal(got, nodeRuntimeReport(false)) {
				t.Errorf("report before the first Hello %v", got)
			}

			spoken = "v1.13"
			h.contract = func() string { return spoken }
			if got := report(); len(got.GetDaemonSettings()) == 0 {
				t.Error("the panel is updated, and the report has no settings")
			}
			h.want("the updated panel", push(t, c, h, db, &daemonv1.NodeSettings{Pids: 200, Daemon: block(parseSettings(t, `{"listen":":7443","sftp_listen":":2222"}`))}), statusApplied)
		})
	}
}

// Task: TASK-0674 AC-02
func TestLockedNamesForAnOlderPanel(t *testing.T) {
	h := newRemoteTest(t, "--no-remote-settings", "--log-max-file=7", "--pull-max-redirects=3")
	next := h.nodeRuntime(func(context.Context) (*daemonv1.NodeSettings, error) { return nil, nil }, func(context.Context) *daemonv1.NodeRuntimeReport { return nodeRuntimeReport(true) })
	if got := next(t.Context()).GetLockedFields(); len(got) <= len(lockedInBeta1) {
		t.Fatalf("a panel of today gets %v", got)
	}
	h.contract = func() string { return "v1.12" }
	if got := next(t.Context()).GetLockedFields(); !slices.Equal(got, lockedInBeta1) {
		t.Errorf("locked %v", got)
	}
	if got := nodeRuntimeReport(true).GetUnsupportedNodeSettings(); len(got) > 0 {
		t.Errorf("unsupported %v: check that the panel of 1.0.0-beta.1 knows them", got)
	}
}
