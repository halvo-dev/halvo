package main

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/daemonapi"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// The SPEC-0014 daemon operations of TASK-0128 on the generated strict
// server: each records its request and answers a minimal success, so the
// round-trip tests keep compiling against every File API operation.

func (f *roundTripFixture) CopyFile(_ context.Context, r daemonapi.CopyFileRequestObject) (daemonapi.CopyFileResponseObject, error) {
	f.record("copyFile", r)
	return daemonapi.CopyFile201JSONResponse{Path: "a copy.txt", Entry: roundTripEntry("a copy.txt")}, nil
}

func (f *roundTripFixture) SearchFiles(_ context.Context, r daemonapi.SearchFilesRequestObject) (daemonapi.SearchFilesResponseObject, error) {
	f.record("searchFiles", r)
	return daemonapi.SearchFiles200JSONResponse{Root: r.Params.Root, Entries: []daemonapi.SearchEntry{}, Truncated: true}, nil
}

func (f *roundTripFixture) CreatePull(_ context.Context, r daemonapi.CreatePullRequestObject) (daemonapi.CreatePullResponseObject, error) {
	f.record("createPull", r)
	return daemonapi.CreatePull202JSONResponse{}, nil
}

func (f *roundTripFixture) CreateDownloadSession(_ context.Context, r daemonapi.CreateDownloadSessionRequestObject) (daemonapi.CreateDownloadSessionResponseObject, error) {
	f.record("createDownloadSession", r)
	location := "/api/servers/" + r.ServerId + "/fs/download-sessions/dls_01jd0000000000000000000000"
	return daemonapi.CreateDownloadSession303Response{Headers: daemonapi.CreateDownloadSession303ResponseHeaders{Location: &location}}, nil
}

func (f *roundTripFixture) GetDownloadSession(_ context.Context, r daemonapi.GetDownloadSessionRequestObject) (daemonapi.GetDownloadSessionResponseObject, error) {
	f.record("getDownloadSession", r)
	return daemonapi.GetDownloadSession200ApplicationoctetStreamResponse{Body: strings.NewReader("file"), ContentLength: 4}, nil
}

func (f *roundTripFixture) HeadDownloadSession(_ context.Context, r daemonapi.HeadDownloadSessionRequestObject) (daemonapi.HeadDownloadSessionResponseObject, error) {
	f.record("headDownloadSession", r)
	return daemonapi.HeadDownloadSession200Response{}, nil
}

func (f *roundTripFixture) GetBackupDownloadSession(_ context.Context, r daemonapi.GetBackupDownloadSessionRequestObject) (daemonapi.GetBackupDownloadSessionResponseObject, error) {
	f.record("getBackupDownloadSession", r)
	return daemonapi.GetBackupDownloadSession200ApplicationgzipResponse{Body: strings.NewReader("gzip"), ContentLength: 4}, nil
}

func (f *roundTripFixture) HeadBackupDownloadSession(_ context.Context, r daemonapi.HeadBackupDownloadSessionRequestObject) (daemonapi.HeadBackupDownloadSessionResponseObject, error) {
	f.record("headBackupDownloadSession", r)
	return daemonapi.HeadBackupDownloadSession200Response{}, nil
}

func (f *roundTripFixture) DownloadArchive(_ context.Context, r daemonapi.DownloadArchiveRequestObject) (daemonapi.DownloadArchiveResponseObject, error) {
	f.record("downloadArchive", r)
	return daemonapi.DownloadArchive200ApplicationgzipResponse{Body: strings.NewReader("gzip"), ContentLength: 4}, nil
}

func (f *roundTripFixture) GetInstallLog(_ context.Context, r daemonapi.GetInstallLogRequestObject) (daemonapi.GetInstallLogResponseObject, error) {
	f.record("getInstallLog", r)
	return daemonapi.GetInstallLog200ApplicationoctetStreamResponse{Body: strings.NewReader("log"), ContentLength: 3}, nil
}

// spec0014Manifest is every SPEC-0014 panel operation of TASK-0128
// (testdata/spec0014-operations.json) in the spec0011Operation shape.
var spec0014Manifest = func() []spec0011Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0014-operations.json")
	if err != nil {
		panic(err)
	}
	var entries []spec0011Operation
	if err := json.Unmarshal([]byte(text), &entries); err != nil {
		panic(err)
	}
	return entries
}()

// spec0014DaemonOperations are the SPEC-0014 daemon operations (§ Contract
// delta): token routes in Endpoints, the cookie reads in SessionEndpoints.
var spec0014DaemonOperations = []string{"copyFile", "createDownloadSession", "createPull", "downloadArchive", "getInstallLog", "searchFiles"}

var spec0014SessionOperations = []string{"getDownloadSession", "headDownloadSession"}

// task0511SessionOperations are the cookie reads of a resumable backup
// download (SPEC-0006 D124), listed in SessionEndpoints too.
var task0511SessionOperations = []string{"getBackupDownloadSession", "headBackupDownloadSession"}

// spec0014ErrorStatuses are the new codes of SPEC-0014 § Contract delta
// (D10, D13, D15, D21, D34, D39, D48, D59, D61, D65).
var spec0014ErrorStatuses = map[apierrors.Code]int{
	"file_denied": 403, "name_exhausted": 409, "pull_disabled": 409, "pull_limit_reached": 429,
	"pull_target_forbidden": 422, "pull_too_large": 413, "pull_timeout": 504, "no_deployable_node": 422,
	"remote_settings_disabled": 409, "crash_locked": 409, "install_log_missing": 404, "download_session_invalid": 404,
	"node_maintenance": 409, // D70 (TASK-0183)
}

// spec0014AddedErrors are the codes SPEC-0014 adds to earlier panel
// operations: the auto-deploy refusal and its interim 501 (D21, D65), and
// the locked node settings (D59).
var spec0014AddedErrors = func() map[string][]apierrors.Code {
	added := map[string][]apierrors.Code{
		"createServer":       {"no_deployable_node", "not_implemented"},
		"updateNodeSettings": {"remote_settings_disabled"},
	}
	for id, codes := range task0511AddedErrors {
		added[id] = append(added[id], codes...)
	}
	for id, codes := range task0513AddedErrors {
		added[id] = append(added[id], codes...)
	}
	for _, id := range spec0014NodeMaintenanceOperations {
		added[id] = append(added[id], "node_maintenance")
	}
	return added
}()

// spec0014NodeMaintenanceOperations are the client operations that answer
// 409 node_maintenance (D70, TASK-0183): every client server mutation that
// can answer node_offline (the generator rule of tools/gen/maintenance.go)
// plus the queued ones that reach the node later (backup create and delete,
// schedule execution).
var spec0014NodeMaintenanceOperations = []string{
	"createBackup", "createBackupDownload", "createConsoleToken", "createFilesToken", "createInstallLogToken",
	"deleteBackup", "executeSchedule", "powerServer", "reinstallClientServer", "restoreBackup",
}

// withSpec0014Errors adds the SPEC-0014 codes to the frozen error list of an
// earlier operation; withSpec0013Errors calls it.
func withSpec0014Errors(id string, frozen []apierrors.Code) []apierrors.Code {
	if id == "updateSettings" {
		// SPEC-0010 D56 (TASK-0512): integration_not_configured.
		frozen = append(slices.Clone(frozen), "public_url_root_login_required", "node_capability_missing", "integration_not_configured")
		slices.Sort(frozen)
		frozen = slices.Compact(frozen)
	}
	added, ok := spec0014AddedErrors[id]
	if !ok {
		return frozen
	}
	codes := append(slices.Clone(frozen), added...)
	slices.Sort(codes)
	return slices.Compact(codes)
}

// spec0014NotRecorded are the write operations SPEC-0014 adds to
// not_recorded (D64): the install-log token and the download-session
// exchange.
var spec0014NotRecorded = []string{"createDownloadSession", "createInstallLogToken"}

// spec0014AddedProperties are the optional properties SPEC-0014 adds to
// earlier panel schemas (D20, D21, D23, D35, D37, D56, D59, D65).
var spec0014AddedProperties = map[string][]string{
	"Node":                  {"tags", "orphan_containers", "remote_settings_disabled", "remote_settings_locked_fields", "io_weight_supported"},
	"NodeSettingsUpdate":    {"tags"},
	"ServerCreateRequest":   {"deploy"},
	"Server":                {"crash_locked", "last_crash", "io_weight_state", "console_detached", "node_outdated"},
	"AdminServer":           {"crash_policy", "io_weight"},
	"ServerResourcesUpdate": {"io_weight"},
	"ServerDetailsUpdate":   {"crash_policy"},
	"ServerDetailsResult":   {"crash_policy"},
	"EggRecord":             {"import_warnings"},
	"Problem":               {"deploy_rejections"},
}

// withoutSpec0014Properties drops the SPEC-0014 additions from a schema's
// property list, so the earlier exact-property tests keep pinning the rest.
func withoutSpec0014Properties(schema string, properties []string) []string {
	added := append(slices.Clone(spec0014AddedProperties[schema]), task0513AddedProperties[schema]...)
	return slices.DeleteFunc(slices.Clone(properties), func(p string) bool { return slices.Contains(added, p) })
}

// spec0014PermissionKeys are the permissions SPEC-0014 adds (D66).
var spec0014PermissionKeys = []permissions.Permission{"admin.servers.install_log", "admin.servers.files"}

const (
	spec0014EventCount   = 5 // server:file.copy, server:file.pull, admin:maintenance.cleanup, node:maintenance.cleanup, node:maintenance.image-prune (D64)
	spec0014SettingCount = 1 // files.pull_enabled (D13)
)

// withoutLaterEventChanges drops the later changes to frozen events — SPEC-0014
// D63 (server:crashed gains the optional restart_decision), G2-GAP-2
// (command_id) and SPEC-0011 D51 (server:backup.delete gains the optional
// reason, TestTASK0511BackupDeleteReason), and the provider kinds of
// SPEC-0009 D99 — so the earlier frozen-event comparisons keep pinning
// everything else.
func withoutLaterEventChanges(e activityEntry) activityEntry {
	e = withoutTask0514Kinds(e)
	_, linked := e.Properties["command_id"]
	if e.Name != "server:crashed" && e.Name != "server:console.command" && e.Name != "server:backup.delete" && !linked {
		return e
	}
	properties := maps.Clone(e.Properties)
	if e.Name == "server:crashed" {
		delete(properties, "restart_decision")
	}
	if e.Name == "server:backup.delete" {
		delete(properties, "reason")
	}
	if e.Name == "server:console.command" {
		source := properties["source"]
		source.Values = slices.DeleteFunc(slices.Clone(source.Values), func(value string) bool { return value == "api" })
		properties["source"] = source
	}
	// G2-GAP-2 (T-P07): the command_id of the events whose action queues a
	// node command (TestG2CommandIDLink).
	delete(properties, "command_id")
	e.Properties = properties
	return e
}

// withGermanDescription gives a later event the German description of its
// baseline: like the one of a permission it is text for a reader and may change
// its words, but not go away (TASK-0608). Everything else of the event stays
// pinned by the comparison.
func withGermanDescription(now, base activityEntry) activityEntry {
	if strings.TrimSpace(now.DescriptionDE) != "" {
		now.DescriptionDE = base.DescriptionDE
	}
	return now
}

// spec0014EventNames are the events SPEC-0014 adds (D64).
var spec0014EventNames = []string{"admin:maintenance.cleanup", "node:maintenance.cleanup", "node:maintenance.image-prune", "server:file.copy", "server:file.pull"}
