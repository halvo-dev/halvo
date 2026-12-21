package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/halvo/halvo/gen/egg"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
)

var task0510PermissionKeys = []permissions.Permission{"server.settings.change_icon"}

var task0510ErrorStatuses = map[apierrors.Code]int{"icon_invalid": 422, "icon_fetch_failed": 502}

var task0510Operations = []spec0011Operation{
	{ID: "applyEggUpdates", Method: "POST", Path: "/api/application/egg-updates", Authenticated: true, Permission: "admin.eggs.manage"},
	{ID: "deleteEggIcon", Method: "DELETE", Path: "/api/application/eggs/{egg_id}/icon", Authenticated: true, Permission: "admin.eggs.manage"},
	{ID: "deleteServerIcon", Method: "DELETE", Path: "/api/client/servers/{server_id}/icon", Authenticated: true, Permission: "server.settings.change_icon"},
	{ID: "duplicateEgg", Method: "POST", Path: "/api/application/eggs/{egg_id}/duplicate", Authenticated: true, Permission: "admin.eggs.manage"},
	{ID: "exportEgg", Method: "GET", Path: "/api/application/eggs/{egg_id}/export", Authenticated: true, Permission: "admin.eggs.read"},
	{ID: "fetchEggIcon", Method: "POST", Path: "/api/application/eggs/{egg_id}/icon/fetch", Authenticated: true, Permission: "admin.eggs.manage"},
	{ID: "fetchServerIcon", Method: "POST", Path: "/api/client/servers/{server_id}/icon/fetch", Authenticated: true, Permission: "server.settings.change_icon"},
	{ID: "getEggExportReport", Method: "GET", Path: "/api/application/eggs/{egg_id}/export/report", Authenticated: true, Permission: "admin.eggs.read"},
	{ID: "getEggIcon", Method: "GET", Path: "/api/application/eggs/{egg_id}/icon", Authenticated: true, Permission: "admin.eggs.read"},
	{ID: "getServerIcon", Method: "GET", Path: "/api/client/servers/{server_id}/icon", Authenticated: true, Permission: "server.details.read"},
	{ID: "uploadEggIcon", Method: "PUT", Path: "/api/application/eggs/{egg_id}/icon", Authenticated: true, Permission: "admin.eggs.manage"},
	{ID: "uploadServerIcon", Method: "PUT", Path: "/api/client/servers/{server_id}/icon", Authenticated: true, Permission: "server.settings.change_icon"},
}

// Task: TASK-0510 AC-02 AC-03 AC-04
func TestTASK0510Operations(t *testing.T) {
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	for _, entry := range task0510Operations {
		t.Run(entry.ID, func(t *testing.T) {
			op := lookup(lookup(paths, entry.Path), strings.ToLower(entry.Method))
			requireTask0509Value(t, op, "operationId", entry.ID)
			requireTask0509Value(t, op, "x-halvo-permission", string(entry.Permission))
			requireTask0509Value(t, op, "x-halvo-transfer", "allowed")
			access := "application"
			if strings.HasPrefix(entry.Path, "/api/client/") {
				access = "client"
				if entry.Method != "GET" {
					// Icons are panel data: a node in maintenance never blocks them.
					requireTask0509Value(t, op, "x-halvo-node-maintenance", "allowed")
				}
			}
			requireTask0509Value(t, op, "x-halvo-access", access)
			security := lookup(op, "security")
			if security == nil || len(security.Content) != 2 || lookup(security.Content[0], "session") == nil || lookup(security.Content[1], "apiKeyBearer") == nil {
				t.Fatal("session and API key authentication are required")
			}
			codes, _ := apierrors.OperationErrors(entry.ID)
			want := []apierrors.Code{apierrors.NotImplemented, apierrors.Unauthorized}
			if strings.Contains(entry.Path, "{") {
				want = append(want, apierrors.NotFound)
			}
			if entry.Method != "GET" {
				want = append(want, apierrors.CrossOriginRejected, apierrors.Forbidden, apierrors.ValidationFailed)
			}
			if strings.Contains(entry.ID, "Icon") && (strings.HasPrefix(entry.ID, "upload") || strings.HasPrefix(entry.ID, "fetch")) {
				want = append(want, "icon_invalid")
			}
			if strings.HasPrefix(entry.ID, "fetch") {
				want = append(want, "icon_fetch_failed")
			}
			if access == "client" {
				want = append(want, apierrors.ServerSuspended)
			}
			for _, code := range want {
				if !slices.Contains(codes, code) {
					t.Errorf("x-halvo-errors lacks %s: %v", code, codes)
				}
			}
		})
	}
	for _, key := range task0510PermissionKeys {
		d, ok := permissions.Describe(key)
		if !ok || d.DescriptionEN == "" || !strings.Contains(d.DescriptionDE, "Sie") || d.Scope != permissions.ServerScope ||
			!slices.Equal(d.GrantableTo, []permissions.GrantTarget{"admin_role", "api_key", "subuser"}) {
			t.Errorf("permission %s: %+v", key, d)
		}
	}
	for code, status := range task0510ErrorStatuses {
		if d, ok := apierrors.Describe(code); !ok || d.Status != status {
			t.Errorf("error %s: %+v", code, d)
		}
	}
	// The icon reads serve an image, never JSON, and forbid every script.
	for _, path := range []string{"/api/application/eggs/{egg_id}/icon", "/api/client/servers/{server_id}/icon"} {
		ok := lookup(lookup(lookup(lookup(paths, path), "get"), "responses"), "200")
		if lookup(lookup(ok, "content"), "image/png") == nil || len(lookup(ok, "content").Content) != 2 {
			t.Errorf("%s answers more than image/png", path)
		}
		requireTask0509Value(t, lookup(lookup(ok, "headers"), "Content-Security-Policy"), "$ref", "#/components/headers/BrandingContentSecurityPolicy")
	}
}

// Task: TASK-0510 AC-01 AC-04
func TestTASK0510EggShapes(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	prop := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	for _, row := range []struct{ schema, field, key, value string }{
		{"EggDefinition", "startup_mode", "$ref", componentPrefix + "EggStartupMode"},
		{"EggDefinition", "features", "maxItems", "6"},
		{"EggInstall", "rootfs", "$ref", componentPrefix + "EggInstallRootfs"},
		{"EggConfigEdit", "when_current_matches", "minLength", "1"},
		{"EggConfigEdit", "when_current_matches", "maxLength", "1024"},
		{"EggConfigEdit", "when_current_equals", "maxLength", "4096"},
		{"EggConfigFile", "path_template", "type", "boolean"},
		{"EggConfigFile", "path", "maxLength", "255"},
		{"EggRecord", "update_available", "type", "boolean"},
		{"EggRecord", "update_checked_at", "format", "date-time"},
		{"EggRecord", "icon_updated_at", "format", "date-time"},
		{"EggSummary", "update_available", "type", "boolean"},
		{"EggSummary", "icon_updated_at", "format", "date-time"},
		{"EggSummary", "startup_mode", "$ref", componentPrefix + "EggStartupMode"},
		{"Server", "icon_updated_at", "format", "date-time"},
		{"EggDuplicateRequest", "name", "minLength", "1"},
		{"EggDuplicateRequest", "name", "maxLength", "64"},
		{"EggBulkUpdateRequest", "egg_ids", "minItems", "1"},
		{"EggBulkUpdateRequest", "egg_ids", "maxItems", "50"},
		{"EggBulkUpdateRequest", "egg_ids", "uniqueItems", "true"},
		{"EggBulkUpdateResult", "results", "maxItems", "50"},
		{"EggExportReport", "lossy", "maxItems", "256"},
		{"EggExportReport", "hidden_defaults", "maxItems", "64"},
		{"EggExportFile", "icon", "maxLength", "1048576"},
		{"IconURLRequest", "url", "pattern", "^https://[!-~]+$"},
		{"IconURLRequest", "url", "maxLength", "2048"},
		{"IconInfo", "width", "maximum", "512"},
		{"IconInfo", "height", "maximum", "512"},
		{"IconInfo", "size_bytes", "maximum", "1048576"},
	} {
		t.Run(row.schema+"."+row.field+"."+row.key, func(t *testing.T) {
			requireTask0509Value(t, prop(row.schema, row.field), row.key, row.value)
		})
	}
	for name, want := range map[string][]string{
		"EggStartupMode":       {"argv", "shell"},
		"EggInstallRootfs":     {"read_only", "writable"},
		"EggStopSignal":        {"SIGTERM", "SIGINT", "SIGABRT", "SIGKILL"},
		"EggFeature":           {"eula", "java_version", "gsl_token", "pid_limit", "steam_disk_space", "hytale_oauth"},
		"EggExportFormat":      {"halvo", "ptdl_v2", "plcn_v3"},
		"EggExportEncoding":    {"json", "yaml"},
		"EggBulkUpdateOutcome": {"updated", "unchanged", "needs_review", "failed"},
		"EggExportReportCode":  {"startup_extra_dropped", "rule_unrepresentable", "parser_unsupported", "stop_unrepresentable", "started_regex_dropped", "field_unsupported", "hidden_default_blanked"},
	} {
		if got := names(lookup(lookup(schemas, name), "enum")); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	if got := names(lookup(prop("EggStop", "kind"), "enum")); !slices.Equal(got, []string{"signal", "command", "native"}) {
		t.Errorf("EggStop.kind = %v", got)
	}
	// AC-01: the new egg fields stay optional, so every stored egg and every
	// older client stays valid.
	for schema, field := range map[string]string{
		"EggDefinition": "startup_mode", "EggInstall": "rootfs", "EggConfigEdit": "when_current_matches",
		"EggConfigFile": "path_template", "EggRecord": "update_available", "EggSummary": "update_available",
		"Server": "icon_updated_at", "EggImportRequest": "parent_egg_id",
	} {
		if slices.Contains(names(lookup(lookup(schemas, schema), "required")), field) {
			t.Errorf("%s.%s became required", schema, field)
		}
	}
	parent := prop("EggImportRequest", "parent_egg_id")
	if refs := lookup(parent, "oneOf"); refs == nil || len(refs.Content) != 2 || lookup(refs.Content[0], "$ref").Value != componentPrefix+"EggID" {
		t.Error("parent_egg_id is not a nullable EggID")
	}
}

// Task: TASK-0510 AC-04 AC-06
func TestAttackTASK0510ExportCarriesNoSecretsOrInstanceData(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	closedObject(t, schemas, "EggExportFile", "format exported_at uuid update_url icon definition", "format exported_at uuid update_url icon definition")
	// Every property reachable from the export file is egg-level data: no
	// row or instance ID, owner, node, server value, timestamp of the stored
	// row, URL of the panel or credential (ADR-0048 §1.3).
	forbidden := []string{"id", "egg_id", "server_id", "node_id", "user_id", "owner", "owner_id", "created_at", "updated_at",
		"panel_url", "public_url", "password", "secret", "token", "api_key", "environment", "variable_values", "source", "import_warnings", "imported_at"}
	seen := map[string]bool{}
	var visit func(n *yaml.Node, where string)
	visit = func(n *yaml.Node, where string) {
		if n == nil {
			return
		}
		if ref := lookup(n, "$ref"); ref != nil {
			name := strings.TrimPrefix(ref.Value, componentPrefix)
			if !seen[name] {
				seen[name] = true
				visit(lookup(schemas, name), name)
			}
		}
		if properties := lookup(n, "properties"); properties != nil {
			for _, field := range mappingKeys(properties) {
				if slices.Contains(forbidden, field) {
					t.Errorf("%s.%s can carry instance data or a secret", where, field)
				}
				visit(lookup(properties, field), where+"."+field)
			}
		}
		for _, key := range []string{"items", "oneOf", "anyOf", "allOf"} {
			child := lookup(n, key)
			if child == nil {
				continue
			}
			if child.Kind == yaml.SequenceNode {
				for _, item := range child.Content {
					visit(item, where)
				}
			} else {
				visit(child, where)
			}
		}
	}
	visit(lookup(schemas, "EggExportFile"), "EggExportFile")
	for _, name := range []string{"EggDefinition", "EggVariable", "EggConfigFile", "EggInstall"} {
		if !seen[name] {
			t.Errorf("the export walk did not reach %s", name)
		}
	}
	if seen["EggRecord"] || seen["Server"] || seen["EggSource"] {
		t.Error("the export file references a stored or server resource")
	}
	description := lookup(lookup(schemas, "EggExportFile"), "description").Value
	for _, rule := range []string{"never server variable values", "row IDs", "instance identity", "secrets", "include_hidden_defaults"} {
		if !strings.Contains(description, rule) {
			t.Errorf("EggExportFile description lacks %q", rule)
		}
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	export := lookup(lookup(paths, "/api/application/eggs/{egg_id}/export"), "get")
	for _, rule := range []string{"Never exported (AC-06)", "server variable values", "the panel's URL or instance identity", "include_hidden_defaults"} {
		if !strings.Contains(lookup(export, "description").Value, rule) {
			t.Errorf("exportEgg description lacks %q", rule)
		}
	}
	ok := lookup(lookup(export, "responses"), "200")
	requireTask0509Value(t, lookup(lookup(ok, "headers"), "Content-Disposition"), "$ref", "#/components/headers/EggExportContentDisposition")
	requireTask0509Value(t, lookup(lookup(lookup(ok, "content"), "application/yaml"), "schema"), "maxLength", "2097152")
	disposition := lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "headers"), "EggExportContentDisposition")
	requireTask0509Value(t, lookup(disposition, "schema"), "pattern", `^attachment; filename="egg-[a-z0-9-]{1,64}\.(json|yaml)"$`)
}

// Task: TASK-0510 AC-01 AC-03 AC-04
func TestTASK0510NodeLinkFields(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	field := func(message string, number protoreflect.FieldNumber) protoreflect.FieldDescriptor {
		return file.Messages().ByName(protoreflect.Name(message)).Fields().ByNumber(number)
	}
	for _, row := range []struct {
		message string
		number  protoreflect.FieldNumber
		name    string
		kind    protoreflect.Kind
		target  string
	}{
		{"ServerSpec", 33, "startup_mode", protoreflect.EnumKind, "StartupMode"},
		{"InstallSpec", 5, "rootfs", protoreflect.EnumKind, "InstallRootfs"},
		{"ConfigEdit", 5, "when_current_matches", protoreflect.StringKind, ""},
		{"ConfigFile", 5, "path_template", protoreflect.BoolKind, ""},
		{"StopMethod", 3, "native", protoreflect.MessageKind, "NativeStop"},
		{"SystemInfo", 19, "installer_scratch", protoreflect.MessageKind, "InstallerScratch"},
	} {
		fd := field(row.message, row.number)
		if fd == nil || string(fd.Name()) != row.name || fd.Kind() != row.kind || fd.IsList() {
			t.Errorf("%s %d = %v, want %s %s", row.message, row.number, fd, row.kind, row.name)
			continue
		}
		switch {
		case row.kind == protoreflect.EnumKind && string(fd.Enum().Name()) != row.target,
			row.kind == protoreflect.MessageKind && string(fd.Message().Name()) != row.target:
			t.Errorf("%s.%s has the wrong type", row.message, row.name)
		}
	}
	if !field("ConfigEdit", 5).HasOptionalKeyword() {
		t.Error("when_current_matches must be optional (unset = no regex)")
	}
	if oneof := field("StopMethod", 3).ContainingOneof(); oneof == nil || oneof.Name() != "method" {
		t.Error("StopMethod.native is outside the method oneof")
	}
	if n := file.Messages().ByName("NativeStop").Fields().Len(); n != 0 {
		t.Errorf("NativeStop has %d fields", n)
	}
	for enum, want := range map[string][]protoreflect.Name{
		"StartupMode":          {"STARTUP_MODE_UNSPECIFIED", "STARTUP_MODE_ARGV", "STARTUP_MODE_SHELL"},
		"InstallRootfs":        {"INSTALL_ROOTFS_UNSPECIFIED", "INSTALL_ROOTFS_READ_ONLY", "INSTALL_ROOTFS_WRITABLE"},
		"InstallerScratchMode": {"INSTALLER_SCRATCH_MODE_UNSPECIFIED", "INSTALLER_SCRATCH_MODE_KERNEL", "INSTALLER_SCRATCH_MODE_MEASURED"},
		"StopSignal":           {"STOP_SIGNAL_UNSPECIFIED", "STOP_SIGNAL_SIGTERM", "STOP_SIGNAL_SIGINT", "STOP_SIGNAL_SIGABRT", "STOP_SIGNAL_SIGKILL"},
		"EggFeature": {"EGG_FEATURE_UNSPECIFIED", "EGG_FEATURE_EULA", "EGG_FEATURE_JAVA_VERSION", "EGG_FEATURE_GSL_TOKEN",
			"EGG_FEATURE_PID_LIMIT", "EGG_FEATURE_STEAM_DISK_SPACE", "EGG_FEATURE_HYTALE_OAUTH"},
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
	scratch := file.Messages().ByName("InstallerScratch").Fields()
	if scratch.Len() != 2 || scratch.ByName("mode") == nil || scratch.ByName("limit_bytes").Kind() != protoreflect.Uint64Kind {
		t.Error("InstallerScratch is not {mode, limit_bytes}")
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, requirement := range []string{"TASK-0510 reserves v1.13", "UNSPECIFIED reads as ARGV", "UNSPECIFIED reads as READ_ONLY", "refuses every other v1.13 field or enum value"} {
		if !strings.Contains(text, requirement) {
			t.Errorf("proto comment lacks %q", requirement)
		}
	}
}

// Task: TASK-0510 AC-05
func TestAttackTASK0510TemplateLocations(t *testing.T) {
	if got := egg.ShellReservedEnv(); !slices.Equal(got, []string{"BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS", "PS4", "IFS", "CDPATH",
		"GLOBIGNORE", "EXECIGNORE", "PROMPT_COMMAND", "BASH_XTRACEFD", "BASH_LOADABLES_PATH", "POSIXLY_CORRECT"}) {
		t.Errorf("shell_reserved_env = %v", got)
	}
	// ENV is in both lists by D66; no other shell name is a base name.
	for _, name := range egg.ShellReservedEnv() {
		if slices.Contains(egg.BaseEnv(), name) || name != "ENV" && slices.Contains(egg.ReservedEnv(), name) {
			t.Errorf("%s is listed twice", name)
		}
	}
	locations := egg.Locations()
	if len(locations) != 2 || locations[0] != (egg.Location{Name: "startup_shell", VariablesAsReferences: true, ValuePattern: "^[A-Za-z0-9._:-]{0,255}$"}) ||
		locations[1] != (egg.Location{Name: "config_path", ValuePattern: "^[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}$"}) {
		t.Fatalf("locations = %+v", locations)
	}
	contract, err := readEggContract(strings.NewReader(contractText(t, templateSource)), strings.NewReader(contractText(t, vectorsSource)))
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]map[string]int{}
	hostile := []string{"$(id)", "`id`", ";id", "{{server.id}}", "{{config.token}}", "${IFS}", "a b", "\n"}
	for _, v := range contract.Vectors {
		if v.Spec != "SPEC-0002" {
			continue
		}
		if counts[v.Location] == nil {
			counts[v.Location] = map[string]int{}
		}
		kind := v.Error
		if kind == "" {
			kind = "ok"
		}
		counts[v.Location][kind]++
		if v.Error != "" {
			continue
		}
		// Single pass: no output re-enters the renderer as a placeholder
		// that a substituted value introduced.
		if v.Location == "config_path" && strings.Contains(v.Output, "{{") {
			t.Errorf("%s: a value introduced a placeholder", v.Name)
		}
		if v.Location != "startup_shell" || len(v.Vars) == 0 {
			continue
		}
		// D65: the startup line is byte-identical for every choice of
		// variable values, hostile ones included.
		for _, value := range hostile {
			changed := v
			changed.Vars = maps.Clone(v.Vars)
			for name := range changed.Vars {
				changed.Vars[name] = value
			}
			out, kind, err := contract.Template.classify(context.Background(), changed)
			if err != nil || kind != "" || out != v.Output || strings.Contains(out, value) && !strings.Contains(v.Template, value) {
				t.Errorf("%s with %q: %q %q %v, want %q", v.Name, value, out, kind, err, v.Output)
			}
		}
	}
	for location, kinds := range counts {
		if kinds["ok"] < 2 || kinds["value_invalid"] < 4 || kinds["unknown_key"] < 1 || kinds["undeclared_variable"] < 1 {
			t.Errorf("%s vectors are too thin: %v", location, kinds)
		}
	}
	if len(counts) != 2 || len(egg.LocationVectors()) != counts["startup_shell"]["ok"]+counts["config_path"]["ok"]+
		countErrors(counts["startup_shell"])+countErrors(counts["config_path"]) {
		t.Errorf("generated %d location vectors for %v", len(egg.LocationVectors()), counts)
	}
}

func countErrors(kinds map[string]int) int {
	n := 0
	for kind, count := range kinds {
		if kind != "ok" {
			n += count
		}
	}
	return n
}

// Task: TASK-0510 AC-04 (SPEC-0013 D35)
func TestAttackTASK0510HytaleCapture(t *testing.T) {
	const verify = "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code="
	var hytale *egg.FeaturePatternSet
	for _, set := range egg.FeaturePatterns() {
		if set.ID == "hytale_oauth" {
			hytale = &set
		}
	}
	if hytale == nil || len(hytale.Patterns) != 1 || hytale.Patterns[0] != (egg.FeaturePattern{Contains: verify, Capture: "user_code"}) {
		t.Fatalf("hytale_oauth patterns = %+v", hytale)
	}
	for _, row := range []struct {
		line, code string
	}{
		{"Visit " + verify + "ABCD-EFGH to sign in", "ABCD-EFGH"},
		{"\x1b[33m" + verify + "Xy7-9&next=1\x1b[0m", "Xy7-9"},
		{verify + strings.Repeat("A", 32), strings.Repeat("A", 32)},
		{verify + strings.Repeat("A", 33), ""},
		{verify, ""},
		{verify + "%41BCD", ""},
		{"https://evil.example/oauth2/device/verify?user_code=ABCD", ""},
		{strings.Replace(verify, "hytale", "HYTALE", 1) + "ABCD", ""},
	} {
		name, code, ok := egg.FeatureCapture("hytale_oauth", row.line)
		if ok != (row.code != "") || code != row.code || ok && name != "user_code" {
			t.Errorf("capture on %q = %q %q %v, want %q", row.line, name, code, ok, row.code)
		}
		if egg.MatchFeature("hytale_oauth", row.line) != ok {
			t.Errorf("match and capture disagree on %q", row.line)
		}
	}
	if _, _, ok := egg.FeatureCapture("eula", "You need to agree to the EULA in order to run the server"); ok {
		t.Error("a feature without capture returned a capture")
	}
	if !ws.ServerFeatureDetectedFeatureHytaleOauth.Valid() {
		t.Error("feature_detected lacks hytale_oauth")
	}
	for code, valid := range map[string]bool{"ABCD-EFGH": true, strings.Repeat("a", 32): true, "": false, strings.Repeat("a", 33): false, "AB CD": false, "<script>": false} {
		err := ws.ServerFeatureCode{Feature: ws.ServerFeatureCodeFeatureHytaleOauth, UserCode: code}.Validate()
		if (err == nil) != valid {
			t.Errorf("feature_code with %q: %v", code, err)
		}
	}
	if err := (ws.ServerFeatureCode{Feature: "eula", UserCode: "ABCD"}).Validate(); err == nil {
		t.Error("feature_code accepted a feature without capture")
	}
}
