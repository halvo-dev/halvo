package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/halvo/halvo/gen/egg"
	catalogerrors "github.com/halvo/halvo/gen/errors"
	panel "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func readRepositoryFile(name string) (string, error) {
	data, err := fs.ReadFile(os.DirFS("../.."), name)
	return string(data), err
}

// The twenty SPEC-0002 error codes with their statuses (§ Contract delta →
// Error codes).
var spec0002ErrorStatuses = map[catalogerrors.Code]int{
	"feature_unavailable": 503, "egg_in_use": 409, "egg_update_incompatible": 422, "egg_source_invalid": 422,
	"egg_fetch_failed": 502, "egg_import_invalid": 422, "server_installing": 409, "install_failed": 409,
	"install_timeout": 504, "fixup_timeout": 504, "provision_timeout": 504, "image_pull_timeout": 504,
	"image_pull_failed": 502, "image_too_large": 422, "template_invalid": 422, "config_patch_failed": 409,
	"config_patch_timeout": 504, "network_unavailable": 503, "volume_failed": 500, "host_requirement_failed": 503,
}

// The four SPEC-0002 permissions (§ Contract delta → Permissions, D25).
var spec0002Permissions = map[permissions.Permission]permissions.Description{
	"admin.eggs.read":         {Key: "admin.eggs.read", Group: "eggs", Action: "read", Scope: "admin", DescriptionEN: "See eggs and their definitions.", DescriptionDE: "Eggs und ihre Definitionen ansehen.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key"}},
	"admin.eggs.manage":       {Key: "admin.eggs.manage", Group: "eggs", Action: "manage", Scope: "admin", DescriptionEN: "Create, import, change and delete eggs.", DescriptionDE: "Eggs anlegen, importieren, ändern und löschen.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key"}},
	"admin.servers.read":      {Key: "admin.servers.read", Group: "servers", Action: "read", Scope: "admin", DescriptionEN: "See any server with its variables and install log.", DescriptionDE: "Beliebige Server mit Variablen und Installationsprotokoll ansehen.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key"}},
	"admin.servers.reinstall": {Key: "admin.servers.reinstall", Group: "servers", Action: "reinstall", Scope: "admin", DescriptionEN: "Reinstall any server.", DescriptionDE: "Beliebige Server neu installieren.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key"}},
}

// TASK-0016 AC-8: the new permissions and error codes pass the unchanged
// catalog validators and carry exactly the SPEC-0002 values; the new import
// issue code exists.
func TestGeneratedCatalogsSPEC0002(t *testing.T) {
	for code, status := range spec0002ErrorStatuses {
		got, ok := catalogerrors.Describe(code)
		if !ok || got.Status != status || got.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(got.Title) == "" {
			t.Errorf("SPEC-0002 code %s = %+v, %v", code, got, ok)
		}
	}
	if len(spec0002ErrorStatuses) != 20 || len(spec0002Permissions) != 4 {
		t.Fatal("SPEC-0002 lists twenty codes and four permissions")
	}
	for key, want := range spec0002Permissions {
		if got, ok := permissions.Describe(key); !ok || !reflect.DeepEqual(got, withSpec0010Description(want)) {
			t.Errorf("%s = %+v, want %+v", key, got, want)
		}
	}
	// D25: manage does not imply read; both are separate catalog entries.
	if permissions.AdminEggsManage == permissions.AdminEggsRead {
		t.Fatal("eggs read and manage collapsed")
	}
	if !panel.EggImportIssueCodeStartupShellInterpreter.Valid() || panel.EggImportIssueCode("startup_shell_interpreter") != panel.EggImportIssueCodeStartupShellInterpreter {
		t.Fatal("startup_shell_interpreter is not an import issue code")
	}
	if status, _ := catalogerrors.HostRequirementFailed.HTTPStatus(); status != 503 {
		t.Fatal("host_requirement_failed is not 503")
	}
}

type spec0002Operation struct {
	method, path string
	permission   permissions.Permission
	errors       []catalogerrors.Code
}

// TASK-0016 AC-1 (SPEC-0002 AC-01): exactly the new operations, each with its
// permission and complete error list (shared codes and feature_unavailable).
// AC: SPEC-0002 AC-01
func TestOpenAPISPEC0002Operations(t *testing.T) {
	shared := func(extra ...catalogerrors.Code) []catalogerrors.Code {
		codes := append([]catalogerrors.Code{"feature_unavailable", "forbidden", "internal", "rate_limited", "unauthorized", "validation_failed"}, extra...)
		slices.Sort(codes)
		return codes
	}
	write := func(extra ...catalogerrors.Code) []catalogerrors.Code {
		return shared(append([]catalogerrors.Code{"bad_request", "cross_origin_rejected"}, extra...)...)
	}
	want := map[string]spec0002Operation{
		"listEggs":         {"GET", "/api/application/eggs", permissions.AdminEggsRead, shared()},
		"createEgg":        {"POST", "/api/application/eggs", permissions.AdminEggsManage, write()},
		"getEgg":           {"GET", "/api/application/eggs/{egg_id}", permissions.AdminEggsRead, shared("not_found")},
		"updateEgg":        {"PUT", "/api/application/eggs/{egg_id}", permissions.AdminEggsManage, write("not_found", "conflict", "egg_update_incompatible")},
		"deleteEgg":        {"DELETE", "/api/application/eggs/{egg_id}", permissions.AdminEggsManage, write("not_found", "egg_in_use")},
		"refreshEgg":       {"POST", "/api/application/eggs/{egg_id}/refresh", permissions.AdminEggsManage, write("not_found", "conflict", "egg_source_invalid", "egg_fetch_failed")},
		"createEggImport":  {"POST", "/api/application/egg-imports", permissions.AdminEggsManage, write("egg_source_invalid", "egg_fetch_failed")},
		"getEggImport":     {"GET", "/api/application/egg-imports/{import_id}", permissions.AdminEggsManage, shared("not_found")},
		"confirmEggImport": {"POST", "/api/application/egg-imports/{import_id}/confirm", permissions.AdminEggsManage, write("not_found", "conflict", "egg_import_invalid", "egg_update_incompatible")},
		"getAdminServer":   {"GET", "/api/application/servers/{server_id}", permissions.AdminServersRead, shared("not_found")},
		"reinstallServer":  {"POST", "/api/application/servers/{server_id}/reinstall", permissions.AdminServersReinstall, write("not_found", "node_offline", "server_not_ready", "server_installing")},
	}
	seen := map[string]bool{}
	// SPEC-0015 D35 (TASK-0350): every SPEC-0002 operation keeps its method,
	// path, permission and errors. Operations of later specs are theirs to
	// check (TestEveryOperationHasPermissionAndClass covers all of them), so
	// this test no longer lists every later delta.
	for _, rule := range permissions.Rules() {
		if _, ours := want[rule.OperationID]; !ours {
			continue
		}
		if seen[rule.OperationID] {
			continue
		}
		seen[rule.OperationID] = true
		op := want[rule.OperationID]
		codes, _ := catalogerrors.OperationErrors(rule.OperationID)
		if rule.Method != op.method || rule.Path != op.path || rule.Permission != op.permission || !rule.Authenticated || !slices.Equal(codes, withSpec0005Errors(rule.OperationID, op.errors)) {
			t.Errorf("%s = %+v %v, want %+v", rule.OperationID, rule, codes, op)
		}
	}
	if len(seen) != len(want) {
		t.Errorf("new operations = %v, want %d", seen, len(want))
	}
	power, _ := catalogerrors.OperationErrors("powerServer")
	if !slices.Contains(power, catalogerrors.ServerInstalling) {
		t.Error("powerServer lacks server_installing")
	}
}

func componentSchemas(t *testing.T, name string) *yaml.Node {
	t.Helper()
	data, err := readRepositoryFile(name)
	if err != nil {
		t.Fatal(err)
	}
	document, err := loadOpenAPI([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return lookup(lookup(document, "components"), "schemas")
}

func names(n *yaml.Node) []string {
	values, _ := yamlStrings(n, "list")
	return values
}

// TASK-0016 AC-1 (D30, D49): existing schemas change only additively, the M1
// enum Egg keeps its name and gains egg_id, and every new object is closed
// with every property required.
// AC: SPEC-0002 AC-01
func TestOpenAPISPEC0002Schemas(t *testing.T) {
	// The SPEC-0002 delta is M1 → SPEC-0002's frozen contract; the current
	// contract extends that one additively (SPEC-0003 D36, checkAdditive).
	now, base := componentSchemas(t, spec0002OpenAPIFile), componentSchemas(t, baselineOpenAPI)
	eggEnum := lookup(now, "Egg")
	description, _ := stringValue(lookup(eggEnum, "description"))
	if !slices.Equal(names(lookup(eggEnum, "enum")), []string{"halvo-test-server", "egg_id"}) || !strings.HasPrefix(description, "Deprecated (SPEC-0002 D30).") {
		t.Fatal("Egg must keep halvo-test-server, gain egg_id and be marked deprecated")
	}
	for _, name := range []string{"EggRecord", "EggDefinition", "EggSummary", "EggSummaryList", "EggSource", "EggImportPreview", "EggImportIssue", "EggImportIssueCode",
		"EggImportRequest", "EggImportConfirmRequest", "EggCreateRequest", "EggUpdateRequest", "AdminServer", "AdminServerVariable", "InstallStatus", "CommandQueued",
		"ServerVariableInput", "EggID", "EggImportID", "Template", "ImageRef"} {
		if lookup(now, name) == nil {
			t.Errorf("schema %s is missing", name)
		}
	}
	optional := map[string][]string{
		"Server":              {"egg_id", "image_label", "startup_label", "container_port", "install_state", "install_error_type"},
		"ServerCreateRequest": {"egg_id", "container_port", "image_label", "startup_label", "variables", "skip_install"},
		"Node":                {"userns_remap"},
	}
	for schema, added := range optional {
		properties := lookup(lookup(now, schema), "properties")
		baseProperties := lookup(lookup(base, schema), "properties")
		got := slices.DeleteFunc(mappingKeys(properties), func(name string) bool { return lookup(baseProperties, name) != nil })
		if !slices.Equal(got, added) {
			t.Errorf("%s gained %v, want %v", schema, got, added)
		}
		if !slices.Equal(names(lookup(lookup(now, schema), "required")), names(lookup(lookup(base, schema), "required"))) {
			t.Errorf("%s changed its required list", schema)
		}
	}
	if actions := names(lookup(lookup(lookup(lookup(now, "LastCommand"), "properties"), "action"), "enum")); !slices.Equal(actions, []string{"create", "start", "stop", "install", "reinstall"}) {
		t.Errorf("LastCommand.action = %v", actions)
	}
	if !panel.N502.Valid() {
		t.Error("Problem.status lacks 502")
	}
	for _, name := range mappingKeys(now) {
		schema := lookup(now, name)
		if lookup(base, name) != nil {
			continue
		}
		if name == "Egg" || strings.EqualFold(name, "egg") {
			t.Errorf("new schema %s is named Egg (D49)", name)
		}
		if err := checkEggObject(schema, name); err != nil {
			t.Error(err)
		}
		for _, property := range keysOf(lookup(schema, "properties")) {
			if err := checkEggObject(lookup(lookup(schema, "properties"), property), name+"."+property); err != nil {
				t.Error(err)
			}
		}
	}
	// The generated Go models exist and keep the M1 enum distinct (D49).
	var record panel.EggRecord
	definition := record.Definition
	if reflect.TypeOf(definition).Name() != "EggDefinition" || panel.HalvoTestServer != "halvo-test-server" || panel.EggEggId != "egg_id" {
		t.Fatal("generated egg models differ")
	}
}

// TASK-0016 AC-5 (SPEC-0002 AC-03): gen/egg/egg.v1.schema.json equals
// EggDefinition and the schemas it references, computed here independently,
// as a standalone JSON Schema 2020-12 document.
// AC: SPEC-0002 AC-03
func TestEggSchemaStandalone(t *testing.T) {
	data, err := readRepositoryFile("gen/egg/" + eggSchemaFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(egg.SchemaJSON(), []byte(data)) {
		t.Fatal("embedded schema differs from the file")
	}
	var standalone map[string]any
	if err := json.Unmarshal([]byte(data), &standalone); err != nil {
		t.Fatal(err)
	}
	if standalone["$schema"] != "https://json-schema.org/draft/2020-12/schema" || standalone["$ref"] != "#/$defs/EggDefinition" {
		t.Fatalf("header = %v %v", standalone["$schema"], standalone["$ref"])
	}
	var openAPI struct {
		Components struct {
			Schemas map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	contract, err := readRepositoryFile("contracts/openapi/panel.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Load([]byte(contract), &openAPI); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{}
	var visit func(name string)
	var rewrite func(v any) any
	rewrite = func(v any) any {
		switch value := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for key, item := range value {
				switch key {
				case "x-enum-varnames":
				case "$ref":
					target := strings.TrimPrefix(item.(string), "#/components/schemas/")
					visit(target)
					out[key] = "#/$defs/" + target
				default:
					out[key] = rewrite(item)
				}
			}
			return out
		case []any:
			out := make([]any, len(value))
			for i, item := range value {
				out[i] = rewrite(item)
			}
			return out
		default:
			return value
		}
	}
	visit = func(name string) {
		if _, done := want[name]; done {
			return
		}
		want[name] = nil
		want[name] = rewrite(openAPI.Components.Schemas[name])
	}
	visit("EggDefinition")
	normalized, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var expected any
	if err := json.Unmarshal(normalized, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(standalone["$defs"], expected) {
		t.Fatal("egg.v1.schema.json differs from the EggDefinition components")
	}
	defs := standalone["$defs"].(map[string]any)
	for _, excluded := range []string{"Egg", "EggRecord"} {
		if _, ok := defs[excluded]; ok {
			t.Errorf("the standalone schema contains %s", excluded)
		}
	}
	var check func(where string, v any)
	check = func(where string, v any) {
		switch value := v.(type) {
		case map[string]any:
			if ref, ok := value["$ref"].(string); ok && !strings.HasPrefix(ref, "#/$defs/") {
				t.Errorf("%s has the external reference %s", where, ref)
			}
			if value["type"] == "object" {
				properties, _ := value["properties"].(map[string]any)
				required, _ := value["required"].([]any)
				if value["additionalProperties"] != false || len(properties) == 0 || len(required) != len(properties)-len(optionalEggProperties(where)) {
					t.Errorf("%s is not closed with every property required", where)
				}
				for _, name := range required {
					if _, ok := properties[name.(string)]; !ok {
						t.Errorf("%s requires the unknown property %s", where, name)
					}
				}
			}
			for key, item := range value {
				check(where+"."+key, item)
			}
		case []any:
			for _, item := range value {
				check(where, item)
			}
		}
	}
	check("$defs", defs)
	if len(defs) < 10 {
		t.Fatalf("only %d definitions", len(defs))
	}
}

// TASK-0016 AC-1: the generated TS files carry the header and the reviewed
// wrapper exports the templating constants.
// AC: SPEC-0002 AC-01
func TestGeneratedEggTS(t *testing.T) {
	text := contractText(t, "web/api-client/src/egg.ts")
	if !strings.HasPrefix(text, "// Code generated by go run ./tools/gen from ") || !strings.Contains(strings.SplitN(text, "\n", 2)[0], "DO NOT EDIT.") {
		t.Error("egg.ts has no generated header")
	}
	for _, r := range text {
		if (unicode.IsControl(r) && r != '\n') || unicode.Is(unicode.Cf, r) {
			t.Errorf("egg.ts contains %U", r)
		}
	}
	for _, key := range egg.Keys() {
		if !strings.Contains(text, `{ name: "`+key.Name+`"`) {
			t.Errorf("egg.ts lacks %s", key.Name)
		}
	}
	if !strings.Contains(contractText(t, "web/api-client/src/index.ts"), `export * from "./egg";`) {
		t.Error("@halvo/api-client does not export egg.ts")
	}
	schema := contractText(t, "web/api-client/src/schema.ts")
	for _, name := range []string{"EggRecord: {", "EggDefinition: {", "AdminServer: {", "listEggs: {", "reinstallServer: {"} {
		if !strings.Contains(schema, name) {
			t.Errorf("schema.ts lacks %s", name)
		}
	}
}

// TASK-0016 AC-2 (SPEC-0002 AC-01): node_link.proto gains exactly the
// SPEC-0002 messages, enums and fields with the given numbers.
// AC: SPEC-0002 AC-01
func TestNodeLinkSPEC0002Delta(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	field := func(message string, number protoreflect.FieldNumber, name string, kind protoreflect.Kind) protoreflect.FieldDescriptor {
		t.Helper()
		f := file.Messages().ByName(protoreflect.Name(message)).Fields().ByNumber(number)
		if f == nil || string(f.Name()) != name || f.Kind() != kind {
			t.Fatalf("%s.%d = %v, want %s %v", message, number, f, name, kind)
		}
		return f
	}
	field("SystemInfo", 7, "userns_remap", protoreflect.BoolKind)
	install := field("Command", 13, "install_server", protoreflect.MessageKind)
	if install.ContainingOneof() == nil || install.ContainingOneof().Name() != "action" || install.Message().Name() != "InstallServer" {
		t.Fatal("install_server is not in the action oneof")
	}
	field("InstallServer", 1, "server_id", protoreflect.StringKind)
	field("InstallServer", 2, "generation", protoreflect.Uint64Kind)
	field("InstallServer", 3, "reinstall", protoreflect.BoolKind)
	if field("CommandResult", 5, "install", protoreflect.MessageKind).Message().Name() != "InstallOutcome" {
		t.Fatal("CommandResult.install is not an InstallOutcome")
	}
	if !field("InstallOutcome", 1, "exit_code", protoreflect.Int32Kind).HasPresence() {
		t.Fatal("exit_code must be optional")
	}
	if field("InstallOutcome", 2, "log_tail", protoreflect.StringKind).Cardinality() != protoreflect.Repeated {
		t.Fatal("log_tail must be repeated")
	}
	field("InstallOutcome", 3, "log_truncated", protoreflect.BoolKind)
	field("StartedDetection", 1, "substrings", protoreflect.StringKind)
	field("StartedDetection", 2, "regexes", protoreflect.StringKind)
	field("StartedDetection", 3, "strip_ansi", protoreflect.BoolKind)
	field("ConfigEdit", 1, "key", protoreflect.StringKind)
	field("ConfigEdit", 2, "value", protoreflect.StringKind)
	field("ConfigEdit", 3, "type", protoreflect.EnumKind)
	if !field("ConfigEdit", 4, "when_current_equals", protoreflect.StringKind).HasPresence() {
		t.Fatal("when_current_equals must be optional")
	}
	field("ConfigFile", 1, "path", protoreflect.StringKind)
	field("ConfigFile", 2, "parser", protoreflect.EnumKind)
	field("ConfigFile", 3, "create", protoreflect.BoolKind)
	field("ConfigFile", 4, "edits", protoreflect.MessageKind)
	field("InstallSpec", 1, "image", protoreflect.StringKind)
	field("InstallSpec", 2, "shell", protoreflect.EnumKind)
	field("InstallSpec", 3, "script", protoreflect.StringKind)
	field("InstallSpec", 4, "timeout_seconds", protoreflect.Uint32Kind)
	field("ServerSpec", 13, "started", protoreflect.MessageKind)
	field("ServerSpec", 14, "config_files", protoreflect.MessageKind)
	field("ServerSpec", 15, "install", protoreflect.MessageKind)
	field("ServerSpec", 16, "container_port", protoreflect.Uint32Kind)
	field("ServerSpec", 17, "redacted_variables", protoreflect.StringKind)
	spec := file.Messages().ByName("ServerSpec")
	if ranges := spec.ReservedRanges(); !ranges.Has(11) || !ranges.Has(12) || ranges.Has(10) || ranges.Has(13) {
		t.Fatalf("ServerSpec reserved ranges = %v", ranges)
	}
	for enum, values := range map[string][]string{
		// SPEC-0014 D58 adds INI, XML and TOML (5–7, TestSPEC0014NodeLinkNumbers).
		"ConfigParser":    {"CONFIG_PARSER_UNSPECIFIED", "CONFIG_PARSER_PROPERTIES", "CONFIG_PARSER_FILE", "CONFIG_PARSER_JSON", "CONFIG_PARSER_YAML", "CONFIG_PARSER_INI", "CONFIG_PARSER_XML", "CONFIG_PARSER_TOML"},
		"ConfigValueType": {"CONFIG_VALUE_TYPE_UNSPECIFIED", "CONFIG_VALUE_TYPE_STRING", "CONFIG_VALUE_TYPE_INTEGER", "CONFIG_VALUE_TYPE_BOOLEAN", "CONFIG_VALUE_TYPE_AUTO"},
		"InstallShell":    {"INSTALL_SHELL_UNSPECIFIED", "INSTALL_SHELL_BASH", "INSTALL_SHELL_ASH", "INSTALL_SHELL_SH"},
	} {
		descriptor := file.Enums().ByName(protoreflect.Name(enum))
		if descriptor == nil || descriptor.Values().Len() != len(values) {
			t.Fatalf("enum %s = %v", enum, descriptor)
		}
		for i, value := range values {
			if v := descriptor.Values().ByNumber(protoreflect.EnumNumber(i)); v == nil || string(v.Name()) != value {
				t.Errorf("%s = %d is not %s", enum, i, value)
			}
		}
	}
}

// bufBreaking runs `buf breaking` on a copy of node_link.proto against the M1
// baseline, as `go run ./tools/gen` does.
func bufBreaking(t *testing.T, proto string) ([]byte, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "halvo/daemon/v1"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "buf.yaml"), []byte("version: v2\nbreaking:\n  use: [FILE]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "halvo/daemon/v1/node_link.proto"), []byte(proto), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	//nolint:gosec // G204: dir is this test's t.TempDir(), not external input.
	cmd := exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", dir, "--against", "tools/gen/breaking")
	cmd.Dir = "../.."
	return cmd.CombinedOutput()
}

// TASK-0016 AC-2: a renumbered or removed M1 field fails `buf breaking`
// against the M1 baseline; the current contract passes.
// AC: SPEC-0002 AC-01
func TestNodeLinkBreakingFixtures(t *testing.T) {
	proto := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	if out, err := bufBreaking(t, proto); err != nil {
		t.Fatalf("the current contract fails buf breaking: %v\n%s", err, out)
	}
	for name, broken := range map[string]string{
		"renumbered M1 field": replaceOnce(t, proto, "  string started_pattern = 9;\n", "  string started_pattern = 18;\n"),
		"removed M1 field":    replaceOnce(t, proto, "  uint32 pids = 4;\n", ""),
		"removed M1 message":  replaceOnce(t, proto, "message Heartbeat {\n  google.protobuf.Timestamp sent_at = 1;\n}\n", "message Pulse {\n  google.protobuf.Timestamp sent_at = 1;\n}\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := bufBreaking(t, broken); err == nil {
				t.Fatalf("buf breaking accepted the fixture:\n%s", out)
			}
		})
	}
}
