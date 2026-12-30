package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/png"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/halvo/halvo/gen/egg"
	apierrors "github.com/halvo/halvo/gen/errors"
	panel "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
)

var task0510PermissionKeys = []permissions.Permission{"server.settings.change_icon"}

var task0510ErrorStatuses = map[apierrors.Code]int{"icon_invalid": 422, "icon_fetch_failed": 502}

// task0510BoundedMaps are the open objects of TASK-0510: the upstream
// label maps of the PTDL_v2 and PLCN_v3 export files, bounded by
// maxProperties, propertyNames length and a bounded value schema
// (TestTASK0510ExportBoundedMaps); every other new object is closed.
var task0510BoundedMaps = map[string]bool{"EggExportDockerImages": true, "EggExportPlcnV3File/properties/startup_commands": true}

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
		if !ok || d.DescriptionEN == "" || d.DescriptionDE == "" || strings.Contains(d.DescriptionDE, "Sie") || d.Scope != permissions.ServerScope ||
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
		{"EggExportFile", "icon", "$ref", componentPrefix + "EggExportIconDataURI"},
		{"EggExportPlcnV3File", "image", "$ref", componentPrefix + "EggExportIconDataURI"},
		{"EggExportPtdlV2Variable", "env_variable", "pattern", "^[A-Z_][A-Z0-9_]{0,63}$"},
		{"EggExportPlcnV3Variable", "rules", "maxItems", "64"},
		{"EggExportPtdlV2File", "variables", "maxItems", "64"},
		{"EggExportPlcnV3File", "startup_commands", "maxProperties", "16"},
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
		"EggExportReportCode":  {"startup_extra_dropped", "rule_unrepresentable", "parser_unsupported", "stop_unrepresentable", "started_regex_dropped", "field_unsupported", "hidden_default_blanked", "update_url_has_query"},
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
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	export := lookup(lookup(paths, "/api/application/eggs/{egg_id}/export"), "get")
	ok := lookup(lookup(export, "responses"), "200")
	// The JSON response is exactly the three closed export documents, never
	// a free-form object (review of db2e1179, finding 3).
	jsonSchema := lookup(lookup(lookup(ok, "content"), "application/json"), "schema")
	var variants []string
	if branches := lookup(jsonSchema, "oneOf"); branches != nil {
		for _, branch := range branches.Content {
			variants = append(variants, strings.TrimPrefix(lookup(branch, "$ref").Value, componentPrefix))
		}
	}
	if !slices.Equal(variants, []string{"EggExportFile", "EggExportPtdlV2File", "EggExportPlcnV3File"}) || len(mappingKeys(jsonSchema)) != 1 {
		t.Fatalf("exportEgg application/json schema = %v, want oneOf the three export files", variants)
	}
	// Every property reachable from the operation's response is egg-level
	// data: no row or instance ID, owner, node, server value, timestamp of
	// the stored row, URL of the panel or credential (ADR-0048 §1.3), and
	// every object on the way is closed or a bounded map.
	forbidden := []string{"id", "egg_id", "server_id", "node_id", "user_id", "owner", "owner_id", "created_at", "updated_at",
		"panel_url", "public_url", "password", "secret", "token", "api_key", "environment", "variable_values", "source", "import_warnings", "imported_at", "egg", "server", "node", "nest_id"}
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
		if t0 := lookup(n, "type"); t0 != nil && t0.Value == "object" {
			closed := lookup(n, "additionalProperties")
			switch {
			case closed != nil && closed.Value == "false":
			case closed != nil && closed.Kind == yaml.MappingNode && lookup(n, "maxProperties") != nil && lookup(lookup(n, "propertyNames"), "maxLength") != nil:
				visit(closed, where+"{}")
			default:
				t.Errorf("%s is an open object", where)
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
	visit(jsonSchema, "exportEgg 200")
	for _, name := range []string{"EggExportFile", "EggExportPtdlV2File", "EggExportPlcnV3File", "EggDefinition", "EggVariable", "EggConfigFile", "EggInstall", "EggExportPtdlV2Variable", "EggExportPlcnV3Variable", "EggExportIconDataURI"} {
		if !seen[name] {
			t.Errorf("the export walk did not reach %s", name)
		}
	}
	if seen["EggRecord"] || seen["Server"] || seen["EggSource"] || seen["IconInfo"] {
		t.Error("the export file references a stored or server resource")
	}
	for _, name := range []string{"EggExportFile", "EggExportPtdlV2File", "EggExportPlcnV3File"} {
		description := lookup(lookup(schemas, name), "description").Value
		for _, rule := range []string{"never server variable values", "row IDs", "instance identity", "secrets", "include_hidden_defaults"} {
			if !strings.Contains(description, rule) {
				t.Errorf("%s description lacks %q", name, rule)
			}
		}
	}
	for _, rule := range []string{"Never exported", "server variable values", "the panel's URL or instance identity", "include_hidden_defaults"} {
		if !strings.Contains(lookup(export, "description").Value, rule) {
			t.Errorf("exportEgg description lacks %q", rule)
		}
	}
	yamlSchema := lookup(lookup(lookup(ok, "content"), "application/yaml"), "schema")
	requireTask0509Value(t, yamlSchema, "maxLength", "2097152")
	if !strings.Contains(lookup(yamlSchema, "description").Value, "under the same rules") {
		t.Error("the YAML encoding does not carry the same rules")
	}
	requireTask0509Value(t, lookup(lookup(ok, "headers"), "Content-Disposition"), "$ref", "#/components/headers/EggExportContentDisposition")
	disposition := lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "headers"), "EggExportContentDisposition")
	requireTask0509Value(t, lookup(disposition, "schema"), "pattern", `^attachment; filename="egg-[a-z0-9-]{1,64}\.(json|yaml)"$`)
	for format, version := range map[string]string{"EggExportPtdlV2Meta": "PTDL_v2", "EggExportPlcnV3Meta": "PLCN_v3"} {
		enum := lookup(lookup(lookup(lookup(schemas, format), "properties"), "version"), "enum")
		if enum == nil || len(enum.Content) != 1 || enum.Content[0].Value != version {
			t.Errorf("%s.version is not exactly %s", format, version)
		}
	}
}

// The export envelope marker and the 2 MiB bound are the ones the import
// contract names, so the round trip of ADR-0048 §1.5 cannot drift (review of
// db2e1179, finding 2; the importer side is TASK-0569).
//
// Task: TASK-0510 AC-04 (ADR-0048 §1.5)
func TestTASK0510ExportImportAgree(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	export := lookup(lookup(paths, "/api/application/eggs/{egg_id}/export"), "get")
	create := lookup(lookup(paths, "/api/application/egg-imports"), "post")
	content := lookup(lookup(lookup(schemas, "EggImportRequest"), "properties"), "content")
	const marker = "halvo.egg-export/v1"
	enum := lookup(lookup(lookup(lookup(schemas, "EggExportFile"), "properties"), "format"), "enum")
	if enum == nil || len(enum.Content) != 1 || enum.Content[0].Value != marker || string(panel.EggExportFileFormatHalvoEggExportV1) != marker {
		t.Fatalf("EggExportFile.format is not exactly %s", marker)
	}
	for where, text := range map[string]string{"exportEgg": lookup(export, "description").Value, "EggImportRequest.content": lookup(content, "description").Value} {
		if !strings.Contains(text, marker) || !strings.Contains(text, "JSON or YAML") {
			t.Errorf("%s does not name the envelope %s in JSON or YAML", where, marker)
		}
	}
	yamlBound := lookup(lookup(lookup(lookup(lookup(lookup(export, "responses"), "200"), "content"), "application/yaml"), "schema"), "maxLength")
	contentBound := lookup(content, "maxLength")
	if yamlBound == nil || contentBound == nil || yamlBound.Value != "2097152" || contentBound.Value != yamlBound.Value {
		t.Errorf("export bound %v and import content bound %v differ from 2097152", yamlBound, contentBound)
	}
	if !strings.Contains(lookup(export, "description").Value, "at most 2 MiB (S-07), the same 2 MiB createEggImport accepts as a source") ||
		!strings.Contains(lookup(content, "description").Value, "1–2097152 bytes") {
		t.Error("the export and import descriptions do not state the shared 2 MiB bound")
	}
	if text := lookup(create, "description").Value; !strings.Contains(text, "Request body at most 4 MiB, the source at most 2 MiB") || !strings.Contains(text, marker) {
		t.Error("createEggImport does not state the 2 MiB source bound and the envelope")
	}
	// The foreign export markers and the canonical definition marker are
	// formats the importer accepts.
	formats := scalarList(lookup(lookup(schemas, "EggSourceFormat"), "enum"))
	for _, want := range []string{"PTDL_v2", "PLCN_v3", "halvo.egg/v1"} {
		if !slices.Contains(formats, "!!str:"+want) {
			t.Errorf("EggSourceFormat lacks %s: %v", want, formats)
		}
	}
}

// Task: TASK-0510 AC-04
func TestTASK0510ExportBoundedMaps(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	for where := range task0510BoundedMaps {
		node := lookup(schemas, strings.Split(where, "/")[0])
		for _, part := range strings.Split(where, "/")[1:] {
			node = lookup(node, part)
		}
		value := lookup(node, "additionalProperties")
		if node == nil || lookup(node, "maxProperties") == nil || lookup(node, "maxProperties").Value != "16" ||
			lookup(lookup(node, "propertyNames"), "maxLength") == nil || lookup(lookup(node, "propertyNames"), "maxLength").Value != "64" ||
			value == nil || value.Kind != yaml.MappingNode || (lookup(value, "maxLength") == nil && lookup(value, "$ref") == nil) {
			t.Errorf("%s is not a bounded label map", where)
		}
	}
}

// The export icon field holds the largest stored icon: the 22-byte data URI
// prefix plus the base64 form of IconInfo.size_bytes' maximum. A deterministic
// 512 × 512 RGB noise PNG, a valid stored icon, fits it (review of db2e1179,
// finding 4).
//
// Task: TASK-0510 AC-04 AC-06
func TestTASK0510IconFitsTheExport(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	const prefix = "data:image/png;base64,"
	maxRaw, err := strconv.Atoi(lookup(lookup(lookup(lookup(schemas, "IconInfo"), "properties"), "size_bytes"), "maximum").Value)
	if err != nil || maxRaw != 1<<20 {
		t.Fatalf("IconInfo.size_bytes maximum = %d, %v", maxRaw, err)
	}
	field := lookup(schemas, "EggExportIconDataURI")
	bound, err := strconv.Atoi(lookup(field, "maxLength").Value)
	if want := len(prefix) + (maxRaw+2)/3*4; err != nil || bound != want || bound != 1398126 {
		t.Fatalf("EggExportIconDataURI maxLength = %d, want %d", bound, want)
	}
	for _, owner := range []struct{ schema, property string }{{"EggExportFile", "icon"}, {"EggExportPlcnV3File", "image"}} {
		requireTask0509Value(t, lookup(lookup(lookup(schemas, owner.schema), "properties"), owner.property), "$ref", componentPrefix+"EggExportIconDataURI")
	}
	pattern := regexp.MustCompile(lookup(field, "pattern").Value)
	fits := func(raw []byte) bool {
		uri := prefix + base64.StdEncoding.EncodeToString(raw)
		return len(uri) <= bound && pattern.MatchString(uri)
	}
	// base64 grows in steps of 3 raw bytes; 1048576 = 3 × 349525 + 1, so the
	// next step (1048579 bytes) is the first that no longer fits.
	if !fits(make([]byte, maxRaw)) || !fits(make([]byte, maxRaw+2)) || fits(make([]byte, maxRaw+3)) {
		t.Error("the bound does not admit exactly the largest stored icon")
	}
	// Deterministic noise: SHA-256 in counter mode, three bytes per opaque
	// pixel.
	img := image.NewRGBA(image.Rect(0, 0, 512, 512))
	var noise []byte
	for counter := uint64(0); len(noise) < 512*512*3; counter++ {
		block := sha256.Sum256(binary.BigEndian.AppendUint64([]byte("TASK-0510 icon sample"), counter))
		noise = append(noise, block[:]...)
	}
	for pixel := 0; pixel < 512*512; pixel++ {
		copy(img.Pix[pixel*4:pixel*4+3], noise[pixel*3:pixel*3+3])
		img.Pix[pixel*4+3] = 0xff
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	// Noise does not compress: the PNG is above the old 1 MiB URI bound once
	// base64-encoded, yet within the raw icon bound.
	if encoded.Len() > maxRaw || len(prefix)+base64.StdEncoding.EncodedLen(encoded.Len()) <= 1<<20 {
		t.Fatalf("sample PNG is %d bytes; it no longer exercises the bound", encoded.Len())
	}
	if !fits(encoded.Bytes()) {
		t.Errorf("a %d-byte 512 × 512 icon does not fit the export field", encoded.Len())
	}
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
	// Every code the capture returns fits feature_detected.params.user_code,
	// and nothing else does.
	if ws.ServerFeatureDetectedParamsUserCodeMinBytes != 1 || ws.ServerFeatureDetectedParamsUserCodeMaxBytes != egg.FeatureCaptureMaxBytes {
		t.Errorf("params.user_code bounds %d..%d, capture bound %d", ws.ServerFeatureDetectedParamsUserCodeMinBytes, ws.ServerFeatureDetectedParamsUserCodeMaxBytes, egg.FeatureCaptureMaxBytes)
	}
	for code, valid := range map[string]bool{"ABCD-EFGH": true, strings.Repeat("a", 32): true, "": false, strings.Repeat("a", 33): false, "AB CD": false, "<script>": false, "ABCD&x": false} {
		err := ws.ServerFeatureDetected{Feature: ws.ServerFeatureDetectedFeatureHytaleOauth, Params: &ws.ServerFeatureDetectedParams{UserCode: code}}.Validate()
		if (err == nil) != valid {
			t.Errorf("feature_detected with params.user_code %q: %v", code, err)
		}
		if _, captured, ok := egg.FeatureCapture("hytale_oauth", verify+code); ok {
			if err := (ws.ServerFeatureDetected{Feature: ws.ServerFeatureDetectedFeatureHytaleOauth, Params: &ws.ServerFeatureDetectedParams{UserCode: captured}}).Validate(); err != nil {
				t.Errorf("capture returned %q, which params.user_code refuses: %v", captured, err)
			}
		}
	}
}

// SPEC-0013 D35: the Hytale code rides on feature_detected as the optional
// params object; no console branch is inserted (D80: the type-const order is
// the base order of 120056c0), and every other event keeps its closed shape.
//
// Task: TASK-0510 AC-01 AC-04 (SPEC-0013 D35)
func TestTASK0510ConsoleFeatureParams(t *testing.T) {
	var schema struct {
		OneOf []struct {
			Title      string
			Required   []string
			Properties map[string]struct {
				Const                string
				Type                 string
				AdditionalProperties *bool
				Required             []string
				Properties           map[string]struct {
					Type      string
					MinLength int
					MaxLength int
					Pattern   string
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(contractText(t, wsSource)), &schema); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, variant := range schema.OneOf {
		types = append(types, variant.Properties["type"].Const)
		if variant.Title != "ServerFeatureDetected" {
			continue
		}
		if !slices.Equal(variant.Required, []string{"type", "feature"}) {
			t.Errorf("feature_detected required = %v, want params optional", variant.Required)
		}
		params := variant.Properties["params"]
		code := params.Properties["user_code"]
		if params.Type != "object" || params.AdditionalProperties == nil || *params.AdditionalProperties || !slices.Equal(params.Required, []string{"user_code"}) || len(params.Properties) != 1 ||
			code.Type != "string" || code.MinLength != 1 || code.MaxLength != egg.FeatureCaptureMaxBytes || code.Pattern != "^[A-Za-z0-9-]{1,32}$" {
			t.Errorf("feature_detected.params = %+v", params)
		}
	}
	const base = "auth,command,auth_ok,status,output,notice,feature_detected,stats,console_state,crash_report,pull_progress,install_state,install_output,error"
	if got := strings.Join(types, ","); got != base {
		t.Errorf("console type consts = %s, want the base order %s", got, base)
	}

	decoded, err := ws.DecodeServerMessage([]byte(`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":"ABCD-EFGH"}}`))
	if event, ok := decoded.(ws.ServerFeatureDetected); err != nil || !ok || event.Params == nil || event.Params.UserCode != "ABCD-EFGH" {
		t.Fatalf("decode with params = %+v, %v", decoded, err)
	}
	decoded, err = ws.DecodeServerMessage([]byte(`{"type":"feature_detected","feature":"eula"}`))
	if event, ok := decoded.(ws.ServerFeatureDetected); err != nil || !ok || event.Params != nil {
		t.Fatalf("decode without params = %+v, %v", decoded, err)
	}
	if wire, err := ws.EncodeServerMessage(ws.ServerFeatureDetected{Feature: ws.ServerFeatureDetectedFeatureEula}); err != nil || string(wire) != `{"type":"feature_detected","feature":"eula"}` {
		t.Errorf("encode without params = %s, %v", wire, err)
	}
	if wire, err := ws.EncodeServerMessage(ws.ServerFeatureDetected{Feature: ws.ServerFeatureDetectedFeatureHytaleOauth, Params: &ws.ServerFeatureDetectedParams{UserCode: "Xy7-9"}}); err != nil ||
		string(wire) != `{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":"Xy7-9"}}` {
		t.Errorf("encode with params = %s, %v", wire, err)
	}
	if _, err := ws.EncodeServerMessage(ws.ServerFeatureDetected{Feature: ws.ServerFeatureDetectedFeatureHytaleOauth, Params: &ws.ServerFeatureDetectedParams{UserCode: "a b"}}); err == nil {
		t.Error("encode accepted an invalid params.user_code")
	}
	for _, wire := range []string{
		`{"type":"feature_detected","feature":"hytale_oauth","params":null}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":{}}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":"ABCD"}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":[]}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":null}}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":"ABCD","url":"https://evil.example"}}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":"ABCD","user_code":"EFGH"}}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":{"a":"b"}}}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":"` + strings.Repeat("A", 33) + `"}}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":"AB\u0000CD"}}`,
		`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":"ABCD"},"params":{"user_code":"EFGH"}}`,
		`{"type":"feature_detected","params":{"user_code":"ABCD"}}`,
		`{"type":"feature_code","feature":"hytale_oauth","user_code":"ABCD"}`,
	} {
		if _, err := ws.DecodeServerMessage([]byte(wire)); err == nil {
			t.Errorf("decoded %s", wire)
		}
	}
	if _, err := ws.DecodeClientMessage([]byte(`{"type":"feature_detected","feature":"hytale_oauth","params":{"user_code":"ABCD"}}`)); err == nil {
		t.Error("a client may send feature_detected")
	}
}
