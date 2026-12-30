package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/gen/ws"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// SPEC-0014 AC-01 (TASK-0128): the two panel operations with their
// generated rule, access class, owner task, error codes and bodies; the new
// error codes; the codes added to earlier operations; the permission
// metadata of D66.
// AC: SPEC-0014 AC-01
func TestSPEC0014OperationsAndCatalogs(t *testing.T) {
	if len(spec0014Manifest) != 2 || len(spec0014ErrorStatuses) != 13 {
		t.Fatal("SPEC-0014 delta counts")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, op := range spec0014Manifest {
		rules := permissions.OperationRules(op.ID)
		codes, ok := apierrors.OperationErrors(op.ID)
		if len(rules) != 1 || rules[0].Authenticated != op.Authenticated || rules[0].Method != op.Method || rules[0].Path != op.Path ||
			rules[0].Permission != op.Permission || rules[0].None || !ok || !slices.Equal(codes, withSpec0014Errors(op.ID, op.Errors)) {
			t.Errorf("%s generated rule/error drift: %+v %v", op.ID, rules, codes)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class %q, want %q", op.ID, class, op.Class)
		}
		if op.Transfer != transferAllowed || permissions.TransferConflict(op.ID) {
			t.Errorf("%s is in the transfer conflict state", op.ID)
		}
		if !slices.Contains(codes, "maintenance") || !slices.Contains(codes, "not_implemented") {
			t.Errorf("%s lacks the implicit maintenance or the stub's not_implemented", op.ID)
		}
		node := operationNode(t, paths, op.ID)
		if op.Owner != "TASK-0136" || !strings.HasPrefix(lookup(node, "description").Value, "SPEC-0014") {
			t.Errorf("%s owner", op.ID)
		}
		success := lookup(lookup(node, "responses"), fmt.Sprint(op.Status))
		schema := lookup(lookup(lookup(success, "content"), "application/json"), "schema")
		if lookup(schema, "$ref") == nil || lookup(schema, "$ref").Value != componentPrefix+op.Response || lookup(node, "requestBody") != nil {
			t.Errorf("%s bodies", op.ID)
		}
	}
	// D60: the install-log token is a client route with an admin, node-scoped
	// permission; D57: the node stats need only admin.nodes.read.
	if r := permissions.OperationRules("createInstallLogToken"); r[0].Permission != permissions.AdminServersInstallLog {
		t.Errorf("createInstallLogToken = %+v", r)
	}
	for code, status := range spec0014ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(d.Title) == "" {
			t.Errorf("%s = %+v", code, d)
		}
	}
	for id, added := range spec0014AddedErrors {
		codes, _ := apierrors.OperationErrors(id)
		for _, code := range added {
			if !slices.Contains(codes, code) {
				t.Errorf("%s lacks %s", id, code)
			}
		}
	}
	// D66: both keys are admin, node-scoped, imply admin.servers.read and are
	// grantable to admin roles and API keys, with EN and DE descriptions.
	frozen, err := parsePermissions(strings.NewReader(contractText(t, spec0013PermissionsFile)))
	if err != nil {
		t.Fatal(err)
	}
	if want := len(frozen) + len(spec0014PermissionKeys) + len(task0491PermissionKeys) + len(task0508PermissionKeys) + len(task0509PermissionKeys) + len(task0510PermissionKeys); len(permissions.All()) != want {
		t.Errorf("%d permissions, want %d", len(permissions.All()), want)
	}
	for _, key := range spec0014PermissionKeys {
		d, ok := permissions.Describe(key)
		if !ok || d.Scope != permissions.AdminScope || !d.NodeScoped || !slices.Equal(d.Implies, []permissions.Permission{permissions.AdminServersRead}) ||
			!slices.Equal(d.GrantableTo, []permissions.GrantTarget{"admin_role", "api_key"}) || strings.TrimSpace(d.DescriptionEN) == "" || strings.TrimSpace(d.DescriptionDE) == "" {
			t.Errorf("%s = %+v", key, d)
		}
		if row, ok := laterImplications[string(key)]; !ok || !row.nodeScoped || !slices.Equal(row.implies, []string{"admin.servers.read"}) {
			t.Errorf("%s is not a SPEC-0014 implication row", key)
		}
	}
	if d, _ := permissions.Describe(permissions.AdminServersFiles); !strings.Contains(d.DescriptionEN, "not over SFTP") || !strings.Contains(d.DescriptionDE, "nicht über SFTP") {
		t.Error("admin.servers.files must say that SFTP is never bypassed (D15, D36)")
	}
	// Review M2: a node older than v1.10 gets no install.read token.
	if codes, _ := apierrors.OperationErrors("createInstallLogToken"); !slices.Contains(codes, "feature_unavailable") ||
		!strings.Contains(lookup(operationNode(t, paths, "createInstallLogToken"), "description").Value, "answers 503 feature_unavailable") {
		t.Error("createInstallLogToken must refuse a v1.9 node with feature_unavailable")
	}
	outdated := lookup(lookup(lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas"), "Server"), "properties"), "node_outdated")
	if d := lookup(outdated, "description").Value; !strings.Contains(d, "copy, search, pull, download sessions, archive download, install log and install stream") ||
		!strings.Contains(d, "v1.10 keeps these features") || !strings.Contains(d, "require v1.11") {
		t.Errorf("node_outdated = %q", d)
	}
	// Review m4: where crash_locked surfaces on schedules.
	step := lookup(lookup(lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas"), "ScheduleRunStep"), "properties"), "error_type")
	if !strings.Contains(lookup(step, "description").Value, "skipped with urn:halvo:problem:crash_locked") {
		t.Error("ScheduleRunStep.error_type lacks the crash_locked skip (D67)")
	}
	// D59, D65: the codes on the frozen operations are documented.
	for id, phrases := range map[string][]string{
		"createServer":       {"exactly one of node_id and deploy", "/deploy", "/allocations", "admin.servers.create (node_scoped)", "most free", "node-ID order", "deploy_rejections", "P-PERM-04"},
		"updateNodeSettings": {"remote_settings_locked_fields", "409 remote_settings_disabled", "changed [tags]"},
		"listNodes":          {"every listed tag (AND)"},
	} {
		d := lookup(operationNode(t, paths, id), "description").Value
		for _, phrase := range phrases {
			if !strings.Contains(d, phrase) {
				t.Errorf("%s description lacks %q", id, phrase)
			}
		}
	}
}

// AC-01, S-02, D34, D47, D60, D61: the daemon delta; install.read is the
// scope of exactly the install log; the download-session reads are cookie
// routes outside the token table; the form-token list is closed.
// AC: SPEC-0014 AC-01
func TestSPEC0014DaemonOperations(t *testing.T) {
	type route struct {
		method, path, scope, form, cookie string
		perms                             []datapath.Perm
		class                             datapath.RouteClass
	}
	want := map[string]route{
		"copyFile":              {"POST", "/api/servers/{server_id}/fs/copies", "files.write", "", "", []datapath.Perm{"files.create"}, datapath.RouteREST},
		"searchFiles":           {"GET", "/api/servers/{server_id}/fs/search", "files.read", "", "", []datapath.Perm{}, datapath.RouteREST},
		"createPull":            {"POST", "/api/servers/{server_id}/fs/pulls", "files.write", "", "", []datapath.Perm{"files.create"}, datapath.RouteREST},
		"createDownloadSession": {"POST", "/api/servers/{server_id}/fs/download-sessions", "files.read", "token", "", []datapath.Perm{"files.read_content"}, datapath.RouteREST},
		"downloadArchive":       {"POST", "/api/servers/{server_id}/fs/download-archive", "files.read", "token", "", []datapath.Perm{"files.read_content"}, datapath.RouteTransfer},
		"getInstallLog":         {"GET", "/api/servers/{server_id}/install/log", "install.read", "", "", []datapath.Perm{}, datapath.RouteTransfer},
		"getDownloadSession":    {"GET", "/api/servers/{server_id}/fs/download-sessions/{session_id}", "files.read", "", "__Secure-halvo_dl", []datapath.Perm{}, datapath.RouteTransfer},
		"headDownloadSession":   {"HEAD", "/api/servers/{server_id}/fs/download-sessions/{session_id}", "files.read", "", "__Secure-halvo_dl", []datapath.Perm{}, datapath.RouteREST},
	}
	got := map[string]datapath.Endpoint{}
	for _, e := range append(datapath.Endpoints(), datapath.SessionEndpoints()...) {
		if _, ok := want[e.OperationID]; ok {
			got[e.OperationID] = e
		}
	}
	for id, w := range want {
		e, ok := got[id]
		if !ok || e.Method != w.method || e.Path != w.path || string(e.Scope) != w.scope || e.CredentialFormField != w.form || e.CredentialCookie != w.cookie ||
			!slices.Equal(e.Perms, w.perms) || e.RouteClass != w.class || !slices.Contains(e.Errors, "not_implemented") {
			t.Errorf("%s = %+v", id, e)
		}
		inTokenTable := slices.Contains(spec0014DaemonOperations, id)
		if _, listed := datapath.Lookup(id); listed != inTokenTable {
			t.Errorf("%s in Endpoints = %v", id, listed)
		}
	}
	if len(datapath.SessionEndpoints()) != len(spec0014SessionOperations)+len(task0511SessionOperations) {
		t.Errorf("SessionEndpoints = %+v", datapath.SessionEndpoints())
	}
	// D61: the session reads answer every refusal with download_session_invalid.
	for _, e := range datapath.SessionEndpoints() {
		for _, code := range sessionRefusedCodes {
			if slices.Contains(e.Errors, apierrors.Code(code)) {
				t.Errorf("%s lists %s (D61: one uniform 404)", e.OperationID, code)
			}
		}
		if !slices.Contains(e.Errors, "download_session_invalid") {
			t.Errorf("%s lacks download_session_invalid", e.OperationID)
		}
	}
	// D60: install.read carries no perms and only the install log uses it.
	if perms, ok := datapath.AllowedPerms("install.read"); !ok || len(perms) != 0 {
		t.Errorf("install.read perms = %v", perms)
	}
	for _, e := range append(datapath.Endpoints(), datapath.SessionEndpoints()...) {
		if (e.Scope == "install.read") != (e.OperationID == "getInstallLog") {
			t.Errorf("%s has scope %s", e.OperationID, e.Scope)
		}
	}
	// The form-token exception is exactly the four download routes.
	var forms []string
	for _, e := range datapath.Endpoints() {
		if e.CredentialFormField != "" {
			forms = append(forms, e.OperationID)
		}
	}
	if !slices.Equal(forms, []string{"createDownloadSession", "downloadArchive", "downloadBackup", "downloadFile"}) {
		t.Errorf("form-token operations = %v", forms)
	}
	// D10, D13, D15, D39, D47, D48: the operation-specific codes.
	for id, codes := range map[string][]apierrors.Code{
		"copyFile":              {"name_exhausted", "file_denied", "file_type_unsupported", "quota_exceeded", "server_busy", "server_restoring"},
		"searchFiles":           {"file_denied", "file_type_unsupported"},
		"createPull":            {"pull_disabled", "pull_limit_reached", "pull_target_forbidden", "pull_too_large", "pull_timeout", "file_denied", "file_exists", "server_busy", "server_restoring"},
		"createDownloadSession": {"file_denied", "forbidden", "token_invalid"},
		"downloadArchive":       {"file_denied", "rate_limited", "token_invalid"},
		"getInstallLog":         {"install_log_missing", "token_invalid"},
	} {
		e, _ := datapath.Lookup(id)
		for _, code := range codes {
			if !slices.Contains(e.Errors, code) {
				t.Errorf("%s lacks %s", id, code)
			}
		}
	}
	// The pull's progress and the pull kind of a file operation.
	// The phrases are compared without the line breaks of the file.
	text := strings.Join(strings.Fields(daemonContractText(t)), " ")
	// Review m2, m3, m7: the session reads hide the server state behind the
	// cookie, the cookie value is a secret, the install log has a validator.
	for _, e := range datapath.SessionEndpoints() {
		if slices.Contains(e.Errors, "server_deleting") {
			t.Errorf("%s lists server_deleting (D61)", e.OperationID)
		}
	}
	if !slices.Contains(sessionRefusedCodes, "server_deleting") {
		t.Error("sessionRefusedCodes lacks server_deleting")
	}
	installLog := lookup(lookup(lookup(loadPanel(t, daemonOpenAPI), "paths"), "/api/servers/{server_id}/install/log"), "get")
	if params := lookup(installLog, "parameters"); params == nil || !slices.ContainsFunc(params.Content, func(n *yaml.Node) bool {
		r := lookup(n, "$ref")
		return r != nil && r.Value == "#/components/parameters/IfRange"
	}) {
		t.Error("getInstallLog lacks If-Range (review m7)")
	}
	for _, status := range []string{"200", "206"} {
		if lookup(lookup(lookup(lookup(installLog, "responses"), status), "headers"), "ETag") == nil {
			t.Errorf("getInstallLog %s lacks ETag", status)
		}
	}
	for _, phrase := range []string{"enum: [compress, extract, pull]", "__Secure-halvo_dl", "SameSite=Lax",
		"opaque random secret of at least 128 bits, distinct from and not derivable from session_id", "compares it in constant time and never logs it",
		"The cookie is verified before any server state is read", "so a resumed read never splices two logs", "HALVO-SKIPPED.txt", "HALVO-TRUNCATED.txt", "NodeSettings.pull_disabled", "never its query or user info", "--search-skip", "at most 50 tries"} {
		if !strings.Contains(text, phrase) {
			t.Errorf("daemon.yaml lacks %q", phrase)
		}
	}
}

// D13, D22, D37, D55–D59, D63: the NodeLink v1.10 numbers and messages; no
// new Command; 24 of ConnectRequest stays free.
func TestSPEC0014NodeLinkNumbers(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	message := func(name string) protoreflect.MessageDescriptor {
		t.Helper()
		m := file.Messages().ByName(protoreflect.Name(name))
		if m == nil {
			t.Fatalf("missing %s", name)
		}
		return m
	}
	for _, c := range []struct {
		message string
		number  protoreflect.FieldNumber
		name    protoreflect.Name
		kind    protoreflect.Kind
		list    bool
		oneof   bool
	}{
		{"ServerSpec", 27, "crash_policy", protoreflect.MessageKind, false, false},
		{"ServerSpec", 28, "io_weight", protoreflect.Uint32Kind, false, false},
		{"ServerSpec", 29, "file_denylist", protoreflect.StringKind, true, false},
		{"ConnectRequest", 25, "server_runtime", protoreflect.MessageKind, false, true},
		{"ConnectRequest", 26, "node_runtime", protoreflect.MessageKind, false, true},
		{"NodeResources", 8, "cpu_usage_permille", protoreflect.Uint32Kind, false, false},
		{"NodeResources", 9, "memory_total_bytes", protoreflect.Uint64Kind, false, false},
		{"ServerResources", 17, "network_rx_bytes", protoreflect.Uint64Kind, false, false},
		{"ServerResources", 18, "network_tx_bytes", protoreflect.Uint64Kind, false, false},
		{"NodeSettings", 15, "pull_disabled", protoreflect.BoolKind, false, false},
	} {
		f := message(c.message).Fields().ByNumber(c.number)
		if f == nil || f.Name() != c.name || f.Kind() != c.kind || f.IsList() != c.list || (f.ContainingOneof() != nil) != c.oneof {
			t.Errorf("%s.%d = %v", c.message, c.number, f)
		}
	}
	if message("ConnectRequest").Fields().ByNumber(24) != nil || message("ConnectRequest").Fields().ByName("node_stats") != nil {
		t.Error("D57: no ConnectRequest.node_stats; 24 stays free")
	}
	for name, want := range map[string]protoreflect.FieldNumber{"ServerSpec": 29, "ConnectRequest": 26, "NodeResources": 9, "ServerResources": 18, "NodeSettings": 15 + spec0012D58SettingsFieldCount, "Command": task0415CommandHighest, "CommandResult": 18, "HelloRequest": 14 + spec0012D58HelloFieldCount, "StartOutcome": 7} {
		m := message(name)
		top := protoreflect.FieldNumber(0)
		for i := range m.Fields().Len() {
			top = max(top, m.Fields().Get(i).Number())
		}
		// SPEC-0015 D35 (TASK-0350): a lower bound. Later fields are their
		// specs' to check; a removed or renumbered field fails buf breaking.
		if top < want {
			t.Errorf("%s highest field %d, want at least %d", name, top, want)
		}
	}
	for name, want := range map[string][]string{
		"CrashPolicy":         {"enabled", "clean_exit_is_crash", "lock_seconds", "excerpt_lines"}, // TASK-0513 adds the last two
		"ServerRuntimeReport": {"server_id", "crash_locked", "last_crash_at", "last_exit_code", "last_oom", "restart_decision", "console_detached", "io_weight_state", "pending_start", "skipped_mounts"},
		"OrphanContainer":     {"container_id", "name", "server_id"},
		"NodeRuntimeReport":   append(append([]string{"orphans", "remote_settings_disabled", "io_weight_supported", "locked_fields"}, spec0012D54RuntimeReportFields...), slices.Concat([]string{"unsupported_node_settings"}, task0512RuntimeReportFields, task0513RuntimeReportFields)...),
	} {
		if got := fieldNames(message(name)); !slices.Equal(got, want) {
			t.Errorf("%s fields %v, want %v", name, got, want)
		}
	}
	for enum, want := range map[string][]protoreflect.Name{
		"ConfigParser":    {"CONFIG_PARSER_UNSPECIFIED", "CONFIG_PARSER_PROPERTIES", "CONFIG_PARSER_FILE", "CONFIG_PARSER_JSON", "CONFIG_PARSER_YAML", "CONFIG_PARSER_INI", "CONFIG_PARSER_XML", "CONFIG_PARSER_TOML"},
		"RestartDecision": {"RESTART_DECISION_UNSPECIFIED", "RESTART_DECISION_RESTARTED", "RESTART_DECISION_CRASH_LOCKED", "RESTART_DECISION_POLICY_DISABLED", "RESTART_DECISION_NOT_A_CRASH"},
		"IoWeightState":   {"IO_WEIGHT_STATE_UNSPECIFIED", "IO_WEIGHT_STATE_APPLIED", "IO_WEIGHT_STATE_UNSUPPORTED", "IO_WEIGHT_STATE_PENDING"},
	} {
		values := file.Enums().ByName(protoreflect.Name(enum)).Values()
		var got []protoreflect.Name
		for i := range values.Len() {
			if values.Get(i).Number() != protoreflect.EnumNumber(i) {
				t.Errorf("%s value %d is not dense", enum, i)
			}
			got = append(got, values.Get(i).Name())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v", enum, got)
		}
	}
	// The panel's crash decisions and the egg parsers mirror the proto.
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	if got := names(lookup(lookup(lookup(lookup(schemas, "ServerCrash"), "properties"), "decision"), "enum")); !slices.Equal(got, []string{"restarted", "crash_locked", "policy_disabled"}) {
		t.Errorf("ServerCrash.decision = %v", got)
	}
	if got := names(lookup(lookup(lookup(lookup(schemas, "EggConfigFile"), "properties"), "parser"), "enum")); !slices.Equal(got, []string{"properties", "file", "json", "yaml", "ini", "xml", "toml"}) {
		t.Errorf("EggConfigFile.parser = %v", got)
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, requirement := range []string{
		"SPEC-0014 D55 ships v1.10",
		"sends a v1.9 node no v1.10-only\n// field or enum value (SPEC-0014 D56)",
		"skips that file with config_patch_failed",
		"≤ 256\n  // gitignore-syntax patterns",
		"each 1–512 bytes",
		"Only a File\n  // API request whose verified data-path token carries dlb: true bypasses\n  // it, never SFTP",
		"for a transfer's start_on_completion (SPEC-0011)",
		"skips with error_type crash_locked (SPEC-0014 D67)",
		// Review M1: the report's crash fields describe the last crash only.
		"Fields 3–6 all describe the last\n// crash",
		"an exit that is not a crash (D38,\n// or a clean exit without clean_exit_is_crash) leaves them unchanged",
		"POLICY_DISABLED, never NOT_A_CRASH",
		"Never reported in ServerRuntimeReport",
		// Review m1: pull_disabled is always applied, never locked.
		"sftp_read_only or pull_disabled\n  // (always applied",
		"protected_tuples, sftp_read_only and pull_disabled are always applied",
		"orphans = 1; // ≤ 100",
		"node:maintenance.* events carry no server_id",
		"never sent to a\n  // v1.9 node (D56). The daemon refuses createPull with 409 pull_disabled",
	} {
		if !strings.Contains(text, requirement) {
			t.Errorf("proto comment lacks %q", requirement)
		}
	}
	// TASK-0509 reserves v1.12 for the next settings fields and TASK-0510
	// v1.13 for the egg runtime fields.
	if strings.Contains(text, "v1.14") {
		t.Error("proto names an unassigned NodeLink v1.14")
	}
	// D59: the panel's locked-field enum is exactly the operator-tunable
	// NodeSettings fields.
	locked := names(lookup(schemas, "RemoteSettingsLockedField").Content[len(lookup(schemas, "RemoteSettingsLockedField").Content)-1])
	for _, f := range locked {
		if message("NodeSettings").Fields().ByName(protoreflect.Name(f)) == nil || slices.Contains([]string{"container_access", "protected_tuples", "sftp_read_only", "pull_disabled", "settings_revision"}, f) {
			t.Errorf("locked field %s", f)
		}
	}
	if len(locked) != 8+len(task0511LockedFields)+len(task0512LockedFields) {
		t.Errorf("locked fields = %v", locked)
	}
}

// S-07 and the negative case of TASK-0128: the schema bounds of the delta.
func TestSPEC0014Schemas(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	frozen := componentSchemas(t, spec0013OpenAPIFile)
	for name, added := range spec0014AddedProperties {
		for _, p := range added {
			if lookup(lookup(lookup(schemas, name), "properties"), p) == nil || lookup(lookup(lookup(frozen, name), "properties"), p) != nil {
				t.Errorf("%s.%s is not a SPEC-0014 addition", name, p)
			}
			if slices.Contains(names(lookup(lookup(schemas, name), "required")), p) {
				t.Errorf("%s.%s must stay optional", name, p)
			}
		}
	}
	// D65: node_id is no longer required, the sanctioned relaxation.
	if got := names(lookup(lookup(schemas, "ServerCreateRequest"), "required")); !slices.Equal(got, []string{"name", "egg", "limits"}) || requiredRelaxations["ServerCreateRequest"] != "node_id" {
		t.Errorf("ServerCreateRequest.required = %v", got)
	}
	bound := func(schema, property, key, want string) {
		t.Helper()
		n := lookup(schemas, schema)
		if property != "" {
			n = lookup(lookup(n, "properties"), property)
		}
		if got := lookup(n, key); got == nil || got.Value != want {
			t.Errorf("%s.%s.%s != %s", schema, property, key, want)
		}
	}
	bound("NodeTag", "", "maxLength", "32")
	bound("NodeTag", "", "pattern", "^[a-z0-9-]{1,32}$")
	if got := lookup(lookup(lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "parameters"), "NodeTagFilter"), "schema"), "maxLength"); got == nil || got.Value != "527" {
		t.Error("NodeTagFilter maxLength 16 × 32 + 15 = 527 (review n1)")
	}
	bound("Node", "tags", "maxItems", "16")
	bound("NodeSettingsUpdate", "tags", "maxItems", "16")
	bound("ServerDeploy", "tags", "maxItems", "8")
	bound("ServerDeploy", "tags", "minItems", "1")
	bound("Node", "orphan_containers", "maxItems", "100")
	bound("OrphanContainer", "container_id", "maxLength", "64")
	bound("OrphanContainer", "name", "maxLength", "128")
	bound("OrphanContainer", "server_id", "maxLength", "30")
	bound("NodeStats", "samples", "maxItems", "360")
	bound("AdminServer", "io_weight", "minimum", "10")
	bound("AdminServer", "io_weight", "maximum", "1000")
	bound("ServerResourcesUpdate", "io_weight", "minimum", "10")
	bound("ServerResourcesUpdate", "io_weight", "maximum", "1000")
	bound("Problem", "deploy_rejections", "maxItems", "100")
	if got := names(lookup(lookup(lookup(lookup(schemas, "Server"), "properties"), "restart_required_fields"), "items").Content[3]); !slices.Contains(got, "io_weight") {
		t.Errorf("restart_required_fields = %v (D49)", got)
	}
	if got := names(lookup(lookup(schemas, "EggImportWarning"), "enum")); !slices.Equal(got, []string{"parser_reimport"}) {
		t.Errorf("EggImportWarning = %v", got)
	}
	tags := regexp.MustCompile(lookup(lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "parameters"), "NodeTagFilter"), "schema").Content[len(lookup(lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "parameters"), "NodeTagFilter"), "schema").Content)-1].Value)
	for value, ok := range map[string]bool{"eu": true, "eu,ssd": true, "a-b,c1": true, "EU": false, "eu,": false, ",eu": false, "eu ssd": false, strings.Repeat("a", 33): false,
		strings.TrimSuffix(strings.Repeat("t,", 16), ","): true, strings.TrimSuffix(strings.Repeat("t,", 17), ","): false} {
		if tags.MatchString(value) != ok {
			t.Errorf("tags %q = %v", value, !ok)
		}
	}
	// D11, D13, D47: the daemon bounds.
	daemon := componentSchemas(t, daemonOpenAPI)
	dparams := lookup(lookup(loadPanel(t, daemonOpenAPI), "components"), "parameters")
	query := lookup(lookup(dparams, "SearchQuery"), "schema")
	if lookup(query, "minLength").Value != "3" || lookup(query, "maxLength").Value != "100" {
		t.Error("search query 3–100 (D11)")
	}
	for schema, c := range map[string]struct{ property, key, want string }{
		"DownloadArchiveForm": {"paths", "maxItems", "100"},
		"SearchResult":        {"entries", "maxItems", "500"},
		"PullRequest":         {"url", "maxLength", "2048"},
	} {
		if got := lookup(lookup(lookup(lookup(daemon, schema), "properties"), c.property), c.key); got == nil || got.Value != c.want {
			t.Errorf("%s.%s.%s != %s", schema, c.property, c.key, c.want)
		}
	}
	url := regexp.MustCompile(lookup(lookup(lookup(lookup(daemon, "PullRequest"), "properties"), "url"), "pattern").Value)
	for value, ok := range map[string]bool{"https://example.com/a.jar": true, "http://example.com/": true, "ftp://example.com/a": false, "file:///etc/passwd": false, "https://a b/": false, "https://a/\n": false} {
		if url.MatchString(value) != ok {
			t.Errorf("pull url %q = %v", value, !ok)
		}
	}
	if lookup(lookup(daemon, "DownloadSessionID"), "pattern").Value != "^dls_[0-9a-z]{26}$" {
		t.Error("DownloadSessionID pattern")
	}
	// D13: the instance switch; no other catalog key.
	d, ok := settings.Describe("files.pull_enabled")
	if !ok || d.Type != "bool" || d.Default != true || d.Secret {
		t.Errorf("files.pull_enabled = %+v", d)
	}
	frozenSettings, err := parseSettings(strings.NewReader(contractText(t, spec0013Baseline+"/settings.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.All()) != len(frozenSettings)+spec0014SettingCount+spec0012D56SettingCount+task0509SettingCount+task0512SettingCount+task0514SettingCount+task0614SettingCount-len(removedSettings) {
		t.Errorf("%d settings, want %d + %d + %d", len(settings.All()), len(frozenSettings), spec0014SettingCount, spec0012D56SettingCount)
	}
}

// D57, D2, D13, D60: the WebSocket additions decode strictly and carry no
// URL or line text beyond their fields.
func TestSPEC0014WebSocket(t *testing.T) {
	for _, wire := range []string{
		`{"type":"stats","sampled_at":"2026-11-26T12:00:00Z","cpu_usage_permille":1500,"memory_current_bytes":1,"memory_max_bytes":2,"network_rx_bytes":3,"network_tx_bytes":4,"disk_used_bytes":5,"disk_state":"ok"}`,
		`{"type":"console_state","state":"detached"}`,
		`{"type":"pull_progress","operation_id":"fop_01jd0000000000000000000000","state":"running","received_bytes":10,"total_bytes":-1,"error_type":""}`,
		`{"type":"pull_progress","operation_id":"fop_01jd0000000000000000000000","state":"failed","received_bytes":10,"total_bytes":20,"error_type":"pull_too_large"}`,
		`{"type":"install_state","state":"running"}`,
		`{"type":"install_output","lines":["Installing…"]}`,
	} {
		decoded, err := ws.DecodeServerMessage([]byte(wire))
		if err != nil {
			t.Fatalf("decode %s: %v", wire, err)
		}
		again, err := ws.EncodeServerMessage(decoded)
		if err != nil || string(again) != wire {
			t.Fatalf("encode = %s, %v", again, err)
		}
	}
	for _, wire := range []string{
		`{"type":"pull_progress","operation_id":"fop_01jd0000000000000000000000","state":"running","received_bytes":10,"total_bytes":-1,"error_type":"","url":"https://x/?token=1"}`,
		`{"type":"pull_progress","operation_id":"fop_01jd0000000000000000000000","state":"running","received_bytes":10,"total_bytes":-2,"error_type":""}`,
		`{"type":"console_state","state":"gone"}`,
		`{"type":"stats","sampled_at":"now","cpu_usage_permille":1,"memory_current_bytes":1,"memory_max_bytes":2,"network_rx_bytes":3,"network_tx_bytes":4,"disk_used_bytes":5,"disk_state":"ok"}`,
		`{"type":"install_state","state":"running","line":"x"}`,
	} {
		if _, err := ws.DecodeServerMessage([]byte(wire)); err == nil {
			t.Errorf("accepted %s", wire)
		}
	}
	for _, wire := range []string{`{"type":"stats"}`, `{"type":"install_output","lines":["x"]}`} {
		if _, err := ws.DecodeClientMessage([]byte(wire)); err == nil {
			t.Errorf("a client may send %s", wire)
		}
	}
	readme := contractText(t, "contracts/ws/README.md")
	for _, phrase := range []string{"/api/servers/{server_id}/install/stream", "exactly `install.read`", "InstallLogToken.socket_url", "never appears in a URL"} {
		if !strings.Contains(readme, phrase) {
			t.Errorf("contracts/ws/README.md lacks %q", phrase)
		}
	}
}

// D63, D64: the closed write set and the events; server:crashed gains only
// restart_decision (optional: a v1.9 node never sends it, D56).
func TestSPEC0014ActivityDelta(t *testing.T) {
	baseline, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0013Baseline+"/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	current, err := parseActivityCatalog(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	// SPEC-0015 D35 (TASK-0350): later events are not subtracted and the
	// catalog size is not pinned; the frozen events and this spec's own events
	// are checked by name, so a later contract change does not re-pin this test.
	now := map[string]activityEntry{}
	for _, e := range current.Events {
		now[e.Name] = e
	}
	for _, e := range baseline.Events {
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(withGermanDescription(withoutLaterEventChanges(now[e.Name]), e))
		if string(a) != string(b) {
			t.Errorf("frozen event %s changed beyond D63", e.Name)
		}
	}
	if len(spec0014EventNames) != spec0014EventCount {
		t.Fatalf("%d SPEC-0014 events, want %d", len(spec0014EventNames), spec0014EventCount)
	}
	crash, _ := activity.Describe(activity.ServerCrashed)
	rd := crash.Properties["restart_decision"]
	if len(crash.Properties) != 4 || rd.Type != "string" || rd.MaxLen != 32 || !rd.Optional || !slices.Equal(rd.Values, []string{"restarted", "crash_locked", "policy_disabled"}) {
		t.Errorf("server:crashed = %+v", crash.Properties)
	}
	if _, oom := crash.Properties["oom"]; oom {
		t.Error("D63: no oom property; exit_reason oom_killed carries it")
	}
	if err := activity.ValidateProperties(activity.ServerCrashed, map[string]any{"exit_code": int64(1), "exit_reason": "exited", "buffered_line_count": int64(0)}); err != nil {
		t.Errorf("a v1.9 crash event without restart_decision is refused: %v", err)
	}
	if err := activity.ValidateProperties(activity.ServerCrashed, map[string]any{"exit_code": int64(1), "exit_reason": "exited", "buffered_line_count": int64(0), "restart_decision": "maybe"}); err == nil {
		t.Error("an unknown restart_decision is accepted")
	}
	for name, want := range map[string]struct {
		scope, emitter string
		node           bool
		subjects       []string
		properties     map[string]activityProperty
	}{
		"server:file.copy": {"server", "daemon", true, []string{"server", "user"}, map[string]activityProperty{
			"source": {Type: "string", MaxLen: 512}, "target": {Type: "string", MaxLen: 512}}},
		"server:file.pull": {"server", "daemon", true, []string{"server", "user"}, map[string]activityProperty{
			"host": {Type: "string", MaxLen: 253}, "path": {Type: "string", MaxLen: 512}, "directory": {Type: "string", MaxLen: 512}}},
		"admin:maintenance.cleanup": {"admin", "panel/cli", false, []string{}, map[string]activityProperty{
			"jobs": {Type: "string_list", MaxLen: 64, MaxItems: 20}, "deleted_rows": {Type: "int"}}},
		"node:maintenance.cleanup": {"admin", "daemon", true, []string{"node"}, map[string]activityProperty{
			"install_containers": {Type: "int"}, "temp_files": {Type: "int"}, "journals": {Type: "int"}}},
		"node:maintenance.image-prune": {"admin", "daemon", true, []string{"node"}, map[string]activityProperty{
			"images_removed": {Type: "int"}, "bytes_reclaimed": {Type: "int"}, "dry_run": {Type: "bool"}}},
	} {
		e, ok := now[name]
		if !ok || e.Scope != want.scope || e.EmittedBy != want.emitter || e.NodeAllowed != want.node || !slices.Equal(e.Subjects, want.subjects) || !reflect.DeepEqual(e.Properties, want.properties) ||
			strings.TrimSpace(e.DescriptionEN) == "" || strings.TrimSpace(e.DescriptionDE) == "" {
			t.Errorf("%s = %+v", name, e)
		}
	}
	// D64: not_recorded gains exactly the token issuance and the exchange.
	wantNotRecorded := append(slices.Clone(baseline.NotRecorded), spec0014NotRecorded...)
	wantNotRecorded = append(wantNotRecorded, task0450NotRecorded...) // SPEC-0015 D40 (TASK-0450)
	wantNotRecorded = append(wantNotRecorded, task0508NotRecorded...)
	wantNotRecorded = append(wantNotRecorded, "cancelBackupDownload")     // TASK-0511
	wantNotRecorded = append(wantNotRecorded, "startNodeDockerDiskUsage") // TASK-0512
	wantNotRecorded = append(wantNotRecorded, "checkNodeAddress")         // TASK-0704
	slices.Sort(wantNotRecorded)
	if !slices.Equal(current.NotRecorded, wantNotRecorded) {
		t.Errorf("not_recorded %v, want the frozen list plus %v", current.NotRecorded, spec0014NotRecorded)
	}
}

// The SPEC-0013 baseline is the frozen TASK-0120 contract tree (51bd0e9).
func TestSPEC0013BaselineHashes(t *testing.T) {
	var hashes map[string]string
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0013-baseline-hashes.json")), &hashes); err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 8 || !slices.Equal(slices.Sorted(maps.Keys(hashes)), []string{"access.yaml", "activity.yaml", "errors.yaml", "halvo/daemon/v1/node_link.proto", "openapi/daemon.yaml", "openapi/panel.yaml", "permissions.yaml", "settings.yaml"}) {
		t.Fatalf("%d pinned baseline files, want 8", len(hashes))
	}
	for file, want := range hashes {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0013Baseline+"/"+file)))); got != want {
			t.Errorf("%s hash %s, want %s", file, got, want)
		}
	}
	if withoutTask0514AccessClass(t, contractText(t, accessSource)) != contractText(t, spec0013Baseline+"/access.yaml") {
		t.Error("contracts/access.yaml changed; SPEC-0014 uses the existing classes")
	}
}

// D55: the contract is additive to the frozen SPEC-0013 tree, and dropping
// or changing a frozen operation is refused.
func TestAttackSPEC0014FrozenBaseline(t *testing.T) {
	base, err := loadBaseline(baselineInputs{
		openAPI:     strings.NewReader(contractText(t, spec0013OpenAPIFile)),
		errors:      strings.NewReader(contractText(t, spec0013ErrorsFile)),
		permissions: strings.NewReader(contractText(t, spec0013PermissionsFile)),
	})
	if err != nil {
		t.Fatal(err)
	}
	load := func(openAPI string) *contractState {
		t.Helper()
		state, err := loadBaseline(baselineInputs{
			openAPI:     strings.NewReader(openAPI),
			errors:      strings.NewReader(contractText(t, "contracts/errors.yaml")),
			permissions: strings.NewReader(contractText(t, "contracts/permissions.yaml")),
		})
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	text := contractText(t, "contracts/openapi/panel.yaml")
	if err := checkAdditive(base, load(text)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"frozen SPEC-0013 operation dropped", strings.Replace(text, "operationId: listBanners", "operationId: listBannersRenamed", 1), "listBanners"},
		{"frozen code dropped", inOperation(t, text, "updateNodeSettings", "allocation_conflict, ", ""), "no longer lists the error code allocation_conflict"},
		{"egg parser removed", replaceOnce(t, text, "enum: [properties, file, json, yaml, ini, xml, toml]", "enum: [properties, file, json, ini, xml, toml]"), "enum value yaml was removed"},
		{"another create field relaxed", replaceOnce(t, text, "      required: [name, egg, limits]\n", "      required: [name, egg]\n"), "required entry limits was removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkAdditive(base, load(tc.text)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	daemonBase, err := loadDaemonContract(strings.NewReader(contractText(t, spec0013Baseline+"/openapi/daemon.yaml")), base.errors, keySet(base.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		t.Fatal(err)
	}
	current, err := validateDaemonText(t, daemonContractText(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkDaemonAdditive(daemonBase, current); err != nil {
		t.Fatal(err)
	}
}

// S-02, D34, D60, D61: the daemon validator refuses the misuse of the new
// credential forms and of scope install.read.
func TestAttackSPEC0014DatapathRules(t *testing.T) {
	base := daemonContractText(t)
	in := func(id, old, new string) string { return inOperation(t, base, id, old, new) }
	for _, c := range []struct{ name, text, want string }{
		{"install.read on another route", in("listEntries", "x-halvo-scope: files.read\n", "x-halvo-scope: install.read\n"), "scope install.read is exactly"},
		{"install log with files.read", in("getInstallLog", "x-halvo-scope: install.read\n", "x-halvo-scope: files.read\n"), "scope install.read is exactly"},
		{"cookie on another route", in("listEntries", "        - dataPathToken: []\n", "        - downloadSession: []\n"), "allowed only for getDownloadSession and headDownloadSession"},
		{"session read with a token", in("getDownloadSession", "        - downloadSession: []\n", "        - dataPathToken: []\n"), "must be authorized by the __Secure-halvo_dl cookie"},
		{"session read lists token_invalid", in("getDownloadSession", "x-halvo-errors: [bad_request, ", "x-halvo-errors: [token_invalid, bad_request, "), "never token_invalid"},
		{"session read with perms", in("headDownloadSession", "x-halvo-data-perms: []\n", "x-halvo-data-perms: [files.read_content]\n"), "declares no data-path permissions"},
		{"exchange with a bearer token", in("createDownloadSession", "      security: []\n", "      security:\n        - dataPathToken: []\n"), "only allowed with security: []"},
		{"form token on an unlisted route", in("copyFile", "      security:\n        - dataPathToken: []\n", "      security: []\n      x-halvo-token-in-body: token\n"), "x-halvo-token-in-body"},
		{"archive download in files.write", in("downloadArchive", "x-halvo-scope: files.read\n", "x-halvo-scope: files.write\n"), "allowed only for downloadFile, downloadBackup, createDownloadSession, downloadArchive"},
		{"session cookie scheme renamed", replaceOnce(t, base, "      name: __Secure-halvo_dl\n", "      name: halvo_dl\n"), "must be the __Secure-halvo_dl cookie"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := validateDaemonText(t, c.text); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// D64, D63: the activity grammar of the node prefix and of optional strings.
func TestAttackSPEC0014ActivityGrammar(t *testing.T) {
	base := contractText(t, "contracts/activity.yaml")
	nodeEvent := `"name": "node:maintenance.cleanup",
      "scope": "admin",
      "subjects": [
        "node"
      ],`
	for _, tc := range []struct{ name, old, new, want string }{
		{"node event with a server subject", nodeEvent, strings.Replace(nodeEvent, `"node"
      ],`, `"node",
        "server"
      ],`, 1), "exactly the subject node"},
		{"node event from the panel", `"description_de": "Knotenwartung: Bereinigen.",
      "node_allowed": true,
      "emitted_by": "daemon"`, `"description_de": "Knotenwartung: Bereinigen.",
      "node_allowed": false,
      "emitted_by": "panel/cli"`, "exactly the subject node"},
		{"node event in another scope", nodeEvent, strings.Replace(nodeEvent, `"scope": "admin"`, `"scope": "server"`, 1), "invalid event metadata"},
		{"optional free string", `"source": {
          "type": "string",
          "max_len": 512
        },`, `"source": {
          "type": "string",
          "max_len": 512,
          "optional": true
        },`, "only id and enumerated string properties can be optional"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseActivityCatalog(strings.NewReader(replaceOnce(t, base, tc.old, tc.new))); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
