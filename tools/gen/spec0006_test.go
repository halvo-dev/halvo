package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type spec0006Operation struct {
	ID         string                 `json:"id"`
	Method     string                 `json:"method"`
	Path       string                 `json:"path"`
	Permission permissions.Permission `json:"permission"`
	Errors     []apierrors.Code       `json:"errors"`
	Owner      string                 `json:"owner"`
	Request    string                 `json:"request"`
	Response   string                 `json:"response"`
	Status     int                    `json:"status"`
}

var spec0006Operations = func() map[string]spec0002Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0006-operations.json")
	if err != nil {
		panic(err)
	}
	var ops []spec0006Operation
	if err = json.Unmarshal([]byte(text), &ops); err != nil {
		panic(err)
	}
	out := map[string]spec0002Operation{}
	for _, o := range ops {
		out[o.ID] = spec0002Operation{o.Method, o.Path, o.Permission, o.Errors}
	}
	return out
}()

var spec0006ErrorStatuses = map[apierrors.Code]int{
	"backup_limit_reached": 409, "backup_locked": 409, "backup_not_ready": 409, "backup_target_unavailable": 503,
	"backup_target_in_use": 409, "backup_repository_busy": 409, "backup_storage_limit": 409, "backup_too_large": 409,
	"restore_space_insufficient": 409, "restore_verification_failed": 409, "restore_incomplete": 409, "restore_timeout": 504,
	"backup_timeout": 504, "backup_failed": 500, "backup_ignore_invalid": 422, "backup_wrong_node": 409,
	"server_restoring": 409, "backup_busy": 409, "backup_interrupted": 500, "recovery_rotation_running": 409,
}

var spec0006PermissionKeys = []permissions.Permission{
	"admin.backup_targets.manage", "admin.backups.manage", "admin.backups.read", "server.backups.create",
	"server.backups.delete", "server.backups.download", "server.backups.read", "server.backups.restore",
}

// Explicit additions to previously frozen operations; the historical tests
// retain their baseline assertions and add these codes, never discard them.
func withSpec0006Errors(id string, codes []apierrors.Code) []apierrors.Code {
	out := slices.Clone(codes)
	if id == "createServer" {
		out = append(out, "backup_not_ready", "backup_repository_busy", "backup_target_unavailable", "backup_wrong_node")
	}
	if id == "powerServer" {
		out = append(out, "restore_incomplete")
	}
	if slices.Contains([]string{"powerServer", "reinstallServer", "createFilesToken", "createServerAllocation", "updateServerAllocation", "setPrimaryServerAllocation", "deleteServerAllocation", "createSubuser", "updateSubuser", "deleteSubuser", "updateServerStartup", "updateServerSettings", "reinstallClientServer"}, id) {
		out = append(out, "server_restoring")
	}
	slices.Sort(out)
	return withSpec0009Errors(id, slices.Compact(out))
}

// AC: SPEC-0006 AC-01
func TestSPEC0006Catalogs(t *testing.T) {
	if len(spec0006ErrorStatuses) != 20 || len(spec0006PermissionKeys) != 8 {
		t.Fatal("contract catalog counts")
	}
	for code, status := range spec0006ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) {
			t.Errorf("%s: %+v", code, d)
		}
	}
	for _, key := range spec0006PermissionKeys {
		d, ok := permissions.Describe(key)
		if !ok || d.DescriptionEN == "" || d.DescriptionDE == "" {
			t.Errorf("%s: %+v", key, d)
		}
		if strings.HasPrefix(string(key), "admin.") && slices.Contains(d.GrantableTo, permissions.GrantTarget("subuser")) {
			t.Errorf("admin permission grantable to subusers: %s", key)
		}
	}
}

// Cross-review: the create-from-backup field adds to the base permission;
// it must never turn an existing request's permission into an alternative.
func TestAttackSPEC0006PresencePermission(t *testing.T) {
	rules := permissions.OperationRules("createServer")
	if len(rules) != 2 || rules[0].Permission != permissions.AdminServersCreate || rules[0].WhenPresent ||
		!rules[1].WhenPresent || rules[1].Field != "from_backup_id" || rules[1].Value != "" || rules[1].Permission != permissions.AdminBackupsManage {
		t.Fatalf("createServer permissions: %+v", rules)
	}
	text := contractText(t, "contracts/openapi/panel.yaml")
	for _, mutation := range []struct{ old, new string }{
		{"present: admin.backups.manage", "present: none"},
		{"present: admin.backups.manage", "present: server.backups.read"},
		{"present: admin.backups.manage", "present: unknown.permission"},
		{"present: admin.backups.manage", "present: [admin.backups.manage]"},
		{"field: from_backup_id", "field: missing"},
		{"field: from_backup_id", "field: name"},
		{"present: admin.backups.manage", "present: admin.backups.manage\n        values: {}"},
		{"      x-halvo-permission: admin.servers.create\n", ""},
	} {
		broken := inOperation(t, text, "createServer", mutation.old, mutation.new)
		if _, err := validateOpenAPIText(t, broken); err == nil {
			t.Errorf("accepted invalid presence rule: %s", mutation.new)
		}
	}
	base, err := loadBaseline(realInputs(t).spec0005)
	if err != nil {
		t.Fatal(err)
	}
	// A permission attached to a formerly supported optional property is a
	// breaking change. Validation alone cannot detect the baseline property.
	changed := inOperation(t, text, "createServer", "field: from_backup_id", "field: owner_id")
	current, err := loadBaseline(baselineInputs{strings.NewReader(changed), strings.NewReader(contractText(t, "contracts/errors.yaml")), strings.NewReader(contractText(t, "contracts/permissions.yaml"))})
	if err != nil {
		t.Fatal(err)
	}
	if checkAdditive(base, current) == nil {
		t.Fatal("accepted extra permission on an existing optional property")
	}
}

func TestSPEC0006ReviewCompleteness(t *testing.T) {
	fixture, err := readRepositoryFile("tools/gen/testdata/spec0006-operations.json")
	if err != nil {
		t.Fatal(err)
	}
	var operations []spec0006Operation
	if err := json.Unmarshal([]byte(fixture), &operations); err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.Owner != "0056" && op.Owner != "0057" {
			t.Errorf("%s lacks an implementation owner: %s", op.ID, op.Owner)
		}
		if op.ID == "listNodeServerTombstones" && op.Owner != "0056" {
			t.Fatal("TASK-0056 owns the tombstone read")
		}
	}
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	for id, want := range map[string][]apierrors.Code{
		"powerServer":           {"restore_incomplete", "server_restoring"},
		"reinstallServer":       {"server_restoring"},
		"reinstallClientServer": {"server_restoring"},
		"deleteBackup":          {"backup_busy", "server_restoring"},
		"deleteAdminBackup":     {"backup_busy", "server_restoring"},
		"updateBackupTarget":    {"conflict"},
		// TASK-0172: SPEC-0006 Dependencies §2 / D43 and SPEC-0005 D15/D30 apply to backup admission.
		"createBackup":       {"server_installing"},
		"createServer":       {"backup_repository_busy", "backup_target_unavailable"},
		"restoreBackup":      {"backup_wrong_node", "server_suspended", "storage_migration_required"},
		"restoreAdminBackup": {"server_deleting", "server_suspended", "storage_migration_required"},
	} {
		codes, _ := apierrors.OperationErrors(id)
		for _, code := range want {
			if !slices.Contains(codes, code) {
				t.Errorf("%s lacks %s", id, code)
			}
		}
	}
	// TASK-0172: deleting client servers are hidden with 404 before backup/restore admission (SPEC-0005 D15).
	for _, id := range []string{"restoreBackup", "deleteBackup"} {
		codes, _ := apierrors.OperationErrors(id)
		if slices.Contains(codes, apierrors.ServerDeleting) {
			t.Errorf("%s must retain its deleting-server 404 boundary", id)
		}
	}
	codes, _ := apierrors.OperationErrors("createConsoleToken")
	if slices.Contains(codes, "server_restoring") {
		t.Fatal("restore must keep console token issuance available")
	}
	for _, endpoint := range datapath.Endpoints() {
		if endpoint.Scope == "files.write" && !slices.Contains(endpoint.Errors, "server_restoring") {
			t.Errorf("%s lacks write-fence refusal", endpoint.OperationID)
		}
	}
	params := lookup(operationNode(t, paths, "getRecoveryStatus"), "parameters")
	if params == nil || len(params.Content) != 2 || lookup(params.Content[0], "$ref").Value != "#/components/parameters/Cursor" || lookup(params.Content[1], "$ref").Value != "#/components/parameters/Limit" {
		t.Fatal("rotation repositories must be pageable")
	}
	filtered := false
	for _, param := range lookup(operationNode(t, paths, "listSuspiciousBackups"), "parameters").Content {
		if name := lookup(param, "name"); name != nil && name.Value == "node_id" {
			filtered = true
		}
	}
	if !filtered {
		t.Fatal("node suspicious-backup filter missing")
	}
	schemas := lookup(lookup(panel, "components"), "schemas")
	for object, field := range map[string]string{"Backup": "progress", "Server": "restore_progress"} {
		property := lookup(lookup(lookup(schemas, object), "properties"), field)
		if property == nil || lookup(property, "oneOf") == nil {
			t.Fatalf("%s.%s must expose nullable progress", object, field)
		}
	}
	progress := lookup(schemas, "BackupOperationProgress")
	closedObject(t, schemas, "BackupOperationProgress", "operation_id bytes_done bytes_total permille updated_at", "operation_id bytes_done bytes_total permille updated_at")
	props := lookup(progress, "properties")
	if lookup(lookup(props, "permille"), "maximum").Value != "1000" || lookup(lookup(props, "updated_at"), "format").Value != "date-time" {
		t.Fatal("progress bounds/time missing")
	}
}

// AC: SPEC-0006 AC-01
func TestSPEC0006Operations(t *testing.T) {
	if len(spec0006Operations) != 27 {
		t.Fatalf("26 backup operations plus tombstone amendment, got %d", len(spec0006Operations))
	}
	for id, want := range spec0006Operations {
		rules := permissions.OperationRules(id)
		codes, ok := apierrors.OperationErrors(id)
		if len(rules) != 1 || !rules[0].Authenticated || rules[0].Method != want.method || rules[0].Path != want.path || rules[0].Permission != withSpec0010Permission(id, want.permission) || !ok || !slices.Equal(codes, withSpec0009Errors(id, want.errors)) {
			t.Errorf("%s: %+v %v, want %+v", id, rules, codes, want)
		}
	}
	doc := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(doc, "paths")
	create := operationNode(t, paths, "createBackup")
	restore := operationNode(t, paths, "restoreAdminBackup")
	if !strings.Contains(lookup(create, "description").Value, "server.backups.delete") || !strings.Contains(lookup(restore, "description").Value, "admin.servers.read") {
		t.Fatal("additional field/resource checks are not documented")
	}
	readTokens := []string{"createConsoleToken", "createInstallLogToken", "createConsoleLogToken"}
	for _, rule := range permissions.Rules() {
		if strings.HasPrefix(rule.Path, "/api/client/servers/{server_id}/") && rule.Method != "GET" && !slices.Contains(readTokens, rule.OperationID) {
			codes, _ := apierrors.OperationErrors(rule.OperationID)
			if !slices.Contains(codes, "server_restoring") {
				t.Errorf("%s lacks restore conflict", rule.OperationID)
			}
		}
	}
}

// AC: SPEC-0006 AC-01
func TestSPEC0006NodeLinkNumbers(t *testing.T) {
	fd := daemonv1.File_halvo_daemon_v1_node_link_proto
	check := func(name string, want map[string]protoreflect.FieldNumber) {
		t.Helper()
		m := fd.Messages().ByName(protoreflect.Name(name))
		if m == nil {
			t.Fatal(name)
		}
		for n, num := range want {
			f := m.Fields().ByName(protoreflect.Name(n))
			if f == nil || f.Number() != num {
				t.Errorf("%s.%s != %d", name, n, num)
			}
		}
	}
	check("Command", map[string]protoreflect.FieldNumber{"backup_server": 19, "restore_backup": 20, "prepare_backup_download": 21, "forget_snapshots": 22, "delete_repository": 23, "list_snapshots": 24, "init_repository": 30, "add_recovery_key": 31, "remove_key": 32, "write_recovery_file": 33, "prune_repository": 34, "unlock_repository": 35, "repository_stats": 36, "sample_restore": 37, "remove_recovery_file": 38})
	check("ConnectRequest", map[string]protoreflect.FieldNumber{"backup_progress": 6, "operation_event": 20, "backups_dir_usage": 21})
	check("OperationEvent", map[string]protoreflect.FieldNumber{"download": 3, "lease": 4})
	check("OperationEventAck", map[string]protoreflect.FieldNumber{"seq": 1, "epoch": 2})
	check("BackupProgress", map[string]protoreflect.FieldNumber{"attempt_id": 8})
	check("ConnectResponse", map[string]protoreflect.FieldNumber{"operation_event_ack": 20})
	check("NodeSettings", map[string]protoreflect.FieldNumber{"backup_upload_limit_kib": 5, "backup_download_limit_kib": 6, "backup_local_max_bytes": 7})
	check("PrepareBackupDownload", map[string]protoreflect.FieldNumber{"token_jti": 8, "lease": 9})
	check("BackupServer", map[string]protoreflect.FieldNumber{"lease": 9, "attempt_id": 10})
	check("RestoreBackup", map[string]protoreflect.FieldNumber{"lease": 9})
	check("ManagementOutcome", map[string]protoreflect.FieldNumber{"server_key_id": 6, "recovery_key_id": 7, "restore_size_bytes": 8, "restore_file_count": 9, "backend_bytes": 10, "sample_files": 11, "sample_failed_path": 12})
	check("SnapshotList", map[string]protoreflect.FieldNumber{"next_cursor": 3, "cursor_reset": 4})
	check("CommandStatus", map[string]protoreflect.FieldNumber{"fenced": 5, "attempt_id": 6})
	check("CommandResult", map[string]protoreflect.FieldNumber{"backup": 8, "restore": 9, "snapshots": 10, "management": 11})
	for name, nums := range map[string][]protoreflect.FieldNumber{"NodeSettings": {8, 9}} {
		for _, n := range nums {
			if fd.Messages().ByName(protoreflect.Name(name)).Fields().ByNumber(n) != nil {
				t.Errorf("%s field %d is occupied", name, n)
			}
		}
	}
	old := map[string]bool{}
	text := contractText(t, "tools/gen/breaking-spec0005/halvo/daemon/v1/node_link.proto")
	for _, n := range regexp.MustCompile(`enum (\w+)`).FindAllStringSubmatch(text, -1) {
		old[n[1]] = true
	}
	for i := 0; i < fd.Enums().Len(); i++ {
		e := fd.Enums().Get(i)
		if !old[string(e.Name())] {
			if e.Values().Get(0).Number() != 0 || !strings.HasSuffix(string(e.Values().Get(0).Name()), "_UNSPECIFIED") {
				t.Errorf("%s lacks UNSPECIFIED", e.Name())
			}
		}
	}
	proto := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	proto = proto[strings.Index(proto, "// SPEC-0006 D44: NodeLink v1.5 backup contracts."):]
	for _, n := range []string{"credential", "password", "recovery_password", "new_password"} {
		for _, m := range regexp.MustCompile(`(?m)^.*string `+n+` =.*$`).FindAllString(proto, -1) {
			if !strings.Contains(strings.ToLower(m), "secret") {
				t.Errorf("undocumented secret: %s", m)
			}
		}
	}
	for _, line := range regexp.MustCompile(`(?m)^[ \t]*(?:bytes|repeated)[ \t]+.*$`).FindAllString(proto, -1) {
		if !strings.Contains(line, "≤") && !strings.Contains(line, "<=") {
			t.Errorf("undocumented field bound: %s", line)
		}
	}
	for _, f := range []string{"host_path", "path", "root", "s3", "secret_access_key"} {
		if fd.Messages().ByName("RepositoryAccess").Fields().ByName(protoreflect.Name(f)) != nil {
			t.Errorf("RepositoryAccess carries %s", f)
		}
	}
}

// AC: SPEC-0006 AC-01
// AC: SPEC-0006 AC-02
func TestSPEC0006FileContracts(t *testing.T) {
	c, err := readBackupContract(realInputs(t).backup)
	if err != nil {
		t.Fatal(err)
	}
	goData, err := renderBackupGo(c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(goData, []byte(contractText(t, "gen/backup/files.go"))) {
		t.Fatal("stale backup Go types")
	}
	if !bytes.Equal(renderBackupTS(c), []byte(contractText(t, "web/api-client/src/backup.ts"))) {
		t.Fatal("stale backup TS types")
	}
	for i := range c.schemas {
		b, err := marshalJSONValue(c.schemas[i])
		if err != nil {
			t.Fatal(err)
		}
		for _, change := range []func(string) string{
			func(s string) string {
				return strings.Replace(s, `"additionalProperties":false`, `"additionalProperties":true`, 1)
			},
			func(s string) string {
				return strings.Replace(s, `"type":"object"`, `"type":"object","unknownKeyword":true`, 1)
			},
		} {
			s, err := parseJSONTree([]byte(change(string(b))), 16)
			if err == nil {
				err = checkBackupSchema(s, 0)
			}
			if err == nil {
				t.Fatal("unsafe schema accepted")
			}
		}
	}
}

// AC: SPEC-0006 AC-02
func TestAttackBackupContracts(t *testing.T) {
	for _, data := range []string{`{"type":"object","type":"string"}`, strings.Repeat("[", 20) + strings.Repeat("]", 20), `{"type":"object","$ref":"https://attacker.invalid"}`, `{"type":"array","items":{"type":"string"}}`} {
		s, err := parseJSONTree([]byte(data), 16)
		if err == nil {
			err = checkBackupSchema(s, 0)
		}
		if err == nil {
			t.Errorf("accepted %s", data)
		}
	}
	for i := range 5 {
		in := realInputs(t).backup
		in[i] = strings.NewReader("{}")
		if _, err := readBackupContract(in); err == nil {
			t.Errorf("invalid backup input %d accepted", i)
		}
	}
	c, err := readBackupContract(realInputs(t).backup)
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(c.kat), `"password": "CONTRACT`, `"password": "CORRUPT`, 1)
	if validateRecoveryKAT([]byte(bad), c.schemas[0]) == nil {
		t.Fatal("corrupt KAT accepted")
	}
	bad = strings.Replace(string(c.paths), ".halvo-recovery/", "../", 1)
	if validateRepositoryPaths([]byte(bad)) == nil {
		t.Fatal("noncanonical sidecar accepted")
	}
}

func TestSPEC0006DownloadContract(t *testing.T) {
	ep, ok := datapath.Lookup("downloadBackup")
	if !ok || ep.Method != "POST" || ep.Path != backupDownloadPath || ep.Scope != "backup.download" || ep.CredentialFormField != "token" || ep.RouteClass != datapath.RouteTransfer || len(ep.Perms) != 0 {
		t.Fatalf("backup download: %+v", ep)
	}
	base := daemonContractText(t)
	for _, change := range []struct{ old, new string }{
		{`x-halvo-scope: "backup.download"`, `x-halvo-scope: "files.read"`},
		{"/backups/{backup_id}/download:", "/backups/{backup_id}/other:"},
		{`operationId: downloadBackup`, `operationId: fakeDownload`},
	} {
		_, err := validateDaemonText(t, strings.Replace(base, change.old, change.new, 1))
		if err == nil {
			t.Errorf("unsafe form exception accepted: %s", change.new)
		}
	}
}

// AC: SPEC-0006 AC-01
func TestSPEC0006IDPatterns(t *testing.T) {
	s := componentSchemas(t, "contracts/openapi/panel.yaml")
	for n, p := range map[string]ids.Prefix{"BackupID": ids.Backup, "BackupTargetID": ids.BackupTarget, "BackupRepositoryID": ids.BackupRepository, "RestoreID": ids.Restore, "DownloadID": ids.BackupDownload, "BackupAttemptID": ids.BackupAttempt, "RecoveryRotationID": ids.RecoveryRotation, "RepositoryLeaseID": ids.RepositoryLease} {
		pattern := lookup(lookup(s, n), "pattern")
		if pattern == nil || pattern.Value != "^"+string(p)+"_[0-9a-z]{26}$" {
			t.Errorf("%s pattern", n)
			continue
		}
		if !regexp.MustCompile(pattern.Value).MatchString(ids.New(p)) {
			t.Error(n)
		}
	}
}

func TestSPEC0006SchemasAndSecrets(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	baseline := componentSchemas(t, spec0005OpenAPIFile)
	var inspect func(*yaml.Node, string)
	inspect = func(n *yaml.Node, where string) {
		if n == nil {
			return
		}
		if n.Kind == yaml.MappingNode {
			if typ := lookup(n, "type"); typ != nil && typ.Value == "object" {
				if a := lookup(n, "additionalProperties"); (a == nil || a.Value != "false") && where != "WebhookUpdate/properties/headers" && !spec0013BoundedMaps[where] && !task0510BoundedMaps[where] {
					t.Errorf("%s: open object", where)
				}
			}
			if typ := lookup(n, "type"); typ != nil && typ.Value == "array" {
				if lookup(n, "maxItems") == nil {
					t.Errorf("%s: unbounded array", where)
				}
			}
			for i := 0; i < len(n.Content); i += 2 {
				inspect(n.Content[i+1], where+"/"+n.Content[i].Value)
			}
		} else {
			for _, x := range n.Content {
				inspect(x, where)
			}
		}
	}
	for _, name := range mappingKeys(schemas) {
		if lookup(baseline, name) == nil {
			inspect(lookup(schemas, name), name)
		}
	}
	// A nullable enum must use oneOf(ref, null): adding null only to type
	// while keeping a string-only enum would still reject null in JSON Schema.
	restoreState := lookup(lookup(lookup(schemas, "Server"), "properties"), "restore_state")
	if lookup(restoreState, "oneOf") == nil || lookup(restoreState, "enum") != nil {
		t.Fatal("restore_state must permit JSON null")
	}
	for name, props := range map[string][]string{
		"Backup":              {"incomplete", "unreadable_files", "attempts", "deletion_state"},
		"BackupTarget":        {"max_bytes", "min_free_bytes", "used_bytes", "used_measured_at", "protected"},
		"RecoveryRotation":    {"old_fingerprint", "new_fingerprint", "repositories", "next_cursor"},
		"NodeSettings":        {"backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes"},
		"NodeSettingsUpdate":  {"backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes"},
		"ServerCreateRequest": {"backup_limit", "from_backup_id"}, "Server": {"backup_limit", "restore_state"}, "Node": {"backups_dir"},
	} {
		for _, prop := range props {
			if lookup(lookup(lookup(schemas, name), "properties"), prop) == nil {
				t.Errorf("missing %s.%s", name, prop)
			}
		}
	}
	for _, name := range []string{"BackupTargetS3Create", "BackupTargetS3Update"} {
		s := lookup(lookup(lookup(schemas, name), "properties"), "secret_access_key")
		if lookup(s, "writeOnly") == nil || lookup(s, "writeOnly").Value != "true" {
			t.Fatal("S3 secret must be write-only")
		}
	}
	// Walk all successful response references, recursively. A request schema
	// accidentally reused as a response must fail even if the field is writeOnly.
	var noSecrets func(*yaml.Node, map[string]bool)
	noSecrets = func(n *yaml.Node, seen map[string]bool) {
		if n == nil {
			return
		}
		if n.Kind == yaml.MappingNode {
			if r := lookup(n, "$ref"); r != nil {
				if name, ok := strings.CutPrefix(r.Value, componentPrefix); ok && !seen[name] {
					seen[name] = true
					noSecrets(lookup(schemas, name), seen)
				}
			}
			if p := lookup(n, "properties"); p != nil {
				for _, key := range []string{"password", "recovery_password", "credential", "server_key", "secret_access_key"} {
					if lookup(p, key) != nil {
						t.Errorf("response leaks %s", key)
					}
				}
			}
		}
		for _, x := range n.Content {
			noSecrets(x, seen)
		}
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for id := range spec0006Operations {
		noSecrets(lookup(operationNode(t, paths, id), "responses"), map[string]bool{})
	}
	query := lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "parameters"), "UserQuery")
	if lookup(lookup(query, "schema"), "minLength").Value != "2" {
		t.Fatal("user search minimum differs from D75")
	}
	// Normative behavior: TASK-0056 supplies the DB default; TASK-0057 changes
	// ParseServerCreate so missing backup_limit means 0, not
	// an unlimited number of backups. A schema default makes it required
	// in openapi-typescript, so keep the rule in the description (D94).
	create := lookup(schemas, "ServerCreateRequest")
	limit := lookup(lookup(create, "properties"), "backup_limit")
	if slices.Contains(names(lookup(create, "required")), "backup_limit") || lookup(limit, "default") != nil || !strings.Contains(lookup(limit, "description").Value, "when absent the server sets backup_limit to 0") {
		t.Fatal("backup_limit must remain optional with absent → 0 (TASK-0057 parser, TASK-0056 DB)")
	}
}

func TestSPEC0005DaemonBaselineAdditive(t *testing.T) {
	read := func() *contractInputs { v := realInputs(t); return &v }
	in := read()
	base, err := loadBaseline(in.spec0005)
	if err != nil {
		t.Fatal(err)
	}
	old, err := loadDaemonContract(in.spec0005Daemon, base.errors, keySet(base.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		t.Fatal(err)
	}
	current, err := validateDaemonText(t, daemonContractText(t))
	if err != nil {
		t.Fatal(err)
	}
	if err = checkDaemonAdditive(old, current); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*dataOperation){func(o *dataOperation) { o.Scope = "backup.download" }, func(o *dataOperation) { o.Path += "-changed" }, func(o *dataOperation) { o.Perms = nil }, func(o *dataOperation) { o.Errors = nil }, func(o *dataOperation) { o.CredentialFormField = "token" }} {
		modified := slices.Clone(current)
		change(&modified[0])
		if checkDaemonAdditive(old, modified) == nil {
			t.Fatal("frozen daemon security change accepted")
		}
	}
}

func TestSPEC0005BaselineIntegrity(t *testing.T) {
	// Baseline hashes are pinned to integration/spec0005 at 9b838fc8093675942e64932cece6fead03fd4a0b.
	for file, want := range spec0005BaselineHashes {
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0005Baseline+"/"+file))))
		if got != want {
			t.Errorf("baseline %s changed", file)
		}
	}
	base, err := loadBaseline(realInputs(t).spec0005)
	if err != nil {
		t.Fatal(err)
	}
	current, err := loadBaseline(baselineInputs{strings.NewReader(contractText(t, "contracts/openapi/panel.yaml")), strings.NewReader(contractText(t, "contracts/errors.yaml")), strings.NewReader(contractText(t, "contracts/permissions.yaml"))})
	if err != nil {
		t.Fatal(err)
	}
	if err = checkAdditive(base, current); err != nil {
		t.Fatal(err)
	}
	current.operations[firstBaselineOperation(t, base, current)].ID = "removed-operation"
	if checkAdditive(base, current) == nil {
		t.Fatal("SPEC-0005 operation removal accepted")
	}
}

var spec0005BaselineHashes = map[string]string{
	"openapi/daemon.yaml":             "1aba95760c430c34f83d15931c884fe35643a97b8c131876ca907f482bc1d37b",
	"errors.yaml":                     "6293837bd8c9268b55f6f2da7733569c9479e5795cea3e4fe6000480cc8b605d",
	"permissions.yaml":                "cc16899c9bfb50a085befdd8440be90047400be6990e39757967585749f3f94b",
	"openapi/panel.yaml":              "41e6db275b1aa8de8169d987f4b566b6ca121a3eaf854d815af646d5a7fb49db",
	"halvo/daemon/v1/node_link.proto": "9068721c6a1ff200f70ebd5d08ab9c9872af6bc1539bc7e087d2b4492fa535c7",
}
