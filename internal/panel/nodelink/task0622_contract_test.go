package nodelink

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// olderVersions are the negotiated versions below v1.13.
var olderVersions = SupportedContractVersions[1:]

// The panel speaks v1.13 and accepts what older daemons speak: v1.11 is the
// version of the first release, and v1.12 the one a v1.13 daemon falls back to.
//
// Task: TASK-0674 AC-01 AC-02
func TestTASK0674NegotiatedVersions(t *testing.T) {
	want := []string{"v1.13", "v1.12", "v1.11", "v1.10"}
	if ContractVersion != want[0] || !slices.Equal(infra.SupportedContractVersions, want) || !slices.Equal(SupportedContractVersions, want) {
		t.Fatalf("version %s, negotiated %v and %v, want %v", ContractVersion, infra.SupportedContractVersions, SupportedContractVersions, want)
	}
	if want := "contract_version v1.13, v1.12, v1.11 or v1.10 required"; contractRequired != want {
		t.Errorf("the refusal says %q, want %q", contractRequired, want)
	}
	for _, unknown := range []string{"v1.14", "v1.9", "v2.13", ""} {
		if _, ok := ForContract(&daemonv1.Command{CommandId: "cmd_x"}, unknown); ok {
			t.Errorf("a message passed for %q", unknown)
		}
	}
}

// builtShapes are the v1.13 fields with a feature: DeleteServerFiles and its
// outcome (TASK-0622), the tree_id of a backup and of a listed snapshot
// (TASK-0550), the host facts of the reports (TASK-0580), the crash lock window
// and excerpt, and the autostart (TASK-0557), the time zone (TASK-0535), the
// node operations with their outcomes and the text of a bundle (TASK-0581), the
// resumable backup downloads (TASK-0551), the daemon settings, their outcome
// and the values in force (TASK-0539), the startup mode, the installer's rootfs
// and its scratch budget (TASK-0555), the native stop and the signals SIGABRT
// and SIGKILL (TASK-0556), the node settings for the backup exports
// (TASK-0637), the link tokens (TASK-0615), the waiting start (TASK-0653), the
// network modes host and custom with their consent, the network name and the
// port conflict (TASK-0535, TASK-0559), the consent to mount targets in the data directory (TASK-0558),
// the mounts that the last start left out (TASK-0677), the editor limit
// (TASK-0691), the pattern condition and the file names with placeholders of
// config files (TASK-0566), the Hytale sign-in of an egg (TASK-0670), how
// the daemon is installed (TASK-0685), and whether its Docker is rootless
// (TASK-0585).
var builtShapes = []protoreflect.FullName{
	"halvo.daemon.v1.Command.delete_server_files", "halvo.daemon.v1.CommandResult.delete_server_files",
	"halvo.daemon.v1.BackupOutcome.tree_id", "halvo.daemon.v1.SnapshotInfo.tree_id",
	"halvo.daemon.v1.NodeRuntimeReport.swap_accounting", "halvo.daemon.v1.NodeRuntimeReport.interface_addresses",
	"halvo.daemon.v1.NodeResources.load_avg1_permille", "halvo.daemon.v1.NodeResources.load_avg5_permille", "halvo.daemon.v1.NodeResources.load_avg15_permille",
	"halvo.daemon.v1.NodeResources.swap_total_bytes", "halvo.daemon.v1.NodeResources.swap_used_bytes", "halvo.daemon.v1.NodeResources.disks",
	"halvo.daemon.v1.NodeSettings.daemon", "halvo.daemon.v1.NodeSettingsOutcome.status", "halvo.daemon.v1.NodeSettingsOutcome.rejected_fields",
	"halvo.daemon.v1.NodeRuntimeReport.daemon_settings", "halvo.daemon.v1.NodeRuntimeReport.node_settings_outcome",
	"halvo.daemon.v1.CrashPolicy.lock_seconds", "halvo.daemon.v1.CrashPolicy.excerpt_lines", "halvo.daemon.v1.ServerSpec.autostart",
	"halvo.daemon.v1.ServerSpec.timezone",
	"halvo.daemon.v1.ServerSpec.startup_mode", "halvo.daemon.v1.InstallSpec.rootfs", "halvo.daemon.v1.SystemInfo.installer_scratch", "halvo.daemon.v1.SystemInfo.deployment", "halvo.daemon.v1.SystemInfo.docker_mode",
	"halvo.daemon.v1.Command.read_docker_disk_usage", "halvo.daemon.v1.CommandResult.read_docker_disk_usage",
	"halvo.daemon.v1.Command.prune_images", "halvo.daemon.v1.CommandResult.prune_images",
	"halvo.daemon.v1.Command.collect_diagnostics", "halvo.daemon.v1.CommandResult.collect_diagnostics", "halvo.daemon.v1.ConnectRequest.diagnostics_chunk",
	"halvo.daemon.v1.HelloRequest.supports_backup_exports", "halvo.daemon.v1.PrepareBackupDownload.resumable_export",
	"halvo.daemon.v1.OperationEvent.export_progress", "halvo.daemon.v1.OperationEvent.export_ready",
	"halvo.daemon.v1.Command.drop_backup_export", "halvo.daemon.v1.Command.grant_link_token",
	"halvo.daemon.v1.NodeRuntimeReport.host_network_allowed", "halvo.daemon.v1.NodeRuntimeReport.custom_networks",
	"halvo.daemon.v1.NodeRuntimeReport.data_mount_targets_allowed",
	"halvo.daemon.v1.NETWORK_MODE_HOST", "halvo.daemon.v1.NETWORK_MODE_CUSTOM", "halvo.daemon.v1.ServerNetwork.network_name",
	"halvo.daemon.v1.EXIT_REASON_PORT_CONFLICT",
	"halvo.daemon.v1.StopMethod.native", "halvo.daemon.v1.STOP_SIGNAL_SIGABRT", "halvo.daemon.v1.STOP_SIGNAL_SIGKILL",
	"halvo.daemon.v1.NodeSettings.pull_private_allowlist", "halvo.daemon.v1.NodeSettings.pull_plain_http", "halvo.daemon.v1.NodeSettings.pull_max_redirects",
	"halvo.daemon.v1.NodeSettings.backup_export_max_bytes", "halvo.daemon.v1.NodeSettings.backup_archive_digest",
	"halvo.daemon.v1.ServerRuntimeReport.pending_start", "halvo.daemon.v1.ServerRuntimeReport.skipped_mounts",
	"halvo.daemon.v1.NodeSettings.editor_max_bytes",
	"halvo.daemon.v1.ConfigEdit.when_current_matches", "halvo.daemon.v1.ConfigFile.path_template",
	"halvo.daemon.v1.EGG_FEATURE_HYTALE_OAUTH",
}

// closedShapes are the reserved v1.13 fields that stay refused or dropped for
// every node, with the reason. A task that builds one moves it to builtShapes.
var closedShapes = map[protoreflect.FullName]string{
	"halvo.daemon.v1.Command.release_shared_server":         sharedStorage,
	"halvo.daemon.v1.Command.adopt_shared_server":           sharedStorage,
	"halvo.daemon.v1.Command.unrelease_shared_server":       sharedStorage,
	"halvo.daemon.v1.CommandResult.release_shared_server":   sharedStorage,
	"halvo.daemon.v1.CommandResult.adopt_shared_server":     sharedStorage,
	"halvo.daemon.v1.CommandResult.unrelease_shared_server": sharedStorage,
	"halvo.daemon.v1.HelloRequest.storage_pool":             sharedStorage,
	"halvo.daemon.v1.ServerSpec.pool_project_id":            sharedStorage,
	"halvo.daemon.v1.SystemInfo.data_directories":           "a daemon accepts a linked data directory (TASK-0583), but says so only in its log and in halvod doctor",
	"halvo.daemon.v1.ServerResources.io_read_bytes":         liveStats,
	"halvo.daemon.v1.ServerResources.io_write_bytes":        liveStats,
}

const (
	sharedStorage = "the transfer over a storage that both nodes share was not built (TASK-0553 is canceled)"
	liveStats     = "the disk activity comes from the daemon's live stats (TASK-0561); the panel has no use for the copy in the resource report"
)

// Nothing of v1.13 is open or closed by accident: every reserved field and enum
// value is built, or it is named above with the reason why it stays closed.
//
// Task: TASK-0674 AC-01
func TestTASK0674EveryReservedShapeIsBuiltOrClosed(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	open := map[protoreflect.FullName]bool{}
	for message, numbers := range v113Built {
		for _, n := range numbers {
			open[file.Messages().ByName(message.Name()).Fields().ByNumber(n).FullName()] = true
		}
	}
	for enum, numbers := range v113BuiltValues {
		for _, n := range numbers {
			open[file.Enums().ByName(enum.Name()).Values().ByNumber(n).FullName()] = true
		}
	}
	shapes := v113Shapes()
	for name := range shapes {
		reason, closed := closedShapes[name]
		if open[name] == closed {
			t.Errorf("%s: open %v, closed %v; want exactly one", name, open[name], closed)
		}
		if open[name] != slices.Contains(builtShapes, name) {
			t.Errorf("%s: open %v, but builtShapes says otherwise", name, open[name])
		}
		if closed && reason == "" {
			t.Errorf("%s stays closed without a reason", name)
		}
	}
	for name := range closedShapes {
		if !shapes[name] {
			t.Errorf("%s is not reserved for v1.13", name)
		}
	}
}

// The built shapes reach and leave a v1.13 node unchanged. Every other v1.13 shape stays refused or stripped for it, at
// every path, and older nodes still get none of them.
//
// Task: TASK-0622 AC-04, TASK-0550 AC-01, TASK-0555 AC-01 AC-04, TASK-0556 AC-01, TASK-0557 AC-01 AC-02, TASK-0558 AC-02 AC-03, TASK-0559 AC-02, TASK-0580 AC-01, TASK-0581 AC-01, TASK-0551 AC-01, TASK-0535 AC-02, TASK-0539 AC-01, TASK-0637 AC-01 AC-03, TASK-0677 AC-01, TASK-0615 AC-01, TASK-0691 AC-01, TASK-0566 AC-02, TASK-0670 AC-01, TASK-0685 AC-01, TASK-0585 AC-01
func TestTASK0622OnlyBuiltFieldsPassForV113(t *testing.T) {
	shapes, unbuilt := v113Shapes(), v113Shapes()
	for _, name := range builtShapes {
		delete(unbuilt, name)
	}
	if len(unbuilt) != len(shapes)-len(builtShapes) {
		t.Fatal("the built fields are not v1.13 fields")
	}
	passed := map[string]int{}
	for _, root := range []proto.Message{&daemonv1.ConnectResponse{}, &daemonv1.ConnectRequest{}, &daemonv1.HelloResponse{}, &daemonv1.HelloRequest{},
		&daemonv1.GetServerResponse{}, &daemonv1.CommandStatus{}} {
		eachNewShape(root, shapes, func(path string) {
			isBuilt := newShape(root.ProtoReflect(), unbuilt) == ""
			for _, version := range SupportedContractVersions {
				got, ok := ForContract(root, version)
				switch {
				case version == infra.DeleteFilesContractVersion && isBuilt:
					if !ok || !proto.Equal(got, root) {
						t.Errorf("%s is refused for a %s node", path, version)
					}
					passed[string(root.ProtoReflect().Descriptor().Name())]++
				case ok && newShape(got.ProtoReflect(), shapes) != "":
					t.Errorf("%s passes for a %s node", path, version)
				}
			}
		})
	}
	for _, name := range []string{"ConnectResponse", "ConnectRequest", "HelloRequest", "CommandStatus", "GetServerResponse"} {
		if passed[name] == 0 {
			t.Errorf("no built shape in %s was checked", name)
		}
	}
}

// A Hello of a v1.13 node keeps the outcome of a deletion; the same Hello of
// an older (rolled back) node loses only that entry.
//
// Task: TASK-0622 AC-04 AC-06
func TestTASK0622HelloKeepsTheOutcomeOnlyForV113(t *testing.T) {
	hello := &daemonv1.HelloRequest{Commands: []*daemonv1.CommandStatus{
		{CommandId: "a", Result: &daemonv1.CommandResult{CommandId: "a", DeleteServerFiles: &daemonv1.DeleteServerFilesOutcome{
			Results: []*daemonv1.DeletedServerPath{{DeletedEntries: 1}}}}},
		{CommandId: "b", Result: &daemonv1.CommandResult{CommandId: "b"}},
	}}
	for _, version := range SupportedContractVersions {
		got, newer, ok := helloForContract(hello, version)
		want := 1
		if version == infra.DeleteFilesContractVersion {
			want = 2
		}
		if !ok || len(got.GetCommands()) != want || newer.entries.count != 2-want {
			t.Errorf("%s: %v, %d entries, dropped %d", version, ok, len(got.GetCommands()), newer.entries.count)
		}
	}
}

// v113Built lists only fields that are otherwise refused or dropped.
func TestTASK0622BuiltFieldsAreV113Fields(t *testing.T) {
	want := map[protoreflect.FullName][]protoreflect.FieldNumber{"halvo.daemon.v1.Command": {48, 52, 53, 54, 55, 56},
		"halvo.daemon.v1.CommandResult": {20, 24, 25, 26}, "halvo.daemon.v1.ConnectRequest": {27},
		"halvo.daemon.v1.BackupOutcome": {11}, "halvo.daemon.v1.SnapshotInfo": {5},
		"halvo.daemon.v1.NodeSettings": {29, 30, 31, 32, 33, 34, 35}, "halvo.daemon.v1.NodeSettingsOutcome": {2, 3},
		"halvo.daemon.v1.NodeRuntimeReport": {10, 11, 12, 13, 14, 15, 16}, "halvo.daemon.v1.NodeResources": {10, 11, 12, 13, 14, 15},
		"halvo.daemon.v1.HelloRequest": {17}, "halvo.daemon.v1.PrepareBackupDownload": {10}, "halvo.daemon.v1.OperationEvent": {5, 6},
		"halvo.daemon.v1.CrashPolicy": {3, 4}, "halvo.daemon.v1.ServerSpec": {33, 35, 36},
		"halvo.daemon.v1.ServerNetwork": {4}, "halvo.daemon.v1.InstallSpec": {5}, "halvo.daemon.v1.SystemInfo": {19, 20, 21}, "halvo.daemon.v1.StopMethod": {3},
		"halvo.daemon.v1.ServerRuntimeReport": {9, 10}, "halvo.daemon.v1.ConfigEdit": {5}, "halvo.daemon.v1.ConfigFile": {5}}
	if len(v113Built) != len(want) {
		t.Fatalf("v113Built = %v", v113Built)
	}
	for message, numbers := range want {
		if !slices.Equal(v113Built[message], numbers) {
			t.Errorf("%s: %v, want %v", message, v113Built[message], numbers)
		}
		for _, n := range numbers {
			if _, refused := v113Fields[message][n]; !refused && !slices.Contains(v113Dropped[message], n) {
				t.Errorf("%s.%d passes for older versions", message, n)
			}
		}
	}
}
