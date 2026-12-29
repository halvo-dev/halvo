package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var spec0004ErrorStatuses = map[apierrors.Code]int{
	"storage_failed": 500, "storage_migration_required": 409, "cpu_cores_unavailable": 409,
	"node_capacity_exceeded": 409, "disk_allocation_exceeded": 507, "disk_usage_above_limit": 409,
	"resource_update_timeout": 504, "storage_migration_timeout": 504, "quota_repair_limit_exceeded": 409,
}

func TestSPEC0004CatalogsAndOperations(t *testing.T) {
	for code, status := range spec0004ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) {
			t.Errorf("%s = %+v", code, d)
		}
	}
	for _, p := range []permissions.Permission{permissions.AdminServersResources, permissions.AdminServersUnlimited} {
		d, ok := permissions.Describe(p)
		if !ok || d.Scope != permissions.AdminScope || d.DescriptionEN == "" || d.DescriptionDE == "" || !reflect.DeepEqual(d.GrantableTo, []permissions.GrantTarget{"admin_role", "api_key"}) {
			t.Errorf("permission %s = %+v", p, d)
		}
	}
	for _, op := range []struct {
		id, path   string
		permission permissions.Permission
		errors     []apierrors.Code
	}{
		{"updateNodeSettings", "/api/application/nodes/{node_id}", permissions.AdminNodesManage, sortedCodes("bad_request", "cpu_cores_unavailable", "cross_origin_rejected", "feature_unavailable", "forbidden", "internal", "not_found", "not_implemented", "rate_limited", "unauthorized", "validation_failed")},
		{"updateServerResources", "/api/application/servers/{server_id}/resources", permissions.AdminServersResources, sortedCodes("bad_request", "conflict", "cpu_cores_unavailable", "cross_origin_rejected", "disk_allocation_exceeded", "feature_unavailable", "forbidden", "internal", "node_capacity_exceeded", "node_offline", "not_found", "not_implemented", "rate_limited", "server_busy", "server_deleting", "server_not_ready", "unauthorized", "validation_failed")}, // server_deleting: TASK-0041 review M2
	} {
		rules := permissions.OperationRules(op.id)
		errors, _ := apierrors.OperationErrors(op.id)
		if len(rules) != 1 || rules[0].Method != "PATCH" || rules[0].Path != op.path || rules[0].Permission != op.permission || !rules[0].Authenticated || !slices.Equal(errors, withSpec0009Errors(op.id, op.errors)) {
			t.Errorf("%s: %+v %v", op.id, rules, errors)
		}
	}
	create, _ := apierrors.OperationErrors("createServer")
	for _, code := range []apierrors.Code{"cpu_cores_unavailable", "node_capacity_exceeded", "disk_allocation_exceeded"} {
		if !slices.Contains(create, code) {
			t.Errorf("createServer lacks %s", code)
		}
	}
}

// The frozen SPEC-0004 baseline (tools/gen/breaking-spec0004, pinned by
// TestSPEC0004BaselineIntegrity): SPEC-0005 extends some of these schemas
// additively (NodeSettingsUpdate.auto_allocation, PendingResourceUpdate drift),
// which the generator's additivity check covers against this baseline.
func TestSPEC0004Schemas(t *testing.T) {
	schemas := componentSchemas(t, spec0004OpenAPIFile)

	for schema, fields := range map[string]string{
		"ServerUnlimited": "disk cpu", "ServerCpuRequest": "mode dedicated_cores", "ServerJvmSettings": "mode profile extra_flags",
		"ServerResourcesUpdate": "expected_generation limits cpu jvm confirm_unlimited_cpu_contention", "ResourceUpdateAccepted": "command_id",
		"NodeSettings":          "disk_overallocation_percent memory_overallocation_percent reserved_shared_cores memory_reserve_mib",
		"NodeSettingsUpdate":    "disk_overallocation_percent memory_overallocation_percent reserved_shared_cores memory_reserve_mib",
		"PendingResourceUpdate": "command_id state error_type requested_at finished_at", "ServerCpu": "mode dedicated_cores core_indexes",
		"ServerExit": "reason exit_code occurred_at", "JvmPlan": "profile heap_mib active_processor_count transparent_huge_pages java_major profiles_version",
		"EffectiveStartup": "argv argv_truncated jvm cpuset observed_at", "AppliedContainer": "id started_at",
		"AppliedResources": "container cpu_mode memory_mib cpu_percent unlimited_cpu cpuset disk_mib unlimited_disk disk_quota_mode migration_phase quota_generation cpu_generation memory_generation config_hash update_open reported_at",
		"MigrationStatus":  "server_id phase progress_permille bytes_done bytes_total error_type updated_at",
		"ServerResources":  "sampled_at window_seconds cpu_usage_percent cpu_throttled_percent cpu_throttled_ms cpu_bursts memory_bytes memory_limit_bytes oom_kills disk_used_bytes disk_quota_bytes disk_state disk_source disk_measured_at cpu_burst",
		"NodeCheck":        "id status", "NodeCpuCore": "index logical_cpus server_id desired running contention_acknowledged",
		"NodeAllocation": "disk_allocated_bytes disk_allowed_bytes disk_used_bytes memory_allocated_mib memory_allowed_mib memory_reserve_mib memory_total_mib unlimited_disk_servers over_allowed",
	} {
		n := lookup(schemas, schema)
		if !slices.Equal(mappingKeys(lookup(n, "properties")), strings.Fields(fields)) {
			t.Errorf("%s properties", schema)
		}
		if err := checkEggObject(n, schema); err != nil {
			t.Error(err)
		}
	}
	for schema, fields := range map[string]string{
		"Server":              "generation restart_required restart_required_fields pending_resource_update applied_resources quota_repair_pending storage_migration heap_mib cpu bridge_address last_exit effective_startup resources",
		"Node":                "disk_quota_mode userland_proxy transparent_huge_pages cpu_burst_supported docker_data_root_separate servers_dir_separate legacy_volume_count checks cpu_cores usage settings migrations allocation",
		"ServerCreateRequest": "cpu jvm confirm_unlimited_cpu_contention", "ServerLimits": "unlimited", "AdminServer": "jvm", "EggDefinition": "runtime", "EggImage": "java_major",
	} {
		n := lookup(schemas, schema)
		for _, field := range strings.Fields(fields) {
			if lookup(lookup(n, "properties"), field) == nil || slices.Contains(names(lookup(n, "required")), field) {
				t.Errorf("%s.%s absent or required", schema, field)
			}
		}
	}
	for schema, field := range map[string]string{"Server": "running_resources", "NodeCpuCore": "running_server_id"} {
		if lookup(lookup(lookup(schemas, schema), "properties"), field) != nil {
			t.Errorf("obsolete %s.%s", schema, field)
		}
	}
	for _, c := range []struct{ schema, property, key, value string }{
		{"ServerLimits", "cpu_percent", "maximum", "6400"}, {"NodeSettings", "memory_reserve_mib", "minimum", "512"}, {"NodeSettings", "memory_reserve_mib", "maximum", "1048576"},
		{"NodeSettingsUpdate", "memory_reserve_mib", "minimum", "512"}, {"NodeSettingsUpdate", "memory_reserve_mib", "maximum", "1048576"},
		{"Node", "cpu_cores", "maxItems", "256"}, {"Node", "checks", "maxItems", "32"}, {"Node", "migrations", "maxItems", "100"},
		{"EffectiveStartup", "argv", "maxItems", "128"}, {"ServerJvmSettings", "extra_flags", "maxItems", "32"}, {"EggImage", "java_major", "minimum", "8"}, {"EggImage", "java_major", "maximum", "99"},
	} {
		n := lookup(lookup(lookup(lookup(schemas, c.schema), "properties"), c.property), c.key)
		if n == nil || n.Value != c.value {
			t.Errorf("%s.%s.%s", c.schema, c.property, c.key)
		}
	}
	for _, field := range []string{"disk_overallocation_percent", "memory_overallocation_percent", "reserved_shared_cores", "memory_reserve_mib"} {
		n := lookup(lookup(lookup(schemas, "NodeSettings"), "properties"), field)
		d := lookup(n, "description")
		if d == nil || !strings.Contains(strings.ToLower(d.Value), "daemon") {
			t.Errorf("missing enforcement for %s", field)
		}
	}
	state := lookup(lookup(lookup(lookup(schemas, "PendingResourceUpdate"), "properties"), "state"), "enum")
	if !slices.Equal(names(state), []string{"pending", "uncertain", "failed"}) {
		t.Error("uncertain absent")
	}
}

func TestResourceEnumsAndSets(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	for _, c := range []struct {
		schema, property, target string
		nullable                 bool
	}{
		{"Node", "disk_quota_mode", "DiskQuotaMode", true}, {"Node", "userland_proxy", "UserlandProxy", true}, {"Node", "transparent_huge_pages", "ThpMode", true},
		{"ServerResources", "disk_source", "DiskSource", true}, {"AppliedResources", "migration_phase", "MigrationPhase", true},
		{"MigrationStatus", "phase", "MigrationPhase", false}, {"AppliedResources", "disk_quota_mode", "DiskQuotaMode", false},
		{"ServerCpu", "mode", "CpuMode", false}, {"ServerCpuRequest", "mode", "CpuMode", false}, {"AppliedResources", "cpu_mode", "CpuMode", false},
	} {
		property := lookup(lookup(lookup(schemas, c.schema), "properties"), c.property)
		if c.nullable {
			branches := lookup(property, "oneOf")
			if branches == nil || len(branches.Content) != 2 || lookup(branches.Content[1], "type").Value != "null" {
				t.Fatalf("%s.%s is not nullable by oneOf", c.schema, c.property)
			}
			property = branches.Content[0]
		}
		if ref := lookup(property, "$ref"); ref == nil || ref.Value != "#/components/schemas/"+c.target {
			t.Errorf("%s.%s enum reference", c.schema, c.property)
		}
	}
	for _, c := range []struct{ schema, property string }{{"Server", "restart_required_fields"}, {"NodeCpuCore", "logical_cpus"}, {"ServerCpu", "core_indexes"}, {"EffectiveStartup", "cpuset"}, {"AppliedResources", "cpuset"}} {
		n := lookup(lookup(lookup(lookup(schemas, c.schema), "properties"), c.property), "uniqueItems")
		if n == nil || n.Value != "true" {
			t.Errorf("%s.%s is not a set", c.schema, c.property)
		}
	}
	for _, schema := range []string{"PendingResourceUpdate", "MigrationStatus"} {
		d := lookup(lookup(lookup(lookup(schemas, schema), "properties"), "error_type"), "description")
		if d == nil || d.Value != "Problem type URI (urn:halvo:problem:<code>) or null." {
			t.Errorf("%s.error_type description", schema)
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "panel.gen.go", contractText(t, "gen/openapi/panel.gen.go"), 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		decl, ok := n.(*ast.GenDecl)
		if !ok || decl.Tok != token.CONST {
			return true
		}
		for _, spec := range decl.Specs {
			for _, value := range spec.(*ast.ValueSpec).Values {
				if literal, ok := value.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					if decoded, err := strconv.Unquote(literal.Value); err == nil && decoded == "<nil>" {
						t.Errorf("generated enum constant equals <nil>")
					}
				}
			}
		}
		return true
	})
}

func TestSPEC0004NodeLink(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	for message, fields := range map[string]string{
		"AppliedResources": "server_id generation memory_bytes cpu_percent unlimited_cpu cpuset disk_bytes unlimited_disk container_running update_open cpu_mode container_id container_started_at quota_generation cpu_generation memory_generation config_hash disk_quota_mode migration_phase",
		// SPEC-0010 D46 adds field 11 (sftp_read_only, TestSPEC0010NodeLinkAmendment),
		// SPEC-0013 D28 field 14 (macvlan, TestSPEC0013NodeLinkNumbers).
		// SPEC-0014 D13 field 15 (pull_disabled, TestSPEC0014NodeLinkNumbers).
		"NodeSettings": "disk_overallocation_percent memory_overallocation_percent reserved_shared_cores memory_reserve_mib backup_upload_limit_kib backup_download_limit_kib backup_local_max_bytes container_access sftp_read_only protected_tuples settings_revision macvlan pull_disabled" + spec0012D58SettingsFieldNames + task0508NodeSettingsFieldNames + task0509NodeSettingsFieldNames + task0511NodeSettingsFieldNames + task0512NodeSettingsFieldNames + task0691NodeSettingsFieldNames,
		"CpuPlacement": "mode dedicated_cpus", "JvmSettings": "mode profile extra_flags java_major",
		"UpdateResources":       "server_id base_generation new_generation limits cpu jvm node_settings",
		"ResourceUpdateOutcome": "applied_live on_restart applied",
		// SPEC-0005 D60 adds field 6 (applied_port_set), SPEC-0011 D19 field
		// 7 (skipped_mounts).
		"StartOutcome":    "effective_argv argv_truncated jvm cpuset applied applied_port_set skipped_mounts",
		"MigrationStatus": "server_id phase progress_permille bytes_done bytes_total error_code updated_at",
		"ResourceReport":  "sampled_at epoch node servers migrations",
		// SPEC-0014 D57 fields 17–18 and 8–9 (TestSPEC0014NodeLinkNumbers).
		"ServerResources": "server_id window_seconds cpu_usage_permille cpu_throttled_permille cpu_throttled_us cpu_bursts memory_current_bytes memory_max_bytes oom_kills disk_used_bytes disk_quota_bytes disk_state disk_source disk_measured_at cpu_burst quota_repair_pending network_rx_bytes network_tx_bytes" + task0512ServerResourcesFieldNames,
		"NodeResources":   "cpu_pressure_avg10_permille cpu_pressure_avg60_permille memory_available_bytes data_capacity_bytes data_free_bytes data_committed_bytes reserve_monitor_tripped cpu_usage_permille memory_total_bytes" + task0512NodeResourcesFieldNames,
	} {
		m := file.Messages().ByName(protoreflect.Name(message))
		if m == nil {
			t.Fatalf("missing %s", message)
		}
		want := strings.Fields(fields)
		if !slices.Equal(fieldNames(m), want) {
			t.Errorf("%s fields", message)
		}
		for i, name := range want {
			f := m.Fields().ByName(protoreflect.Name(name))
			wantNumber := i + 1
			if message == "NodeSettings" && name == "container_access" {
				wantNumber = 10
			}
			// SPEC-0010 D42, D46: the v1.8 amendment.
			if message == "NodeSettings" && name == "sftp_read_only" {
				wantNumber = 11
			}
			if message == "NodeSettings" && name == "protected_tuples" {
				wantNumber = 12
			}
			// TASK-0174 / SPEC-0007 D67: the next node settings field.
			if message == "NodeSettings" && name == "settings_revision" {
				wantNumber = 13
			}
			// SPEC-0013 D28: the v1.9 amendment's macvlan pool.
			if message == "NodeSettings" && name == "macvlan" {
				wantNumber = 14
			}
			// SPEC-0014 D13 (coordinator msg_168f567408fe): pull_disabled.
			if message == "NodeSettings" && name == "pull_disabled" {
				wantNumber = 15
			}
			if message == "NodeSettings" && name == "panel_origins" {
				wantNumber = int(spec0012D58NodeSettingsHighest)
			}
			if message == "NodeSettings" && i >= 14 {
				wantNumber = i + 3 // 8 and 9 are reserved.
			}
			if f == nil || int(f.Number()) != wantNumber {
				t.Errorf("%s.%s number", message, name)
			}
		}
	}
	for message, fields := range map[string]map[string]int{
		"HelloRequest": {"applied_resources": 10, "migrations": 11}, "HelloResponse": {"node_settings": 9}, "GetServerResponse": {"node_settings": 2},
		"Command": {"update_resources": 15}, "CommandResult": {"start": 6, "resource_update": 7}, "ConnectRequest": {"resource_report": 5},
		"ServerSpec": {"runtime": 18, "cpu": 19, "jvm": 20}, "ServerLimits": {"unlimited_disk": 5, "unlimited_cpu": 6}, "ServerStateChanged": {"exit_reason": 8},
		"SystemInfo": {"disk_quota_mode": 8, "userland_proxy": 9, "transparent_huge_pages": 10, "cpu_cores": 11, "cpu_burst_supported": 12, "docker_data_root_separate": 13, "servers_dir_separate": 14, "checks": 15, "legacy_volume_count": 16},
	} {
		for name, number := range fields {
			f := file.Messages().ByName(protoreflect.Name(message)).Fields().ByName(protoreflect.Name(name))
			if f == nil || int(f.Number()) != number {
				t.Errorf("%s.%s", message, name)
			}
		}
	}
	for _, name := range []string{"DiskQuotaMode", "UserlandProxy", "ThpMode", "NodeCheckId", "CheckStatus", "EggRuntime", "CpuMode", "JvmMode", "ExitReason", "DiskState", "DiskSource", "CpuBurstState", "MigrationPhase", "ResourceField"} {
		e := file.Enums().ByName(protoreflect.Name(name))
		if e == nil || e.Values().Get(0).Number() != 0 || !strings.HasSuffix(string(e.Values().Get(0).Name()), "_UNSPECIFIED") {
			t.Errorf("%s has no UNSPECIFIED", name)
		}
	}
	if daemonv1.NodeCheckId_NODE_CHECK_ID_MEMORY != 7 || daemonv1.CpuBurstState_CPU_BURST_STATE_UNSUPPORTED != 3 {
		t.Error("memory/burst enum")
	}
}

func TestResourceVectorSplitAndValidation(t *testing.T) {
	contract, err := parseEggTexts(eggContractTexts(t))
	if err != nil {
		t.Fatal(err)
	}
	old, err := parseTemplateVectors(context.Background(), contract.Template, []byte(contractText(t, "tools/gen/testdata/spec0002-vectors.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if len(egg.Vectors()) != len(old) || len(egg.ResourceVectors()) != 9 {
		t.Fatal("D79 vector set sizes")
	}
	for i, v := range egg.Vectors() {
		if v.Name != old[i].Name || v.Template != old[i].Template || v.Output != old[i].Output || string(v.Error) != old[i].Error || !equalContext(v.Context, old[i]) {
			t.Errorf("old vector %s changed", v.Name)
		}
	}
	resource := egg.ResourceVectors()
	if egg.SplicePattern != "^JVM_OPTS$" || !reflect.DeepEqual(egg.Splices(), []egg.Splice{{Key: "JVM_OPTS", Location: "startup_element", RequiresRuntime: "jvm"}}) {
		t.Fatal("splice metadata differs")
	}
	for i, n := range []int{0, 1, 20, 1} {
		if len(resource[i+2].Elements) != n || resource[i+2].Elements == nil {
			t.Errorf("splice %d", i)
		}
	}
	if resource[5].Elements[0] != "-Dvalue={{server.id}}" {
		t.Error("splice flags rescanned")
	}
	resource[5].Elements[0] = "mutated"
	resource[5].Context.Splices["JVM_OPTS"][0] = "mutated"
	if egg.ResourceVectors()[5].Elements[0] == "mutated" || egg.ResourceVectors()[5].Context.Splices["JVM_OPTS"][0] == "mutated" {
		t.Error("ResourceVectors shares mutable data")
	}
}

// Pin the historical fixtures to integration/m1 at 7ecd41d: exact-shape
// historical tests cannot be weakened by silently editing their baseline.
func TestSPEC0003BaselineIntegrity(t *testing.T) {
	for file, want := range map[string]string{
		"openapi/panel.yaml":              "36b7d85e5bbbe902e7918f5d0ae12c74e68a79ac43ce0a812bd45a3d1d425a5f",
		"openapi/daemon.yaml":             "c6e16bc6a1344d96ac3de67ca8b987247d80ec0a9a4c11eb40889df8d5750eca",
		"halvo/daemon/v1/node_link.proto": "62713fa7c1f0aabd68d327012e52a1c4e286afbb979194a3c9a77a2db5ebeb4e",
		"errors.yaml":                     "90f3951d649ae80d86cb74e53a11a7cf5945a6523d9ee6264974576b504f2c9f",
		"permissions.yaml":                "5f0f3fadaa949ce3413157a58ad5fa3fd00cc2e14ede2f92b2d3f62bcba950bc",
	} {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, "tools/gen/breaking-spec0003/"+file)))); got != want {
			t.Errorf("baseline %s changed", file)
		}
	}
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, "tools/gen/testdata/spec0002-vectors.yaml")))); got != "450d040b5a2ebb4e068c6e45c3d327bb0c274eea03bb92603201a3e960562106" {
		t.Fatal("D79 baseline vectors changed")
	}
}

func TestResourceVectorRejectingFixtures(t *testing.T) {
	template, _ := eggContractTexts(t)
	for _, field := range []string{"location: startup_element", "location: config_value", "runtime: jvm", "runtime: ''"} {
		legacy := strings.Replace(fixtureVector, "  template:", "  "+field+"\n  template:", 1)
		if _, err := parseEggTexts(template, legacy); err == nil || !strings.Contains(err.Error(), "require spec SPEC-0004") {
			t.Fatalf("legacy metadata %s: %v", field, err)
		}
	}
	base := "- name: splice\n  spec: SPEC-0004\n  location: startup_element\n  runtime: jvm\n  template: '{{JVM_OPTS}}'\n  context: {splices: {JVM_OPTS: ['-Dflag=x']}}\n  expect: {elements: ['-Dflag=x']}\n"
	for _, c := range []struct{ name, old, new string }{
		{"unknown spec", "SPEC-0004", "SPEC-0005"}, {"invalid location", "startup_element", "environment"}, {"invalid runtime", "runtime: jvm", "runtime: other"},
		{"config splice", "startup_element", "config_value"}, {"no runtime", "  runtime: jvm\n", ""}, {"long element", "template: '{{JVM_OPTS}}'", "template: '-x{{JVM_OPTS}}'"},
		{"unknown context", "splices: {JVM_OPTS:", "splices: {OTHER:"}, {"unknown section", "splices:", "secrets:"},
		{"output instead", "expect: {elements: ['-Dflag=x']}", "expect: {output: ''}"}, {"two expectations", "expect: {elements: ['-Dflag=x']}", "expect: {elements: [], error: unknown_key}"},
		{"wrong elements", "expect: {elements: ['-Dflag=x']}", "expect: {elements: ['-Dother=x']}"}, {"element type", "elements: ['-Dflag=x']", "elements: [1]"},
		{"missing elements marker", "  spec: SPEC-0004\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := parseEggTexts(template, strings.Replace(base, c.old, c.new, 1)); err == nil {
				t.Fatal("accepted invalid resource vector")
			}
		})
	}
	for _, c := range []struct{ old, new string }{
		{"splice_pattern: ^JVM_OPTS$", "splice_pattern: .*"}, {"key: JVM_OPTS", "key: OTHER"}, {"location: startup_element", "location: config_value"}, {"requires_runtime: jvm", "requires_runtime: other"},
		{"  - {key: JVM_OPTS, location: startup_element, requires_runtime: jvm}", "  - {key: JVM_OPTS, location: startup_element, requires_runtime: jvm}\n  - {key: JVM_OPTS, location: startup_element, requires_runtime: jvm}"},
	} {
		if _, err := parseEggTexts(strings.Replace(template, c.old, c.new, 1), base); err == nil {
			t.Fatalf("accepted invalid splice contract %s", c.new)
		}
	}
}

func TestSpliceTSRenderingUsesContractMetadata(t *testing.T) {
	contract, err := parseEggTexts(eggContractTexts(t))
	if err != nil {
		t.Fatal(err)
	}
	contract.Template.Splices = []templateSplice{{Key: "TEST_OPTS", Location: "test_location", RequiresRuntime: "test_runtime"}}
	source := string(renderEggTS(contract))
	for _, part := range []string{`key: "TEST_OPTS"`, `location: "test_location"`, `requiresRuntime: "test_runtime"`} {
		if !strings.Contains(source, part) {
			t.Errorf("TS splice metadata missing %s", part)
		}
	}
	if strings.Contains(source, `{ key: "JVM_OPTS"`) {
		t.Fatal("TS splice metadata is hard-coded")
	}
}
