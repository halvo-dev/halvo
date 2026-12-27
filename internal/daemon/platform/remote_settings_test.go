package platform

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func lockedManager(t *testing.T, c *nodeSettingsController, db *store.Store) *server.Manager {
	t.Helper()
	manager, err := server.New(t.Context(), server.Options{Store: db, Runtime: settingsRuntime{}, Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 40, nil }, 1<<30, 1<<20), GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
		return nil, runtime.Failure("not_found")
	}, NodeSettings: c.Outcome})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	return manager
}

// SPEC-0014 AC-12, D59 (negative case 3): with --no-remote-settings every
// ApplyNodeSettings, Hello and GetServer snapshot is applied with the local
// values of the operator-tunable fields, persisted and acknowledged at its
// revision (the SPEC-0007 D67 retry loop ends); container_access,
// protected_tuples, sftp_read_only and pull_disabled come from the panel; a
// locked field that would be invalid never fails the command (D69).
// AC: SPEC-0014 AC-12
func TestNoRemoteSettingsLocksOnlyOperatorFields(t *testing.T) {
	c, _, db := settingsHarness(t)
	mode := &sftpModeRecorder{}
	c.sftp = mode
	address := settingsAddress(t)
	pool := &daemonv1.MacvlanPool{Subnet: "192.0.2.0/24", Gateway: "192.0.2.1", IpRange: "192.0.2.128/25"}
	local := &daemonv1.NodeSettings{SettingsRevision: 1, DiskOverallocationPercent: 50, MemoryOverallocationPercent: 20, ReservedSharedCores: 2, MemoryReserveMib: 2048, BackupUploadLimitKib: 100, BackupDownloadLimitKib: 200, BackupLocalMaxBytes: 2 << 30, Macvlan: pool,
		ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: address, Port: 3306}}}
	if err := c.Hello(t.Context(), local); err != nil {
		t.Fatal(err)
	}
	c.locked = true
	manager := lockedManager(t, c, db)
	// The panel changes every field; reserved_shared_cores 0 and
	// memory_reserve_mib 1 are out of range and would refuse the snapshot
	// if they were applied.
	remote := &daemonv1.NodeSettings{SettingsRevision: 2, DiskOverallocationPercent: 900, MemoryOverallocationPercent: 900, ReservedSharedCores: 0, MemoryReserveMib: 1, BackupUploadLimitKib: 1, BackupDownloadLimitKib: 2, BackupLocalMaxBytes: 5 << 30,
		Macvlan: &daemonv1.MacvlanPool{Subnet: "198.51.100.0/24", Gateway: "198.51.100.1", IpRange: "198.51.100.0/24"}, SftpReadOnly: true, PullDisabled: true,
		ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}, {Port: 25432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: address, Port: 3307}}}
	reply, err := manager.Submit(t.Context(), settingsPush(remote))
	if err != nil {
		t.Fatal(err)
	}
	if reply.GetCommandResult().GetErrorCode() != "" || reply.GetCommandResult().GetNodeSettings().GetSettingsRevision() != 2 {
		t.Fatalf("revision 2 not acknowledged: %v", reply)
	}
	stored, err := db.NodeSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := proto.Clone(remote).(*daemonv1.NodeSettings)
	want.DiskOverallocationPercent, want.MemoryOverallocationPercent, want.ReservedSharedCores, want.MemoryReserveMib = 50, 20, 2, 2048
	want.BackupUploadLimitKib, want.BackupDownloadLimitKib, want.BackupLocalMaxBytes, want.Macvlan = 100, 200, 2<<30, pool
	if !proto.Equal(stored, want) {
		t.Fatalf("stored %v\nwant   %v", stored, want)
	}
	if applied, err := db.AppliedSettingsRevision(t.Context()); err != nil || applied != 2 {
		t.Fatal("applied revision", applied, err)
	}
	if !mode.current(t) {
		t.Fatal("sftp_read_only not applied under --no-remote-settings")
	}
	// Hello and the GetServer snapshot (Snapshot) take the same path.
	remote.SettingsRevision, remote.SftpReadOnly, remote.ContainerAccess = 3, false, nil
	if err = c.Hello(t.Context(), remote); err != nil {
		t.Fatal(err)
	}
	remote = proto.Clone(remote).(*daemonv1.NodeSettings)
	remote.SettingsRevision, remote.DiskOverallocationPercent = 4, 1
	if err = c.Snapshot(t.Context(), remote); err != nil {
		t.Fatal(err)
	}
	stored, _ = db.NodeSettings(t.Context())
	if stored.GetSettingsRevision() != 4 || stored.GetDiskOverallocationPercent() != 50 || stored.GetMemoryReserveMib() != 2048 || len(stored.GetContainerAccess()) != 0 || len(stored.GetProtectedTuples()) != 2 || mode.current(t) || !proto.Equal(stored.GetMacvlan(), pool) {
		t.Fatalf("after Hello and GetServer: %v", stored)
	}
	if applied, _ := db.AppliedSettingsRevision(t.Context()); applied != 4 {
		t.Fatal("applied revision", applied)
	}
}

// A node that runs locked from its first Hello has no stored values: the
// panel defaults stand in, so the snapshot is valid and its security fields
// apply (a container_access grant is not dropped).
func TestNoRemoteSettingsFirstHelloUsesDefaults(t *testing.T) {
	c, _, db := settingsHarness(t)
	c.locked = true
	address := settingsAddress(t)
	remote := &daemonv1.NodeSettings{SettingsRevision: 7, DiskOverallocationPercent: 999, ReservedSharedCores: 0, MemoryReserveMib: 0, Macvlan: &daemonv1.MacvlanPool{Subnet: "198.51.100.0/24", Gateway: "198.51.100.1", IpRange: "198.51.100.0/24"},
		ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: address, Port: 3306}}}
	if err := c.Hello(t.Context(), remote); err != nil {
		t.Fatal(err)
	}
	stored, err := db.NodeSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if stored.GetSettingsRevision() != 7 || stored.GetDiskOverallocationPercent() != 0 || stored.GetReservedSharedCores() != 1 || stored.GetMemoryReserveMib() != 1024 || stored.GetMacvlan() != nil || len(stored.GetContainerAccess()) != 1 || stored.GetContainerAccess()[0].GetPort() != 3306 {
		t.Fatalf("stored %v", stored)
	}
	if err = c.guard.Require(); err != nil {
		t.Fatal("start gate closed after a locked Hello:", err)
	}
}

// Without the switch the panel's values apply as before.
func TestRemoteSettingsEnabledAppliesPanelValues(t *testing.T) {
	c, _, db := settingsHarness(t)
	s := &daemonv1.NodeSettings{SettingsRevision: 1, DiskOverallocationPercent: 300, ReservedSharedCores: 4, MemoryReserveMib: 4096}
	if err := c.Hello(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if stored, _ := db.NodeSettings(t.Context()); stored.GetDiskOverallocationPercent() != 300 || stored.GetReservedSharedCores() != 4 {
		t.Fatalf("stored %v", stored)
	}
}

// localSettings repairs stored values a locked node could not use.
func TestLocalSettingsRepairsInvalidStoredValues(t *testing.T) {
	previous := &daemonv1.NodeSettings{DiskOverallocationPercent: 5000, ReservedSharedCores: 0, BackupUploadLimitKib: 9}
	got := localSettings(&daemonv1.NodeSettings{SettingsRevision: 3, SftpReadOnly: true}, previous)
	if got.GetDiskOverallocationPercent() != 0 || got.GetReservedSharedCores() != 1 || got.GetMemoryReserveMib() != 1024 || got.GetBackupUploadLimitKib() != 9 || !got.GetSftpReadOnly() || got.GetSettingsRevision() != 3 {
		t.Fatalf("%v", got)
	}
	if previous.GetDiskOverallocationPercent() != 5000 {
		t.Fatal("stored settings modified")
	}
}

// D37, D59: NodeRuntimeReport carries the state and exactly the operator
// fields; the always-applied fields are never listed (TASK-0128 m1).
func TestNodeRuntimeReportLockedFields(t *testing.T) {
	if r := nodeRuntimeReport(false); r.GetRemoteSettingsDisabled() || len(r.GetLockedFields()) != 0 {
		t.Fatalf("enabled: %v", r)
	}
	r := nodeRuntimeReport(true)
	if !r.GetRemoteSettingsDisabled() || len(r.GetLockedFields()) != 8 || len(r.GetLockedFields()) > 16 {
		t.Fatalf("disabled: %v", r)
	}
	fields := (&daemonv1.NodeSettings{}).ProtoReflect().Descriptor().Fields()
	for _, name := range r.GetLockedFields() {
		if fields.ByName(protoreflect.Name(name)) == nil || len(name) > 64 {
			t.Fatalf("%q is not a NodeSettings field", name)
		}
	}
	for _, never := range []string{"container_access", "protected_tuples", "sftp_read_only", "pull_disabled", "settings_revision"} {
		if slices.Contains(r.GetLockedFields(), never) {
			t.Fatalf("%s is locked", never)
		}
	}
	r.LockedFields[0] = "changed"
	if lockedFields[0] == "changed" {
		t.Fatal("report aliases lockedFields")
	}
}

// The report is sent only by a daemon that speaks NodeLink v1.10 (D55).
func TestSpeaksRuntimeReports(t *testing.T) {
	for contract, want := range map[string]bool{"v1.9": false, "v1.8": false, "v1.10": true, "v1.11": true, "v2.0": true, "": false, "v1": false, "vx.y": false} {
		if speaksRuntimeReports(contract) != want {
			t.Errorf("%q: want %v", contract, want)
		}
	}
}

// Review M3: a locked snapshot whose panel values differ is still
// acknowledged, but logged once per revision with the field names and kept
// for the doctor; an identical snapshot logs nothing and clears the status.
func TestNoRemoteSettingsLogsIgnoredPanelValues(t *testing.T) {
	c, _, _ := settingsHarness(t)
	var logs bytes.Buffer
	c.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	c.stateDir = t.TempDir()
	base := &daemonv1.NodeSettings{SettingsRevision: 1, DiskOverallocationPercent: 50, ReservedSharedCores: 2, MemoryReserveMib: 2048}
	if err := c.Hello(t.Context(), base); err != nil {
		t.Fatal(err)
	}
	c.locked = true
	remote := proto.Clone(base).(*daemonv1.NodeSettings)
	remote.SettingsRevision, remote.DiskOverallocationPercent, remote.Macvlan = 2, 900, &daemonv1.MacvlanPool{Subnet: "198.51.100.0/24", Gateway: "198.51.100.1", IpRange: "198.51.100.0/24"}
	for range 2 { // Hello, then the same revision again (GetServer)
		if err := c.Hello(t.Context(), remote); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logs.String(), "panel values not applied"); n != 1 || !strings.Contains(logs.String(), `"fields":["disk_overallocation_percent","macvlan"]`) || !strings.Contains(logs.String(), `"settings_revision":2`) {
		t.Fatalf("log %s", logs.String())
	}
	status, err := os.ReadFile(filepath.Join(c.stateDir, remoteSettingsStatus))
	if err != nil || string(status) != "revision 2: disk_overallocation_percent, macvlan" {
		t.Fatalf("status %q %v", status, err)
	}
	checks := runtimeChecks(config.Config{StateDir: c.stateDir, NoRemoteSettings: true})
	remoteCheck := checks[len(checks)-1]
	if remoteCheck.ID != "remote_settings" || remoteCheck.Status != doctor.Warning || !strings.Contains(remoteCheck.Detail, "panel values not applied at revision 2: disk_overallocation_percent, macvlan") {
		t.Fatalf("doctor %+v", remoteCheck)
	}
	logs.Reset()
	same := proto.Clone(base).(*daemonv1.NodeSettings)
	same.SettingsRevision = 3
	if err = c.Hello(t.Context(), same); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Fatalf("identical snapshot logged: %s", logs.String())
	}
	if status, _ = os.ReadFile(filepath.Join(c.stateDir, remoteSettingsStatus)); len(status) != 0 {
		t.Fatalf("status kept: %q", status)
	}
}

// Review m1: the UpdateResources check of a locked node runs after the
// substitution, as apply does; unlocked it is the plain check.
func TestValidSnapshot(t *testing.T) {
	c, _, _ := settingsHarness(t)
	bad := &daemonv1.NodeSettings{ReservedSharedCores: 0, MemoryReserveMib: 1}
	if c.ValidSnapshot(bad) {
		t.Fatal("unlocked: out-of-range accepted")
	}
	c.locked = true
	if !c.ValidSnapshot(bad) {
		t.Fatal("locked: an out-of-range locked field fails the command")
	}
}

// Review M2: the locked backup limits come from the stored settings.
func TestLockedBackupLimits(t *testing.T) {
	c, _, db := settingsHarness(t)
	limits := lockedBackupLimits(db)
	if up, down, ok := limits(t.Context()); !ok || up != 0 || down != 0 {
		t.Fatal("fresh node", up, down, ok)
	}
	if err := c.Hello(t.Context(), &daemonv1.NodeSettings{SettingsRevision: 1, ReservedSharedCores: 1, MemoryReserveMib: 1024, BackupUploadLimitKib: 100, BackupDownloadLimitKib: 55}); err != nil {
		t.Fatal(err)
	}
	if up, down, ok := limits(t.Context()); !ok || up != 100 || down != 55 {
		t.Fatal(up, down, ok)
	}
}
