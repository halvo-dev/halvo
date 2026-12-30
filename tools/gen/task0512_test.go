package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
)

var task0512ErrorStatuses = map[apierrors.Code]int{
	"integration_not_configured": 422, "integration_disabled": 403, "preview_stale": 409, "integration_failed": 502,
	"daemon_address_unavailable": 422, "daemon_port_in_use": 409, "daemon_timezone_unknown": 422, "daemon_setting_out_of_range": 422,
}

// task0512SettingCount are the integrations.* keys (SPEC-0010 D56 to D60).
const task0512SettingCount = 9

const task0512Node = "/api/application/nodes/{node_id}/"

// task0512Operations pins each operation; Errors are the codes beyond those
// its access class implies and task0512CommonErrors.
var task0512Operations = []spec0011Operation{
	{ID: "createNodeDiagnostics", Method: "POST", Path: task0512Node + "diagnostics", Authenticated: true, Permission: "admin.nodes.manage", Class: "account_mutation", Status: 202, Request: "NodeDiagnosticsRequest", Response: "NodeDiagnosticsRun", Errors: []apierrors.Code{"conflict", "cross_origin_rejected", "feature_unavailable", "node_offline", "not_found"}},
	{ID: "disableTelemetry", Method: "POST", Path: "/api/application/telemetry/disable", Authenticated: true, Permission: "admin.settings.manage", Class: "auth_trust", Status: 204, Errors: []apierrors.Code{"cross_origin_rejected"}},
	{ID: "downloadNodeDiagnostics", Method: "GET", Path: task0512Node + "diagnostics/download", Authenticated: true, Permission: "admin.nodes.manage", Class: "account_read", Status: 200, Errors: []apierrors.Code{"not_found"}},
	{ID: "enableTelemetry", Method: "POST", Path: "/api/application/telemetry/enable", Authenticated: true, Permission: "admin.settings.manage", Class: "auth_trust", Status: 204, Request: "TelemetryEnableRequest", Errors: []apierrors.Code{"cross_origin_rejected", "integration_not_configured", "preview_stale", "setting_locked"}},
	{ID: "getNodeDaemonSettings", Method: "GET", Path: task0512Node + "daemon-settings", Authenticated: true, Permission: "admin.nodes.read", Class: "application", Status: 200, Response: "NodeDaemonSettings", Errors: []apierrors.Code{"not_found"}},
	{ID: "getNodeDiagnostics", Method: "GET", Path: task0512Node + "diagnostics", Authenticated: true, Permission: "admin.nodes.manage", Class: "account_read", Status: 200, Response: "NodeDiagnosticsRun", Errors: []apierrors.Code{"not_found"}},
	{ID: "getNodeDiagnosticsUploadPreview", Method: "GET", Path: task0512Node + "diagnostics/upload-preview", Authenticated: true, Permission: "admin.nodes.manage", Class: "account_read", Status: 200, Response: "UploadPreview", Errors: []apierrors.Code{"not_found"}},
	{ID: "getNodeDockerDiskUsage", Method: "GET", Path: task0512Node + "docker/disk-usage", Authenticated: true, Permission: "admin.nodes.read", Class: "application", Status: 200, Response: "NodeDockerDiskUsageRun", Errors: []apierrors.Code{"not_found"}},
	{ID: "getNodeImagePrune", Method: "GET", Path: task0512Node + "docker/image-prune", Authenticated: true, Permission: "admin.nodes.read", Class: "application", Status: 200, Response: "NodeImagePruneRun", Errors: []apierrors.Code{"not_found"}},
	{ID: "getPanelLogUploadPreview", Method: "GET", Path: "/api/application/logs/{date}/upload-preview", Authenticated: true, Permission: "admin.logs.read", Class: "application", Status: 200, Response: "UploadPreview", Errors: []apierrors.Code{"logs_not_found"}},
	{ID: "getTelemetryPreview", Method: "GET", Path: "/api/application/telemetry/preview", Authenticated: true, Permission: "admin.settings.read", Class: "application", Status: 200, Response: "TelemetryPreview"},
	{ID: "startNodeDockerDiskUsage", Method: "POST", Path: task0512Node + "docker/disk-usage", Authenticated: true, Permission: "admin.nodes.manage", Class: "application", Status: 202, Response: "NodeDockerDiskUsageRun", Errors: []apierrors.Code{"cross_origin_rejected", "feature_unavailable", "node_offline", "not_found"}},
	{ID: "startNodeImagePrune", Method: "POST", Path: task0512Node + "docker/image-prune", Authenticated: true, Permission: "admin.nodes.manage", Class: "application", Status: 202, Request: "NodeImagePruneRequest", Response: "NodeImagePruneRun", Errors: []apierrors.Code{"conflict", "cross_origin_rejected", "feature_unavailable", "node_offline", "not_found"}},
	{ID: "updateNodeDaemonSettings", Method: "PATCH", Path: task0512Node + "daemon-settings", Authenticated: true, Permission: "admin.nodes.manage", Class: "application", Status: 200, Request: "NodeDaemonSettingsUpdate", Response: "NodeDaemonSettings", Errors: []apierrors.Code{"cross_origin_rejected", "daemon_port_in_use", "feature_unavailable", "not_found", "remote_settings_disabled", "root_session_required", "sudo_required"}},
	{ID: "uploadNodeDiagnostics", Method: "POST", Path: task0512Node + "diagnostics/upload", Authenticated: true, Permission: "admin.nodes.manage", Class: "account_mutation", Status: 200, Request: "UploadRequest", Response: "UploadResult", Errors: []apierrors.Code{"cross_origin_rejected", "integration_disabled", "integration_failed", "integration_not_configured", "not_found", "preview_stale"}},
	{ID: "uploadPanelLog", Method: "POST", Path: "/api/application/logs/{date}/upload", Authenticated: true, Permission: "admin.logs.read", Class: "account_mutation", Status: 200, Request: "UploadRequest", Response: "UploadResult", Errors: []apierrors.Code{"cross_origin_rejected", "integration_disabled", "integration_failed", "integration_not_configured", "logs_not_found", "preview_stale"}},
}

// Every operation answers these (maintenance is the generator's own addition);
// validation_failed only where it reads a parameter or a body.
var task0512CommonErrors = []apierrors.Code{"bad_request", "forbidden", "internal", "maintenance", "not_implemented", "rate_limited", "unauthorized"}

const (
	task0512DaemonFieldNames          = "listen sftp_listen log_level log_max_size_mib log_max_file installer_memory_mib timezone cpu_burst disk_check_interval_seconds search_skip pull_timeout_seconds pull_max_bytes trusted_proxies edge extra_origins"
	task0512NodeSettingsFieldNames    = " daemon"
	task0512ServerResourcesFieldNames = " io_read_bytes io_write_bytes"
	task0512NodeResourcesFieldNames   = " load_avg1_permille load_avg5_permille load_avg15_permille swap_total_bytes swap_used_bytes disks"
)

var task0512RuntimeReportFields = []string{"daemon_settings", "node_settings_outcome", "swap_accounting", "interface_addresses"}

// task0512LockedFields join RemoteSettingsLockedField: NodeSettings 17 to 25
// (SPEC-0017 D9).
var task0512LockedFields = []string{"tmpfs_size_mib", "tmpfs_exec", "pids", "dns_servers", "bridge_mtu", "chown_on_start", "console_lines_per_second", "console_backlog_lines", "upload_limit_mib"}

// task0512Field writes a field as the proto file declares it.
func task0512Field(fd protoreflect.FieldDescriptor) string {
	out := ""
	switch {
	case fd.IsList():
		out = "repeated "
	case fd.HasOptionalKeyword():
		out = "optional "
	}
	switch {
	case fd.Message() != nil:
		out += string(fd.Message().Name())
	case fd.Enum() != nil:
		out += string(fd.Enum().Name())
	default:
		out += fd.Kind().String()
	}
	return fmt.Sprintf("%s %s = %d", out, fd.Name(), fd.Number())
}

// Task: TASK-0512 AC-01 AC-04
func TestTASK0512NodeLinkShapes(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	// Fields added to existing messages: everything after the last older one.
	for message, want := range map[protoreflect.Name][]string{
		"SystemInfo":          {"DaemonDeployment deployment = 20", "DockerMode docker_mode = 21", "repeated DataDirectory data_directories = 22"},
		"NodeSettings":        {"DaemonSettings daemon = 34"},
		"NodeSettingsOutcome": {"NodeSettingsStatus status = 2", "repeated RejectedNodeSetting rejected_fields = 3"},
		"NodeRuntimeReport": {"repeated EffectiveDaemonSetting daemon_settings = 10", "NodeSettingsOutcome node_settings_outcome = 11",
			"SwapAccounting swap_accounting = 12", "repeated InterfaceAddress interface_addresses = 13"},
		"NodeResources": {"optional uint32 load_avg1_permille = 10", "optional uint32 load_avg5_permille = 11", "optional uint32 load_avg15_permille = 12",
			"optional uint64 swap_total_bytes = 13", "optional uint64 swap_used_bytes = 14", "repeated NodeDisk disks = 15"},
		"ServerResources": {"optional uint64 io_read_bytes = 19", "optional uint64 io_write_bytes = 20"},
		"Command":         {"ReadDockerDiskUsage read_docker_disk_usage = 52", "PruneImages prune_images = 53", "CollectDiagnostics collect_diagnostics = 54"},
		"CommandResult": {"ReadDockerDiskUsageOutcome read_docker_disk_usage = 24", "PruneImagesOutcome prune_images = 25",
			"CollectDiagnosticsOutcome collect_diagnostics = 26"},
		"ConnectRequest": {"DiagnosticsChunk diagnostics_chunk = 27"},
	} {
		fields := file.Messages().ByName(message).Fields()
		for _, field := range want {
			name := strings.Fields(field[:strings.Index(field, " =")])
			if fd := fields.ByName(protoreflect.Name(name[len(name)-1])); fd == nil || task0512Field(fd) != field {
				t.Errorf("%s lacks %q: %v", message, field, fd)
			}
		}
	}
	for _, name := range []protoreflect.Name{"read_docker_disk_usage", "prune_images", "collect_diagnostics"} {
		if oneof := file.Messages().ByName("Command").Fields().ByName(name).ContainingOneof(); oneof == nil || oneof.Name() != "action" {
			t.Errorf("%s is not a command action", name)
		}
	}
	// New messages, complete.
	for message, want := range map[protoreflect.Name][]string{
		"DataDirectory":          {"DataDirectoryKind kind = 1", "string path = 2", "string resolved_path = 3"},
		"EffectiveDaemonSetting": {"string key = 1", "optional string value = 2", "DaemonSettingSource source = 3"},
		"RejectedNodeSetting":    {"string field = 1", "string code = 2"},
		"DaemonSearchSkip":       {"repeated string names = 1"},
		"DaemonSettings": {
			"optional string listen = 1", "optional string sftp_listen = 2", "DaemonLogLevel log_level = 3", "optional uint32 log_max_size_mib = 4",
			"optional uint32 log_max_file = 5", "optional uint32 installer_memory_mib = 6", "optional string timezone = 7", "optional bool cpu_burst = 8",
			"optional uint32 disk_check_interval_seconds = 9", "DaemonSearchSkip search_skip = 10", "optional uint32 pull_timeout_seconds = 11",
			"optional uint64 pull_max_bytes = 12", "repeated string trusted_proxies = 13", "DaemonEdge edge = 14", "repeated string extra_origins = 15",
		},
		"InterfaceAddress":    {"string interface = 1", "string address = 2"},
		"NodeDisk":            {"string mount_point = 1", "uint64 total_bytes = 2", "uint64 used_bytes = 3", "repeated NodeDiskPurpose purposes = 4"},
		"ReadDockerDiskUsage": {},
		"ReadDockerDiskUsageOutcome": {"uint64 containers_bytes = 1", "uint32 images_total = 2", "uint32 images_active = 3", "uint64 images_bytes = 4",
			"uint64 build_cache_bytes = 5", "Timestamp measured_at = 6"},
		"PruneImages":               {"bool dry_run = 1"},
		"PruneImagesOutcome":        {"bool dry_run = 1", "uint32 images_removed = 2", "uint64 reclaimed_bytes = 3", "repeated string images = 4"},
		"CollectDiagnostics":        {"bool include_endpoints = 1", "bool include_logs = 2", "uint32 log_lines = 3"},
		"CollectDiagnosticsOutcome": {"uint64 size_bytes = 1", "string sha256 = 2", "repeated string redacted = 3"},
		"DiagnosticsChunk":          {"string command_id = 1", "uint64 offset = 2", "bytes data = 3"},
	} {
		md := file.Messages().ByName(message)
		if md == nil {
			t.Errorf("message %s is missing", message)
			continue
		}
		got := []string{}
		for i := range md.Fields().Len() {
			got = append(got, task0512Field(md.Fields().Get(i)))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", message, got, want)
		}
	}
	for name, want := range map[protoreflect.Name]string{
		"DaemonDeployment":    "NATIVE IMAGE",
		"DockerMode":          "ROOT ROOTLESS",
		"DataDirectoryKind":   "STATE SERVERS BACKUPS INSTALL_LOGS UPDATES",
		"SwapAccounting":      "SUPPORTED UNSUPPORTED",
		"DaemonSettingSource": "DEFAULT ENV FLAG REMOTE",
		"NodeSettingsStatus":  "APPLIED REJECTED ROLLED_BACK",
		"DaemonLogLevel":      "DEBUG INFO WARN ERROR",
		"DaemonEdge":          "CLOUDFLARE",
		"NodeDiskPurpose":     "ROOT DATA BACKUPS ARCHIVES LOGS TEMP DOCKER",
	} {
		ed := file.Enums().ByName(name)
		if ed == nil {
			t.Errorf("enum %s is missing", name)
			continue
		}
		prefix := strings.TrimSuffix(string(ed.Values().Get(0).Name()), "UNSPECIFIED")
		var got []string
		for i := 1; i < ed.Values().Len(); i++ {
			if value := ed.Values().Get(i); value.Number() == protoreflect.EnumNumber(i) {
				got = append(got, strings.TrimPrefix(string(value.Name()), prefix))
			}
		}
		if strings.Join(got, " ") != want || len(got) != ed.Values().Len()-1 {
			t.Errorf("%s = %v, want %s", name, got, want)
		}
	}
}

// The bounds live in the comments of the proto file; the panel and the daemon
// implement them from there (S-07).
//
// Task: TASK-0512 AC-04 AC-05
func TestTASK0512NodeLinkBoundsAndNodeBinding(t *testing.T) {
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	// One line per comment, so that a new line break changes nothing.
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "//", " ")), " ")
	for _, want := range []string{
		// AC-05, S-04: which node a command goes to and which node may answer.
		"node-scoped, each sent only on the asserted node's own stream (S-04) and never to a node below v1.13; its result is accepted only from that node.",
		"a part of the text of a running CollectDiagnostics; accepted only for a command the panel sent to this node (S-04).",
		"Command 52–54 never go to it (503 feature_unavailable).",
		// S-07: bounds.
		"≤ 64, sorted by interface and address, without loopback and link-local addresses",
		"string interface = 1; 1–15 bytes, printable ASCII",
		"one entry per mount that holds a directory Halvo uses, ≤ 32, sorted by mount_point.",
		"string mount_point = 1; absolute, ≤ 255 bytes",
		"repeated string images = 4; ≤ 100, each ≤ 512 bytes",
		"uint32 log_lines = 3; 1–500",
		"bytes data = 3; 1 B <= len <= 256 KiB",
		"uint64 size_bytes = 1; ≤ 1 MiB of UTF-8",
		"repeated string redacted = 3; ≤ 64 distinct names, each ≤ 64 bytes of [a-z0-9_]",
		"≤ 128 rows, each key at most once, ≤ 64 KiB in total.",
		"--log-max-size of a container log: 1–100 MiB, default 10.",
		"--log-max-file: 1–10 segments, default 3.",
		"256–16384 MiB and at most the node's RAM, default 1024.",
		"--disk-check-interval: 10–3600, default 60.",
		"--pull-timeout: 60–86400, default 3600.",
		"--pull-max-bytes: 1 MiB–1 TiB, default 10 GiB.",
		"≤ 64 canonical CIDRs, never a /0.",
		"≤ 32 basenames of 1–255 bytes, without \"/\" or \",\", never \".\" or \"..\"",
		"Only a human root admin changes 13–15.",
		// A build without the daemon settings says so, and is never counted as applied.
		"or 18 distinct names from fields 17–34 on v1.13 (TASK-0511, TASK-0512).",
		"a v1.13 build that does not process NodeSettings.daemon lists \"daemon\" in every report; a daemon below v1.13 never sends that name.",
		"An outcome without a status from a v1.13 daemon means that it did not process the block",
		"The panel never reads it as APPLIED",
		"Below v1.13: applied. From a v1.13 daemon: the block was not processed.",
		// A rolled-back block does not come back with the next snapshot.
		"the daemon persists the last block it rolled back and does not apply an equal one",
		"it keeps the previous block in force and reports ROLLED_BACK for the new revision.",
		"At most 8 old listeners of listen and sftp_listen together stay open",
		// The block and the fields outside it are independent.
		"The daemon block and the NodeSettings fields outside it do not hold back each other.",
		"A refused block names at least one DaemonSettings field",
		// What the commands never do, and what never leaves the node.
		"Never a container, a volume or the build cache.",
		"The daemon redacts the text before it leaves the node (S-13)",
		"never a device name.",
		"Unset for a secret (S-13)",
		// Point 10: the wire value of Docker's default MTU.
		"0 is Docker's default, as bridge_mtu 0 in the panel API (TASK-0512).",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("node_link.proto lacks %q", want)
		}
	}
}

// SPEC-0017 D9: the panel offers exactly the settings the spec makes remote.
// NodeSettings 17 to 25 carry some of them since v1.11 and v1.12; the
// DaemonSettings block holds the rest and repeats none.
//
// Task: TASK-0512 AC-04
func TestTASK0512DaemonSettingsMatchTheSpec(t *testing.T) {
	remote := map[string]string{ // field name: flag or decision
		"listen": "--listen", "sftp_listen": "--sftp-listen", "log_level": "--log-level", "log_max_size_mib": "--log-max-size",
		"log_max_file": "--log-max-file", "installer_memory_mib": "--installer-memory", "timezone": "--timezone", "cpu_burst": "--cpu-burst",
		"disk_check_interval_seconds": "--disk-check-interval", "search_skip": "--search-skip", "pull_timeout_seconds": "--pull-timeout",
		"pull_max_bytes": "--pull-max-bytes", "trusted_proxies": "D10", "edge": "D10", "extra_origins": "D11",
		"tmpfs_size_mib": "TASK-0508", "tmpfs_exec": "TASK-0508", "pids": "TASK-0508", "dns_servers": "TASK-0508", "bridge_mtu": "TASK-0508",
		"chown_on_start": "TASK-0508", "console_lines_per_second": "TASK-0508", "console_backlog_lines": "TASK-0508", "upload_limit_mib": "TASK-0509",
	}
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	daemon := fieldNames(file.Messages().ByName("DaemonSettings"))
	if !slices.Equal(daemon, strings.Fields(task0512DaemonFieldNames)) {
		t.Errorf("DaemonSettings = %v", daemon)
	}
	var both []string
	for number := protoreflect.FieldNumber(17); number <= 25; number++ {
		both = append(both, string(file.Messages().ByName("NodeSettings").Fields().ByNumber(number).Name()))
	}
	if !slices.Equal(both, task0512LockedFields) {
		t.Errorf("NodeSettings 17 to 25 = %v", both)
	}
	// NodeSettingsOutcome.rejected_fields tells a refused block from a refused
	// field outside it by the name alone.
	for _, name := range fieldNames(file.Messages().ByName("NodeSettings")) {
		if slices.Contains(daemon, name) {
			t.Errorf("%s is a field of NodeSettings and of DaemonSettings", name)
		}
	}
	both = append(both, daemon...)
	for _, name := range both {
		if remote[name] == "" {
			t.Errorf("%s is not a remote row of SPEC-0017", name)
		}
	}
	if slices.Sort(both); len(slices.Compact(both)) != len(remote) {
		t.Errorf("%d remote settings, want %d", len(both), len(remote))
	}

	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	closedObject(t, schemas, "NodeDaemonSettingsValues", task0512DaemonFieldNames, task0512DaemonFieldNames)
	closedObject(t, schemas, "NodeDaemonSettingsUpdate", task0512DaemonFieldNames, "")
	requireTask0509Value(t, lookup(schemas, "NodeDaemonSettingsUpdate"), "minProperties", "1")
	values, update := lookup(lookup(schemas, "NodeDaemonSettingsValues"), "properties"), lookup(lookup(schemas, "NodeDaemonSettingsUpdate"), "properties")
	for _, field := range daemon {
		if got, want := task0512Shape(t, lookup(update, field)), task0512Shape(t, lookup(values, field)); got != want {
			t.Errorf("%s differs between the values and the update:\n%s\n%s", field, want, got)
		}
		description := lookup(lookup(update, field), "description").Value
		if rootOnly := remote[field] == "D10" || remote[field] == "D11"; strings.Contains(description, "Only a root admin session in sudo mode changes it.") != rootOnly {
			t.Errorf("%s: root only = %v is not what its description says", field, rootOnly)
		}
	}
	for field, bounds := range map[string][2]string{
		"log_max_size_mib": {"1", "100"}, "log_max_file": {"1", "10"}, "installer_memory_mib": {"256", "16384"},
		"disk_check_interval_seconds": {"10", "3600"}, "pull_timeout_seconds": {"60", "86400"}, "pull_max_bytes": {"1048576", "1099511627776"},
	} {
		requireTask0509Value(t, lookup(update, field), "minimum", bounds[0])
		requireTask0509Value(t, lookup(update, field), "maximum", bounds[1])
	}
	for field, limit := range map[string]string{"search_skip": "32", "trusted_proxies": "64", "extra_origins": "16"} {
		requireTask0509Value(t, lookup(update, field), "maxItems", limit)
	}
	// NodeDaemonSettingRow.value separates list entries by commas.
	for _, schema := range []string{"NodeDaemonSettingsValues", "NodeDaemonSettingsUpdate"} {
		fields := lookup(lookup(schemas, schema), "properties")
		for field, accepted := range map[string]string{"search_skip": "node_modules", "extra_origins": "https://panel.example.com:8443"} {
			pattern := lookup(lookup(lookup(fields, field), "items"), "pattern")
			if pattern == nil {
				t.Errorf("%s.%s has no pattern", schema, field)
				continue
			}
			if re, err := regexp.Compile(pattern.Value); err != nil || !re.MatchString(accepted) || re.MatchString(accepted+",x") {
				t.Errorf("%s.%s: pattern %q must accept %q and refuse a comma (%v)", schema, field, pattern.Value, accepted, err)
			}
		}
	}
	locked := names(lookup(lookup(schemas, "RemoteSettingsLockedField"), "enum"))
	if !slices.Equal(locked[len(locked)-len(task0512LockedFields):], task0512LockedFields) {
		t.Errorf("locked fields = %v", locked)
	}
	// 0 is Docker's default; 1 to 1279 stay outside the contract.
	for _, schema := range []string{"NodeSettings", "NodeSettingsUpdate"} {
		mtu := lookup(lookup(lookup(schemas, schema), "properties"), "bridge_mtu")
		requireTask0509Value(t, mtu, "minimum", "0")
		requireTask0509Value(t, mtu, "maximum", "65535")
		requireTask0509Value(t, lookup(mtu, "not"), "minimum", "1")
		requireTask0509Value(t, lookup(mtu, "not"), "maximum", "1279")
	}
}

// task0512Shape is a schema without its descriptions.
func task0512Shape(t *testing.T, schema *yaml.Node) string {
	t.Helper()
	if schema == nil {
		return ""
	}
	raw, err := yaml.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(slices.DeleteFunc(strings.Split(string(raw), "\n"), func(line string) bool {
		return strings.HasPrefix(strings.TrimSpace(line), "description:")
	}), "\n")
}

// Task: TASK-0512 AC-01 AC-04
func TestTASK0512PanelShapes(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	run := "state error_type created_at finished_at result"
	for _, c := range []struct{ name, properties, required string }{
		{"NodeDataDirectory", "kind path resolved_path", "kind path resolved_path"},
		{"NodeDaemonSettings", "configured effective status rejected_fields open_listeners", "configured effective status rejected_fields open_listeners"},
		{"NodeDaemonSettingRow", "name value source scope locked env_key", "name value source scope locked env_key"},
		{"NodeDockerDiskUsageRun", run, run},
		{"NodeDockerDiskUsage", "containers_bytes images_total images_active images_bytes build_cache_bytes measured_at", "containers_bytes images_total images_active images_bytes build_cache_bytes measured_at"},
		{"NodeImagePruneRequest", "dry_run", ""},
		{"NodeImagePruneRun", "dry_run " + run, "dry_run " + run},
		{"NodeImagePrune", "dry_run images_removed reclaimed_bytes images", "dry_run images_removed reclaimed_bytes images"},
		{"NodeDiagnosticsRequest", "include_endpoints include_logs log_lines", ""},
		{"NodeDiagnosticsRun", "include_endpoints include_logs log_lines " + run, "include_endpoints include_logs log_lines " + run},
		{"NodeDiagnostics", "content bytes sha256 redacted", "content bytes sha256 redacted"},
		{"NodeInterfaceAddress", "interface address", "interface address"},
		{"NodeDisk", "mount_point total_bytes used_bytes purposes", "mount_point total_bytes used_bytes purposes"},
		{"UploadPreview", "content lines bytes sha256", "content lines bytes sha256"},
		{"UploadRequest", "content_sha256 expires", "content_sha256"},
		{"UploadResult", "url", "url"},
		{"TelemetryPreview", "payload sha256 last_sent_at last_status", "payload sha256 last_sent_at last_status"},
		{"TelemetryEnableRequest", "preview_sha256", "preview_sha256"},
		{"TelemetryPayloadV1", "schema instance_id sent_at panel counts features nodes", "schema instance_id sent_at panel counts features nodes"},
	} {
		closedObject(t, schemas, c.name, c.properties, c.required)
	}
	requireTask0511Schemas(t, schemas, []task0511Bound{
		{"Node", "swap_accounting", "readOnly", "true"},
		{"Node", "deployment", "readOnly", "true"},
		{"Node", "docker_mode", "readOnly", "true"},
		{"Node", "data_directories", "readOnly", "true"},
		{"Node", "data_directories", "maxItems", "5"},
		{"Node", "interface_addresses", "readOnly", "true"},
		{"Node", "interface_addresses", "maxItems", "64"},
		{"Node", "advertised_ips", "maxItems", "32"},
		{"Node", "advertised_ips", "uniqueItems", "true"},
		{"NodeSettingsUpdate", "advertised_ips", "maxItems", "32"},
		{"NodeSettingsUpdate", "advertised_ips", "uniqueItems", "true"},
		{"NodeInterfaceAddress", "interface", "maxLength", "15"},
		{"NodeInterfaceAddress", "address", "$ref", componentPrefix + "IPAddress"},
		{"NodeStats", "disks", "maxItems", "32"},
		{"NodeDisk", "mount_point", "maxLength", "255"},
		{"NodeDisk", "purposes", "minItems", "1"},
		{"NodeImagePrune", "images", "maxItems", "100"},
		{"NodeDiagnosticsRequest", "log_lines", "minimum", "1"},
		{"NodeDiagnosticsRequest", "log_lines", "maximum", "500"},
		{"NodeImagePruneRun", "dry_run", "type", "boolean"},
		{"NodeDiagnosticsRun", "include_endpoints", "type", "boolean"},
		{"NodeDiagnosticsRun", "include_logs", "type", "boolean"},
		{"NodeDiagnosticsRun", "log_lines", "type", "integer"},
		{"NodeDiagnosticsRun", "log_lines", "minimum", "1"},
		{"NodeDiagnosticsRun", "log_lines", "maximum", "500"},
		{"NodeDiagnostics", "content", "maxLength", "1048576"},
		{"NodeDiagnostics", "bytes", "maximum", "1048576"},
		{"NodeDiagnostics", "sha256", "pattern", "^[0-9a-f]{64}$"},
		{"NodeDiagnostics", "redacted", "maxItems", "64"},
		{"NodeDaemonSettings", "effective", "maxItems", "128"},
		{"NodeDaemonSettings", "rejected_fields", "maxItems", "32"},
		{"NodeDaemonSettings", "open_listeners", "maxItems", "8"},
		{"UploadPreview", "content", "maxLength", "1048576"},
		{"UploadRequest", "content_sha256", "pattern", "^[0-9a-f]{64}$"},
		{"TelemetryEnableRequest", "preview_sha256", "pattern", "^[0-9a-f]{64}$"},
	})
	property := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	for _, schema := range []string{"Node", "NodeSettingsUpdate"} {
		requireTask0509Value(t, lookup(property(schema, "advertised_ips"), "items"), "$ref", componentPrefix+"IPAddress")
	}
	for name, node := range map[string]*yaml.Node{
		"supported unsupported unknown":               lookup(schemas, "SwapAccounting"),
		"native image":                                lookup(schemas, "NodeDeployment"),
		"root rootless":                               lookup(schemas, "NodeDockerMode"),
		"debug info warn error":                       lookup(schemas, "NodeDaemonLogLevel"),
		"none cloudflare":                             lookup(schemas, "NodeDaemonEdge"),
		"pending succeeded failed":                    lookup(schemas, "NodeRunState"),
		"pending applied rejected rolled_back":        property("NodeDaemonSettings", "status"),
		"default env flag remote":                     property("NodeDaemonSettingRow", "source"),
		"panel root local":                            property("NodeDaemonSettingRow", "scope"),
		"state servers backups install_logs updates":  property("NodeDataDirectory", "kind"),
		"root data backups archives logs temp docker": lookup(property("NodeDisk", "purposes"), "items"),
		"1h 1d 14d":                                   property("UploadRequest", "expires"),
		"halvo-telemetry-v1":                          property("TelemetryPayloadV1", "schema"),
	} {
		if got := strings.Join(names(lookup(node, "enum")), " "); got != name {
			t.Errorf("enum %q, want %q", got, name)
		}
	}
	// AC-01: every new property of an existing schema stays optional.
	requireTask0511Optional(t, schemas, map[string][]string{
		"Node":               {"swap_accounting", "deployment", "docker_mode", "data_directories", "interface_addresses", "advertised_ips"},
		"NodeSettingsUpdate": {"advertised_ips"},
		"NodeStats":          {"disks"},
		"NodeStatsSample":    {"load_avg1_permille", "load_avg5_permille", "load_avg15_permille", "swap_total_bytes", "swap_used_bytes"},
	})
	requireTask0511Absent(t, schemas, "NodeImagePruneRequest", "dry_run", "Absent means false.")
	requireTask0511Absent(t, schemas, "NodeDiagnosticsRequest", "include_endpoints", "Absent means false.")
	requireTask0511Absent(t, schemas, "NodeDiagnosticsRequest", "include_logs", "Absent means true.")
	requireTask0511Absent(t, schemas, "NodeDiagnosticsRequest", "log_lines", "Absent means 200.")
}

// The owner tasks implement these rules from the descriptions alone.
//
// Task: TASK-0512 AC-01 AC-04
func TestTASK0512PanelRules(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	operation := func(path, method string) *yaml.Node { return lookup(lookup(lookup(document, "paths"), path), method) }
	property := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	daemonSettings := operation(task0512Node+"daemon-settings", "patch")
	for _, c := range []struct {
		name  string
		node  *yaml.Node
		wants []string
	}{
		{"updateNodeSettings", operation("/api/application/nodes/{node_id}", "patch"), []string{
			"A change of a field in Node.remote_settings_locked_fields is 409 remote_settings_disabled (nothing is changed), whether or not Node.remote_settings_disabled is true;"}},
		{"updateNodeDaemonSettings", daemonSettings, []string{
			"A node below NodeLink v1.13 cannot take these settings: 503 feature_unavailable with reason node_outdated.",
			"A node on v1.13 or newer whose build reports that it does not support them: 503 feature_unavailable with reason feature_unavailable.",
			"A port of listen or sftp_listen that a port allocation of the node or the other of the two already uses is 409 daemon_port_in_use with the field in errors.",
			"when the node answers with status rejected or rolled_back, the panel restores the previous public address"}},
		{"NodeDaemonSettings.status", property("NodeDaemonSettings", "status"), []string{
			"or it answered without processing them", "it does not try the same values again"}},
		{"NodeDaemonSettings.rejected_fields", property("NodeDaemonSettings", "rejected_fields"), []string{
			"With status rejected at least one of them is a field of NodeDaemonSettingsUpdate.", "never holds back these settings"}},
		{"TelemetryPayloadV1", lookup(schemas, "TelemetryPayloadV1"), []string{
			"canonical JSON of at most 64 KiB: no white space, object members sorted by name."}},
		{"TelemetryPayloadV1.nodes", property("TelemetryPayloadV1", "nodes"), []string{
			"sorted bytewise by the canonical JSON of each node object", "Only the first 200 in this order; then the last ones are dropped until",
			"counted with instance_id and sent_at set, is at most 64 KiB."}},
		{"getTelemetryPreview", operation("/api/application/telemetry/preview", "get"), []string{"The same data always gives the same payload and SHA-256."}},
		{"enableTelemetry", operation("/api/application/telemetry/enable", "post"), []string{
			"The only way to turn telemetry on", "can only force telemetry off: with false this is 409 setting_locked; true never starts sending without an enable stored here."}},
		{"disableTelemetry", operation("/api/application/telemetry/disable", "post"), []string{"No environment variable locks it"}},
		{"updateSettings", operation("/api/application/settings", "patch"), []string{
			"A panel without the implementation refuses every value for them with 422 validation_failed and saves nothing of the update; null, which clears a key, is accepted",
			"integrations.telemetry.enabled is refused with null too"}},
	} {
		description, _ := stringValue(lookup(c.node, "description"))
		for _, want := range c.wants {
			if !strings.Contains(description, want) {
				t.Errorf("%s does not say %q", c.name, want)
			}
		}
	}
}

// Task: TASK-0512 AC-02 AC-04
func TestTASK0512OperationsAndCatalogs(t *testing.T) {
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	ref := func(node *yaml.Node) string {
		value, _ := stringValue(lookup(lookup(lookup(lookup(node, "content"), "application/json"), "schema"), "$ref"))
		return strings.TrimPrefix(value, componentPrefix)
	}
	for _, entry := range task0512Operations {
		item := lookup(paths, entry.Path)
		op := lookup(item, strings.ToLower(entry.Method))
		requireTask0509Value(t, op, "operationId", entry.ID)
		requireTask0509Value(t, op, "x-halvo-permission", string(entry.Permission))
		requireTask0509Value(t, op, "x-halvo-access", entry.Class)
		requireTask0509Value(t, op, "x-halvo-transfer", "allowed")
		security := lookup(op, "security")
		if keys := entry.Class == "application"; security == nil || lookup(security.Content[0], "session") == nil || (len(security.Content) == 2) != keys {
			t.Errorf("%s: API keys accepted must be %v", entry.ID, keys)
		}
		if got := ref(lookup(op, "requestBody")); got != entry.Request {
			t.Errorf("%s request = %q, want %q", entry.ID, got, entry.Request)
		}
		success := lookup(lookup(op, "responses"), fmt.Sprint(entry.Status))
		if success == nil || ref(success) != entry.Response {
			t.Errorf("%s: %d response = %q, want %q", entry.ID, entry.Status, ref(success), entry.Response)
		}
		class, _ := permissions.OperationClass(entry.ID)
		want := slices.Concat(entry.Errors, task0512CommonErrors)
		if lookup(op, "parameters") != nil || entry.Request != "" {
			want = append(want, apierrors.ValidationFailed)
		}
		for _, code := range accessImpliedErrors(spec0009AccessClass(class)) {
			want = append(want, apierrors.Code(code))
		}
		slices.Sort(want)
		want = slices.Compact(want)
		if codes, _ := apierrors.OperationErrors(entry.ID); !slices.Equal(codes, want) {
			t.Errorf("%s errors = %v, want %v", entry.ID, codes, want)
		}
	}
	for code, status := range task0512ErrorStatuses {
		if d, ok := apierrors.Describe(code); !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) {
			t.Errorf("error %s: %+v", code, d)
		}
	}
	if codes, _ := apierrors.OperationErrors("updateSettings"); !slices.Contains(codes, apierrors.IntegrationNotConfigured) {
		t.Error("updateSettings lacks integration_not_configured")
	}
	// A read that starts nothing is the only write without an event.
	if !slices.Contains(activity.NotRecorded(), "startNodeDockerDiskUsage") {
		t.Error("startNodeDockerDiskUsage is neither recorded nor listed as not recorded")
	}
	download := lookup(lookup(lookup(lookup(paths, task0512Node+"diagnostics/download"), "get"), "responses"), "200")
	if lookup(lookup(download, "content"), "text/plain") == nil || lookup(lookup(download, "headers"), "Content-Disposition") == nil {
		t.Error("the diagnostics download is not a text attachment")
	}
}

// SPEC-0010 D56, D59, D60: every integration key is root only and off or empty
// by default; no preset names a third-party target.
//
// Task: TASK-0512 AC-04
func TestTASK0512IntegrationSettings(t *testing.T) {
	want := map[string]any{
		"integrations.paste.allow_private_network": false, "integrations.paste.enabled": false, "integrations.paste.preset": "custom",
		"integrations.paste.token": "", "integrations.paste.url": "", "integrations.telemetry.allow_private_network": false,
		"integrations.telemetry.enabled": false, "integrations.telemetry.preset": "custom", "integrations.telemetry.url": "",
	}
	found := 0
	for _, key := range settings.All() {
		value, ok := want[string(key)]
		if strings.HasPrefix(string(key), "integrations.") != ok {
			t.Errorf("unexpected integration key %s", key)
		}
		if !ok {
			continue
		}
		found++
		d, _ := settings.Describe(key)
		if d.Default != value || !d.RootOnly || d.Secret != (key == settings.IntegrationsPasteToken) {
			t.Errorf("%s = %+v", key, d)
		}
		if d.Type == "enum" && !slices.Equal(d.Values, []string{"custom"}) {
			t.Errorf("%s values = %v", key, d.Values)
		}
	}
	// Both target URLs are https only, with the same limit in the catalog and
	// in the API.
	values := lookup(lookup(lookup(lookup(componentSchemas(t, "contracts/openapi/panel.yaml"), "SettingsUpdate"), "properties"), "values"), "properties")
	for _, key := range []settings.Key{settings.IntegrationsPasteUrl, settings.IntegrationsTelemetryUrl} {
		variants := lookup(lookup(values, string(key)), "oneOf")
		if variants == nil || len(variants.Content) != 2 {
			t.Fatalf("%s is not a string or null", key)
		}
		d, _ := settings.Describe(key)
		requireTask0509Value(t, variants.Content[0], "maxLength", fmt.Sprint(d.MaxLen))
		pattern := lookup(variants.Content[0], "pattern")
		re, err := regexp.Compile(pattern.Value)
		if err != nil {
			t.Fatal(err)
		}
		for value, ok := range map[string]bool{"": true, "https://paste.example.com/api": true, "https://": false, "http://169.254.169.254/latest": false, "file:///etc/passwd": false, "paste.example.com": false,
			"https://paste.example.com:8443/api?x=1": true, "https://user@paste.example.com": false, "https://paste.example.com/#a": false, "https://paste.example.com/a b": false} {
			if re.MatchString(value) != ok {
				t.Errorf("%s: %q accepted must be %v", key, value, ok)
			}
		}
	}
	if found != task0512SettingCount || len(want) != task0512SettingCount {
		t.Errorf("%d integration keys, want %d", found, task0512SettingCount)
	}
}

// Task: TASK-0512 AC-04
func TestTASK0512LiveStatsBlockIO(t *testing.T) {
	document := loadPanel(t, "contracts/ws/console.schema.json")
	var stats *yaml.Node
	for _, variant := range lookup(document, "oneOf").Content {
		if title, _ := stringValue(lookup(variant, "title")); title == "ServerStats" {
			stats = variant
		}
	}
	block := lookup(lookup(stats, "properties"), "block_io")
	if block == nil || slices.Contains(names(lookup(stats, "required")), "block_io") {
		t.Fatal("ServerStats.block_io must exist and stay optional")
	}
	if got := names(lookup(block, "required")); !slices.Equal(got, []string{"read_bytes", "write_bytes"}) {
		t.Errorf("block_io requires %v", got)
	}
	requireTask0509Value(t, block, "additionalProperties", "false")
	for _, field := range []string{"read_bytes", "write_bytes"} {
		requireTask0509Value(t, lookup(lookup(block, "properties"), field), "type", "integer")
		requireTask0509Value(t, lookup(lookup(block, "properties"), field), "minimum", "0")
	}
}
