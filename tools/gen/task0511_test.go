package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

var task0511ErrorStatuses = map[apierrors.Code]int{"transfer_shared_unavailable": 409, "storage_pool_capacity_exceeded": 409}

var task0511Operations = []spec0011Operation{
	{ID: "cancelBackupDownload", Method: "DELETE", Path: "/api/client/servers/{server_id}/backups/{backup_id}/downloads/{download_id}", Authenticated: true, Permission: "server.backups.download"},
}

// task0511AddedErrors are the codes TASK-0511 adds to earlier panel
// operations (SPEC-0011 D51, D52).
var task0511AddedErrors = map[string][]apierrors.Code{
	"createServer":          {"storage_pool_capacity_exceeded"},
	"startServerTransfer":   {"backup_locked", "storage_pool_capacity_exceeded", "transfer_shared_unavailable"},
	"updateServerResources": {"storage_pool_capacity_exceeded"},
}

const task0511NodeSettingsFieldCount = 5

// task0511NodeSettingsFieldNames are NodeSettings 29–33.
const task0511NodeSettingsFieldNames = " pull_private_allowlist pull_plain_http pull_max_redirects backup_export_max_bytes backup_archive_digest"

// task0511LockedFields join RemoteSettingsLockedField (SPEC-0014 D78 item 6).
var task0511LockedFields = []string{"pull_private_allowlist", "pull_plain_http", "pull_max_redirects"}

// task0511ProtoField is one pinned field: its number, kind, cardinality and,
// for messages and enums, its type.
type task0511ProtoField struct {
	Name        protoreflect.Name
	Number      protoreflect.FieldNumber
	Kind        protoreflect.Kind
	Cardinality protoreflect.Cardinality
	Type        protoreflect.Name
}

func requireTask0511Fields(t *testing.T, message protoreflect.Name, want []task0511ProtoField) protoreflect.MessageDescriptor {
	t.Helper()
	md := daemonv1.File_halvo_daemon_v1_node_link_proto.Messages().ByName(message)
	if md == nil {
		t.Fatalf("message %s is missing", message)
	}
	for _, field := range want {
		fd := md.Fields().ByName(field.Name)
		if fd == nil {
			t.Errorf("%s.%s is missing", message, field.Name)
			continue
		}
		got := task0511ProtoField{Name: fd.Name(), Number: fd.Number(), Kind: fd.Kind(), Cardinality: fd.Cardinality()}
		if fd.Message() != nil {
			got.Type = fd.Message().Name()
		} else if fd.Enum() != nil {
			got.Type = fd.Enum().Name()
		}
		if got != field {
			t.Errorf("%s.%s = %+v, want %+v", message, field.Name, got, field)
		}
	}
	return md
}

// Task: TASK-0511 AC-01 AC-04 (schedule task delete_files, TASK-0622)
func TestTASK0511DeleteServerFilesCommand(t *testing.T) {
	const (
		str  = protoreflect.StringKind
		u64  = protoreflect.Uint64Kind
		msg  = protoreflect.MessageKind
		one  = protoreflect.Optional
		many = protoreflect.Repeated
	)
	command := requireTask0511Fields(t, "Command", []task0511ProtoField{{"delete_server_files", 48, msg, one, "DeleteServerFiles"}})
	if oneof := command.Fields().ByName("delete_server_files").ContainingOneof(); oneof == nil || oneof.Name() != "action" {
		t.Error("delete_server_files is not a command action")
	}
	requireTask0511Fields(t, "CommandResult", []task0511ProtoField{{"delete_server_files", 20, msg, one, "DeleteServerFilesOutcome"}})
	for message, want := range map[protoreflect.Name][]task0511ProtoField{
		"DeleteServerFiles":        {{"server_id", 1, str, one, ""}, {"paths", 2, str, many, ""}},
		"DeleteServerFilesOutcome": {{"results", 1, msg, many, "DeletedServerPath"}},
		"DeletedServerPath": {
			{"error_code", 1, str, one, ""}, {"partial", 2, protoreflect.BoolKind, one, ""},
			{"deleted_entries", 3, u64, one, ""}, {"kept_entries", 4, u64, one, ""},
		},
	} {
		if md := requireTask0511Fields(t, message, want); md.Fields().Len() != len(want) {
			t.Errorf("%s has %d fields, want %d", message, md.Fields().Len(), len(want))
		}
	}

	proto, err := os.ReadFile("../../contracts/proto/halvo/daemon/v1/node_link.proto")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		"// 1–20 paths relative to the server root, each 1–2048 UTF-8 bytes and\n  // literal",
		"list refuses the whole command (validation_failed).",
		"// the dlb bypass: a denied path is refused as a whole, a denied descendant is",
		"// Exactly one entry per requested path, in request order (1–20). The path",
	} {
		if !strings.Contains(string(proto), text) {
			t.Errorf("node_link.proto lacks %q", text)
		}
	}
	// The bounds cover the frozen schedule payload (TASK-0509): 1–20 paths of
	// at most 512 characters, which are at most 2048 bytes of UTF-8.
	files := lookup(lookup(lookup(componentSchemas(t, "contracts/openapi/panel.yaml"), "TaskDeleteFilesPayload"), "properties"), "delete_files")
	requireTask0509Value(t, files, "minItems", "1")
	requireTask0509Value(t, files, "maxItems", "20")
	requireTask0509Value(t, lookup(files, "items"), "maxLength", "512")
}

// Task: TASK-0511 AC-01 AC-04 (SPEC-0006 C6-5, SPEC-0011 C11-4, SPEC-0014 C14-3)
func TestTASK0511NodeLinkShapes(t *testing.T) {
	const (
		str  = protoreflect.StringKind
		u32  = protoreflect.Uint32Kind
		u64  = protoreflect.Uint64Kind
		flag = protoreflect.BoolKind
		enum = protoreflect.EnumKind
		msg  = protoreflect.MessageKind
		one  = protoreflect.Optional
		many = protoreflect.Repeated
	)
	// Fields added to existing messages.
	for message, want := range map[protoreflect.Name][]task0511ProtoField{
		"NodeSettings": {
			{"pull_private_allowlist", 29, msg, many, "PullAllowEntry"}, {"pull_plain_http", 30, enum, one, "PullPlainHttp"},
			{"pull_max_redirects", 31, u32, one, ""}, {"backup_export_max_bytes", 32, u64, one, ""},
			{"backup_archive_digest", 33, enum, one, "BackupArchiveDigest"},
		},
		"HelloRequest":          {{"storage_pool", 16, msg, one, "StoragePoolReport"}, {"supports_backup_exports", 17, flag, one, ""}},
		"ServerSpec":            {{"pool_project_id", 34, u32, one, ""}},
		"PrepareBackupDownload": {{"resumable_export", 10, flag, one, ""}},
		"OperationEvent":        {{"export_progress", 5, msg, one, "BackupExportProgress"}, {"export_ready", 6, msg, one, "BackupExportReady"}},
		"BackupOutcome":         {{"tree_id", 11, str, one, ""}},
		"SnapshotInfo":          {{"tree_id", 5, str, one, ""}},
		"Command": {
			{"release_shared_server", 49, msg, one, "ReleaseSharedServer"}, {"adopt_shared_server", 50, msg, one, "AdoptSharedServer"},
			{"unrelease_shared_server", 51, msg, one, "UnreleaseSharedServer"},
		},
		"CommandResult": {
			{"release_shared_server", 21, msg, one, "ReleaseSharedServerOutcome"}, {"adopt_shared_server", 22, msg, one, "AdoptSharedServerOutcome"},
			{"unrelease_shared_server", 23, msg, one, "UnreleaseSharedServerOutcome"},
		},
	} {
		requireTask0511Fields(t, message, want)
	}
	// New messages, complete.
	for message, want := range map[protoreflect.Name][]task0511ProtoField{
		"PullAllowEntry": {{"host", 1, str, one, ""}, {"ports", 2, u32, many, ""}},
		"StoragePoolReport": {
			{"pool_id", 1, str, one, ""}, {"name", 2, str, one, ""}, {"usable", 3, flag, one, ""}, {"reason", 4, str, one, ""},
			{"capacity_bytes", 5, u64, one, ""}, {"id_mapping", 6, msg, one, "StoragePoolIdMapping"},
		},
		"StoragePoolIdMapping": {
			{"remapped", 1, flag, one, ""}, {"uid_base", 2, u32, one, ""}, {"uid_size", 3, u32, one, ""}, {"gid_base", 4, u32, one, ""},
			{"gid_size", 5, u32, one, ""}, {"container_uid", 6, u32, one, ""}, {"container_gid", 7, u32, one, ""},
		},
		"BackupExportProgress":    {{"download_id", 1, str, one, ""}, {"bytes", 2, u64, one, ""}},
		"BackupExportReady":       {{"download_id", 1, str, one, ""}, {"export_id", 2, str, one, ""}, {"size_bytes", 3, u64, one, ""}, {"sha256", 4, str, one, ""}},
		"SharedDirectoryIdentity": {{"device", 1, u64, one, ""}, {"inode", 2, u64, one, ""}},
		"ReleaseSharedServer":     {{"transfer_id", 1, str, one, ""}, {"attempt", 2, u32, one, ""}, {"server_id", 3, str, one, ""}},
		"ReleaseSharedServerOutcome": {
			{"attempt", 1, u32, one, ""}, {"data", 2, msg, one, "SharedDirectoryIdentity"}, {"recovery", 3, msg, one, "SharedDirectoryIdentity"},
		},
		"AdoptSharedServer": {
			{"transfer_id", 1, str, one, ""}, {"attempt", 2, u32, one, ""}, {"server_spec", 3, msg, one, "ServerSpec"}, {"pool_id", 4, str, one, ""},
			{"data", 5, msg, one, "SharedDirectoryIdentity"}, {"recovery", 6, msg, one, "SharedDirectoryIdentity"},
		},
		"AdoptSharedServerOutcome":     {{"attempt", 1, u32, one, ""}},
		"UnreleaseSharedServer":        {{"transfer_id", 1, str, one, ""}, {"attempt", 2, u32, one, ""}, {"server_id", 3, str, one, ""}},
		"UnreleaseSharedServerOutcome": {{"attempt", 1, u32, one, ""}, {"state", 2, enum, one, "UnreleaseSharedServerState"}},
	} {
		if md := requireTask0511Fields(t, message, want); md.Fields().Len() != len(want) {
			t.Errorf("%s has %d fields, want %d", message, md.Fields().Len(), len(want))
		}
	}
	for name, want := range map[protoreflect.Name][]protoreflect.Name{
		"PullPlainHttp":              {"PULL_PLAIN_HTTP_UNSPECIFIED", "PULL_PLAIN_HTTP_PRIVATE", "PULL_PLAIN_HTTP_ALL"},
		"BackupArchiveDigest":        {"BACKUP_ARCHIVE_DIGEST_UNSPECIFIED", "BACKUP_ARCHIVE_DIGEST_AFTER_BACKUP"},
		"UnreleaseSharedServerState": {"UNRELEASE_SHARED_SERVER_STATE_UNSPECIFIED", "UNRELEASE_SHARED_SERVER_STATE_REOPENED", "UNRELEASE_SHARED_SERVER_STATE_NOT_ADOPTED", "UNRELEASE_SHARED_SERVER_STATE_ADOPTED"},
	} {
		values := daemonv1.File_halvo_daemon_v1_node_link_proto.Enums().ByName(name).Values()
		var got []protoreflect.Name
		for i := range values.Len() {
			if value := values.Get(i); value.Number() == protoreflect.EnumNumber(i) {
				got = append(got, value.Name())
			}
		}
		if !slices.Equal(got, want) || values.Len() != len(want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	// Absent and 0 differ: the default against off or no redirect.
	settings := (&daemonv1.NodeSettings{}).ProtoReflect().Descriptor().Fields()
	for _, name := range []protoreflect.Name{"backup_export_max_bytes", "pull_max_redirects"} {
		if !settings.ByName(name).HasOptionalKeyword() {
			t.Errorf("NodeSettings.%s cannot tell absent from 0", name)
		}
	}
	proto := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, text := range []string{
		"files in bytes. Absent: the daemon's default, min(100 GiB, 20 % of the\n  // backups filesystem). 0: exports are off and every download streams.",
		"pull_private_allowlist = 29; // ≤ 32; empty = off.",
		"pull_max_redirects = 31; // 0–10; absent: the daemon keeps 5.",
		"string host = 1; // 1–253 bytes",
		"repeated uint32 ports = 2; // 1–16 ports, each 1–65535; never empty",
		"v1.13 (SPEC-0014 D78, TASK-0511) pull_private_allowlist, pull_plain_http\n  // and pull_max_redirects; never container_access",
		"Before it registers anything, the target compares pool_id with its\n// own pool and both identities with the directories it opened",
		"it to the target first. Only after the target answered NOT_ADOPTED",
		"The source never deletes pool data.",
		"tree, 64 lowercase hex characters; empty from an older daemon.",
	} {
		if !strings.Contains(proto, text) {
			t.Errorf("node_link.proto lacks %q", text)
		}
	}
}

// Task: TASK-0511 AC-01 AC-04 (SPEC-0006 C6-1 to C6-3, SPEC-0011 C11-1, C11-3, SPEC-0014 C14-2)
func TestTASK0511PanelShapes(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	requireTask0511Schemas(t, schemas, []task0511Bound{
		{"BackupDownloadGrant", "resumable", "type", "boolean"},
		{"BackupDownloadGrant", "size_bytes", "minimum", "0"},
		{"BackupDownloadGrant", "size_bytes", "format", "int64"},
		{"BackupDownloadGrant", "sha256", "pattern", "^[0-9a-f]{64}$"},
		{"BackupDownloadGrant", "progress_bytes", "minimum", "0"},
		{"Backup", "content_digest", "pattern", "^restic-tree:[0-9a-f]{64}$"},
		{"Backup", "archive_sha256", "pattern", "^[0-9a-f]{64}$"},
		{"Backup", "archive_sha256_at", "format", "date-time"},
		{"PullAllowEntry", "host", "maxLength", "253"},
		{"PullAllowEntry", "ports", "minItems", "1"},
		{"PullAllowEntry", "ports", "maxItems", "16"},
		{"TransferCreate", "take_backup_ids", "maxItems", "1000"},
		{"TransferCreate", "take_backup_ids", "uniqueItems", "true"},
		{"TransferCreate", "mode", "$ref", componentPrefix + "TransferMode"},
		{"Transfer", "take_backup_ids", "maxItems", "1000"},
		{"Transfer", "mode", "$ref", componentPrefix + "TransferMode"},
		{"Node", "storage_pool", "$ref", componentPrefix + "NodeStoragePool"},
		{"Node", "storage_pool", "readOnly", "true"},
		{"NodeStoragePool", "pool_id", "maxLength", "64"},
		{"NodeStoragePool", "name", "maxLength", "64"},
		{"NodeStoragePool", "reason", "maxLength", "64"},
	})
	prop := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	port := lookup(prop("PullAllowEntry", "ports"), "items")
	requireTask0509Value(t, port, "minimum", "1")
	requireTask0509Value(t, port, "maximum", "65535")
	for _, schema := range []string{"TransferCreate", "Transfer"} {
		requireTask0509Value(t, lookup(prop(schema, "take_backup_ids"), "items"), "$ref", componentPrefix+"BackupID")
	}
	for _, field := range []string{"archive_sha256", "archive_sha256_at"} {
		if got := names(lookup(prop("Backup", field), "type")); !slices.Equal(got, []string{"string", "null"}) {
			t.Errorf("Backup.%s type = %v", field, got)
		}
	}
	closedObject(t, schemas, "PullAllowEntry", "host ports", "host ports")
	closedObject(t, schemas, "NodeStoragePool", "pool_id name usable reason", "pool_id name usable reason")

	for _, schema := range []string{"NodeSettings", "NodeSettingsUpdate"} {
		requireTask0511Schemas(t, schemas, []task0511Bound{
			{schema, "pull_private_allowlist", "maxItems", "32"},
			{schema, "pull_max_redirects", "minimum", "0"},
			{schema, "pull_max_redirects", "maximum", "10"},
			{schema, "backup_export_max_bytes", "minimum", "0"},
			{schema, "backup_export_max_bytes", "format", "int64"},
		})
		requireTask0509Value(t, lookup(prop(schema, "pull_private_allowlist"), "items"), "$ref", componentPrefix+"PullAllowEntry")
		for field, ref := range map[string]string{"pull_plain_http": "PullPlainHttpMode", "backup_archive_digest": "BackupArchiveDigest"} {
			node := prop(schema, field)
			if branches := lookup(node, "oneOf"); branches != nil {
				node = branches.Content[0]
			}
			requireTask0509Value(t, node, "$ref", componentPrefix+ref)
		}
		for field, text := range map[string]string{
			"pull_plain_http": "Defaults to off.", "pull_max_redirects": "Defaults to 5.",
			"backup_archive_digest": "Defaults to on_download.", "backup_export_max_bytes": "Zero turns exports off",
		} {
			if !strings.Contains(lookup(prop(schema, field), "description").Value, text) {
				t.Errorf("%s.%s does not say %q", schema, field, text)
			}
		}
	}
	if !strings.Contains(lookup(prop("NodeSettings", "backup_export_max_bytes"), "description").Value, "Absent: the default of the node") {
		t.Error("NodeSettings.backup_export_max_bytes does not tell absent from 0")
	}
	for name, want := range map[string][]string{
		"PullPlainHttpMode":   {"off", "private", "all"},
		"BackupArchiveDigest": {"on_download", "after_backup"},
		"TransferMode":        {"stream", "shared"},
	} {
		if got := names(lookup(lookup(schemas, name), "enum")); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	locked := names(lookup(lookup(schemas, "RemoteSettingsLockedField"), "enum"))
	if end := len(locked) - len(task0512LockedFields); !slices.Equal(locked[end-len(task0511LockedFields):end], task0511LockedFields) {
		t.Errorf("locked fields = %v", locked)
	}
	// AC-01: every new property of an existing schema stays optional.
	requireTask0511Absent(t, schemas, "TransferCreate", "mode", "absent means stream")
	requireTask0511Optional(t, schemas, map[string][]string{
		"BackupDownloadGrant": {"resumable", "size_bytes", "sha256", "progress_bytes"},
		"Backup":              {"content_digest", "archive_sha256", "archive_sha256_at"},
		"NodeSettings":        strings.Fields(task0511NodeSettingsFieldNames),
		"NodeSettingsUpdate":  strings.Fields(task0511NodeSettingsFieldNames),
		"Node":                {"storage_pool"},
		"TransferCreate":      {"take_backup_ids", "mode"},
		"Transfer":            {"take_backup_ids", "mode"},
	})
}

type task0511Bound struct{ schema, field, key, value string }

func requireTask0511Schemas(t *testing.T, schemas *yaml.Node, rows []task0511Bound) {
	t.Helper()
	for _, row := range rows {
		leaf := lookup(lookup(lookup(lookup(schemas, row.schema), "properties"), row.field), row.key)
		if leaf == nil || leaf.Value != row.value {
			t.Errorf("%s.%s %s = %v, want %s", row.schema, row.field, row.key, leaf, row.value)
		}
	}
}

// requireTask0511Optional: a field with the default keyword counts as
// required in the generated TypeScript client, so the meaning of an absent
// field is in its description.
func requireTask0511Optional(t *testing.T, schemas *yaml.Node, added map[string][]string) {
	t.Helper()
	for schema, fields := range added {
		for _, field := range fields {
			property := lookup(lookup(lookup(schemas, schema), "properties"), field)
			if property == nil {
				t.Errorf("%s.%s is missing", schema, field)
			}
			if lookup(property, "default") != nil {
				t.Errorf("%s.%s has a default and is required in the client", schema, field)
			}
			if slices.Contains(names(lookup(lookup(schemas, schema), "required")), field) {
				t.Errorf("%s.%s became required", schema, field)
			}
		}
	}
}

func requireTask0511Absent(t *testing.T, schemas *yaml.Node, schema, field, meaning string) {
	t.Helper()
	description, _ := stringValue(lookup(lookup(lookup(lookup(schemas, schema), "properties"), field), "description"))
	if !strings.Contains(description, meaning) {
		t.Errorf("%s.%s does not say %q: %q", schema, field, meaning, description)
	}
}

// Task: TASK-0511 AC-02 AC-03
func TestTASK0511PanelOperationsAndCodes(t *testing.T) {
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, entry := range task0511Operations {
		op := lookup(lookup(paths, entry.Path), strings.ToLower(entry.Method))
		requireTask0509Value(t, op, "operationId", entry.ID)
		requireTask0509Value(t, op, "x-halvo-permission", string(entry.Permission))
		requireTask0509Value(t, op, "x-halvo-access", "client")
		requireTask0509Value(t, op, "x-halvo-transfer", "allowed")
		requireTask0509Value(t, op, "x-halvo-node-maintenance", "allowed")
		security := lookup(op, "security")
		if security == nil || len(security.Content) != 2 || lookup(security.Content[0], "session") == nil || lookup(security.Content[1], "apiKeyBearer") == nil {
			t.Errorf("%s: session and API key authentication are required", entry.ID)
		}
		codes, _ := apierrors.OperationErrors(entry.ID)
		for _, code := range []apierrors.Code{apierrors.CrossOriginRejected, apierrors.Forbidden, apierrors.NotFound, apierrors.NotImplemented, apierrors.ServerSuspended, apierrors.Unauthorized, apierrors.ValidationFailed} {
			if !slices.Contains(codes, code) {
				t.Errorf("%s lacks %s", entry.ID, code)
			}
		}
		if !slices.Contains(activity.NotRecorded(), entry.ID) {
			t.Errorf("%s is neither recorded nor listed as not recorded", entry.ID)
		}
	}
	for code, status := range task0511ErrorStatuses {
		if d, ok := apierrors.Describe(code); !ok || d.Status != status {
			t.Errorf("error %s: %+v", code, d)
		}
	}
	for code, operations := range map[apierrors.Code][]string{
		"transfer_shared_unavailable":    {"startServerTransfer"},
		"storage_pool_capacity_exceeded": {"createServer", "startServerTransfer", "updateServerResources"},
	} {
		var got []string
		for i := 1; i < len(paths.Content); i += 2 {
			for _, method := range httpMethods {
				op := lookup(paths.Content[i], method)
				if op != nil && slices.Contains(names(lookup(op, "x-halvo-errors")), string(code)) {
					got = append(got, lookup(op, "operationId").Value)
				}
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, operations) {
			t.Errorf("%s is declared by %v, want %v", code, got, operations)
		}
	}
	if codes, _ := apierrors.OperationErrors("startServerTransfer"); !slices.Contains(codes, apierrors.BackupLocked) {
		t.Error("startServerTransfer lacks backup_locked (SPEC-0011 D51)")
	}
}

// Task: TASK-0511 AC-01 AC-02 (SPEC-0011 C11-2)
func TestTASK0511BackupDeleteReason(t *testing.T) {
	for _, properties := range []map[string]any{{}, {"reason": "user"}, {"reason": "transfer"}} {
		if err := activity.ValidateProperties(activity.ServerBackupDelete, properties); err != nil {
			t.Errorf("%v refused: %v", properties, err)
		}
	}
	for _, properties := range []map[string]any{{"reason": ""}, {"reason": "retention"}, {"cause": "user"}} {
		if err := activity.ValidateProperties(activity.ServerBackupDelete, properties); err == nil {
			t.Errorf("%v accepted", properties)
		}
	}
}

// Task: TASK-0511 AC-01 AC-04 (SPEC-0003 C3-1 to C3-3, SPEC-0014 C14-1)
func TestTASK0511FileAPIShapes(t *testing.T) {
	schemas := componentSchemas(t, daemonOpenAPI)
	for name, want := range map[string][]string{
		"ArchiveFormat":   {"zip", "tar.gz", "tar.bz2", "tar.xz"},
		"ExtractionMode":  {"new", "merge"},
		"ExtractionPhase": {"extracting", "publishing"},
	} {
		if got := names(lookup(lookup(schemas, name), "enum")); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	requireTask0511Schemas(t, schemas, []task0511Bound{
		{"ExtractionRequest", "mode", "$ref", componentPrefix + "ExtractionMode"},
		{"FileOperation", "mode", "$ref", componentPrefix + "ExtractionMode"},
		{"FileOperation", "phase", "$ref", componentPrefix + "ExtractionPhase"},
		{"FileOperation", "partial", "type", "boolean"},
		{"FileOperation", "skipped_by_reason", "$ref", componentPrefix + "SkippedByReason"},
		{"DeleteResult", "kept_entries", "format", "int64"},
		{"DeleteResult", "kept_entries", "minimum", "0"},
	})
	requireTask0511Absent(t, schemas, "ExtractionRequest", "mode", "absent means new")
	closedObject(t, schemas, "SkippedByReason", "links specials conflicts denied", "links specials conflicts denied")
	for _, field := range []string{"links", "specials", "conflicts", "denied"} {
		requireTask0511Schemas(t, schemas, []task0511Bound{{"SkippedByReason", field, "minimum", "0"}, {"SkippedByReason", field, "format", "int64"}})
	}
	requireTask0511Optional(t, schemas, map[string][]string{
		"ExtractionRequest": {"mode"},
		"FileOperation":     {"mode", "phase", "partial", "skipped_by_reason"},
		"DeleteResult":      {"kept_entries"},
	})
	extract, _ := datapath.Lookup("extractArchive")
	for _, code := range []apierrors.Code{"file_exists", "not_found", "file_type_unsupported", "file_denied"} {
		if !slices.Contains(extract.Errors, code) {
			t.Errorf("extractArchive lacks %s", code)
		}
	}
}

// Task: TASK-0511 AC-04 AC-05 (SPEC-0006 C6-4, S-02)
func TestTASK0511BackupDownloadSession(t *testing.T) {
	const path = "/api/servers/{server_id}/backups/{backup_id}/download-sessions/{session_id}"
	methods := map[string]string{"getBackupDownloadSession": "GET", "headBackupDownloadSession": "HEAD"}
	found := 0
	for _, e := range datapath.SessionEndpoints() {
		method, ok := methods[e.OperationID]
		if !ok {
			if e.Scope != datapath.ScopeFilesRead {
				t.Errorf("%s has scope %s", e.OperationID, e.Scope)
			}
			continue
		}
		found++
		class := datapath.RouteTransfer
		if method == "HEAD" {
			class = datapath.RouteREST
		}
		if e.Method != method || e.Path != path || e.Scope != "backup.download" || len(e.Perms) != 0 || e.PermsParam != "" || e.CredentialCookie != sessionCookieName || e.CredentialFormField != "" || e.RouteClass != class {
			t.Errorf("%s = %+v", e.OperationID, e)
		}
		if _, token := datapath.Lookup(e.OperationID); token {
			t.Errorf("%s accepts a token", e.OperationID)
		}
	}
	if found != len(methods) {
		t.Fatalf("%d backup session reads, want %d", found, len(methods))
	}
	doc := loadPanel(t, daemonOpenAPI)
	headers := lookup(lookup(doc, "components"), "headers")
	requireTask0509Value(t, lookup(lookup(headers, "BackupExportETag"), "schema"), "pattern", `^"sha256-[0-9a-f]{64}"$`)
	requireTask0509Value(t, lookup(lookup(headers, "ReprDigest"), "schema"), "pattern", `^sha-256=:[A-Za-z0-9+/]{43}=:$`)
	item := lookup(lookup(doc, "paths"), path)
	for _, method := range []string{"get", "head"} {
		op := lookup(item, method)
		responses := lookup(op, "responses")
		if got := mappingKeys(responses); !slices.Equal(got, []string{"200", "206", "416", "default"}) {
			t.Errorf("%s responses = %v", method, got)
		}
		for _, status := range []string{"200", "206"} {
			got := mappingKeys(lookup(lookup(responses, status), "headers"))
			for _, header := range []string{"Accept-Ranges", "ETag", "Repr-Digest", "Content-Disposition"} {
				if !slices.Contains(got, header) {
					t.Errorf("%s %s lacks %s", method, status, header)
				}
			}
		}
		var parameters []string
		for _, p := range lookup(op, "parameters").Content {
			if ref := lookup(p, "$ref"); ref != nil {
				parameters = append(parameters, strings.TrimPrefix(ref.Value, "#/components/parameters/"))
			}
		}
		if !slices.Equal(parameters, []string{"ServerID", "DownloadSessionID", "Range", "IfRange"}) {
			t.Errorf("%s parameters = %v", method, parameters)
		}
	}
	exchange := lookup(lookup(lookup(lookup(doc, "paths"), backupDownloadPath), "post"), "responses")
	created := lookup(exchange, "303")
	if got := mappingKeys(lookup(created, "headers")); !slices.Equal(got, []string{"Location"}) {
		t.Errorf("downloadBackup 303 headers = %v; Set-Cookie is never a generated header (S-13)", got)
	}
	if description, _ := stringValue(lookup(created, "description")); !strings.Contains(description, "sets the "+sessionCookieName+" cookie") {
		t.Errorf("downloadBackup 303 does not name its cookie: %q", description)
	}
}

// Every other placement of the session cookie stays ungeneratable (S-02).
//
// Task: TASK-0511 AC-05
func TestAttackTASK0511SessionCookiePlacement(t *testing.T) {
	const get = "getBackupDownloadSession"
	for name, tc := range map[string]struct {
		op   dataOperation
		want string
	}{
		"files scope on the backup route": {dataOperation{ID: get, Method: "GET", Path: backupSessionPath, Scope: "files.read"}, "allowed only for"},
		"backup scope on the file route":  {dataOperation{ID: "getDownloadSession", Method: "GET", Path: sessionPath, Scope: "backup.download"}, "allowed only for"},
		"backup read on the file route":   {dataOperation{ID: get, Method: "GET", Path: sessionPath, Scope: "backup.download"}, "allowed only for"},
		"another method":                  {dataOperation{ID: get, Method: "POST", Path: backupSessionPath, Scope: "backup.download"}, "allowed only for"},
		"another operation":               {dataOperation{ID: "downloadBackup", Method: "GET", Path: backupSessionPath, Scope: "backup.download"}, "allowed only for"},
	} {
		if err := checkSessionCookieException(tc.op, sessionCookieName); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, op := range map[string]dataOperation{
		"listed read with a token":   {ID: get, Method: "GET", Path: backupSessionPath, Scope: "backup.download"},
		"unlisted read on the route": {ID: "readBackupExport", Method: "GET", Path: backupSessionPath, Scope: "backup.download"},
	} {
		if err := checkSessionCookieException(op, ""); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := checkSessionCookieException(dataOperation{ID: get, Method: "GET", Path: backupSessionPath, Scope: "backup.download"}, sessionCookieName); err != nil {
		t.Errorf("the declared read was refused: %v", err)
	}
}
