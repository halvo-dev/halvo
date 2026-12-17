package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var spec0007Manifest = func() []spec0006Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0007-operations.json")
	if err != nil {
		panic(err)
	}
	var ops []spec0006Operation
	if err := json.Unmarshal([]byte(text), &ops); err != nil {
		panic(err)
	}
	return ops
}()

var spec0007Operations = func() map[string]spec0002Operation {
	out := map[string]spec0002Operation{}
	for _, o := range spec0007Manifest {
		out[o.ID] = spec0002Operation{o.Method, o.Path, o.Permission, o.Errors}
	}
	return out
}()

var spec0007ErrorStatuses = map[apierrors.Code]int{
	"database_cleanup_failed": 500, "database_host_changed": 409, "database_host_unsupported": 422,
	"container_access_protected": 422, "console_write_uncertain": 502,
	"schedule_limit_reached": 409, "schedule_task_limit_reached": 409, "schedule_running": 409,
	"schedule_authority_lost": 403, "schedule_step_timeout": 504, "cron_invalid": 422,
	"database_limit_reached": 409, "database_host_unavailable": 503,
	"database_host_unreachable": 422, "database_host_in_use": 409, "database_busy": 409,
}

var spec0007PermissionKeys = []permissions.Permission{
	"server.schedules.read", "server.schedules.create", "server.schedules.update", "server.schedules.delete",
	"server.databases.read", "server.databases.create", "server.databases.update", "server.databases.delete", "server.databases.view_password",
	"admin.database_hosts.manage", "admin.servers.databases",
}

// AC: SPEC-0007 AC-01
func TestSPEC0007OperationsAndCatalogs(t *testing.T) {
	if len(spec0007Manifest) != 31 || len(spec0007Operations) != 31 || len(spec0007ErrorStatuses) != 16 || len(spec0007PermissionKeys) != 11 {
		t.Fatal("incorrect SPEC-0007 delta counts")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, o := range spec0007Manifest {
		rules := permissions.OperationRules(o.ID)
		codes, ok := apierrors.OperationErrors(o.ID)
		wantCodes := withSpec0009Errors(o.ID, o.Errors)
		if o.ID == "createSchedule" || o.ID == "updateSchedule" {
			wantCodes = sortedCodes(append(slices.Clone(wantCodes), apierrors.ScheduleTaskLimitReached)...)
		}
		if len(rules) != 1 || !rules[0].Authenticated || rules[0].Method != o.Method || rules[0].Path != o.Path || rules[0].Permission != withSpec0010Permission(o.ID, o.Permission) || rules[0].None != (o.Permission == "") || !ok || !slices.Equal(codes, wantCodes) {
			t.Errorf("%s: rules=%+v errors=%v", o.ID, rules, codes)
		}
		op := operationNode(t, paths, o.ID)
		if !strings.Contains(lookup(op, "description").Value, o.Owner) {
			t.Errorf("%s has no implementation owner", o.ID)
		}
		success := lookup(lookup(op, "responses"), fmt.Sprint(o.Status))
		if success == nil {
			t.Fatalf("%s: missing success %d", o.ID, o.Status)
		}
		for _, c := range []struct {
			node *yaml.Node
			want string
		}{
			{lookup(op, "requestBody"), o.Request}, {success, o.Response},
		} {
			content := lookup(lookup(lookup(c.node, "content"), "application/json"), "schema")
			if c.want != "" && (lookup(content, "$ref") == nil || lookup(content, "$ref").Value != componentPrefix+c.want) {
				t.Errorf("%s: schema must be %s", o.ID, c.want)
			}
			if c.want == "" && content != nil {
				t.Errorf("%s: unexpected body", o.ID)
			}
		}
	}
	for code, status := range spec0007ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) {
			t.Errorf("%s: %+v", code, d)
		}
	}
	for _, key := range spec0007PermissionKeys {
		d, ok := permissions.Describe(key)
		if !ok || d.DescriptionEN == "" || d.DescriptionDE == "" || slices.Contains(d.GrantableTo, "subuser") != strings.HasPrefix(string(key), "server.") {
			t.Errorf("%s: %+v", key, d)
		}
	}
	d, _ := permissions.Describe("server.databases.view_password")
	if d.DescriptionEN != "See database passwords." || d.DescriptionDE != "Datenbankpasswörter ansehen." {
		t.Fatal("password permission text drift")
	}
	for _, id := range []string{"createSchedule", "updateSchedule", "createScheduleTask", "updateScheduleTask", "deleteScheduleTask", "executeSchedule"} {
		text := lookup(operationNode(t, paths, id), "description").Value
		for _, p := range []string{"server.power.start", "server.power.stop", "server.power.restart", "server.console.command", "server.backups.create"} {
			if !strings.Contains(text, p) {
				t.Errorf("%s omits per-task permission %s", id, p)
			}
		}
	}
}

// AC: SPEC-0007 AC-01
// AC: SPEC-0007 AC-26
func TestSPEC0007SchemasAndBounds(t *testing.T) {
	s := componentSchemas(t, "contracts/openapi/panel.yaml")
	property := func(schema, field string) *yaml.Node { return lookup(lookup(lookup(s, schema), "properties"), field) }
	problemType := lookup(s, "NullableProblemType")
	if limit := lookup(problemType, "maxLength"); limit == nil || limit.Value != "191" {
		t.Fatal("nullable problem URNs must be bounded to 191 characters")
	}
	if !slices.Equal(names(lookup(problemType, "type")), []string{"string", "null"}) || lookup(problemType, "pattern") == nil || lookup(problemType, "pattern").Value != "^urn:halvo:problem:[a-z][a-z0-9_]*$" {
		t.Fatal("nullable problem type must be a catalog URN, not a bare code")
	}
	for _, c := range []struct{ schema, field string }{
		{"Database", "error_type"}, {"DatabaseOperation", "error_type"},
		{"DatabaseHostTestResult", "error_type"}, {"ScheduleRunStep", "error_type"},
		{"OrphanedDatabase", "last_error_type"},
	} {
		if r := lookup(property(c.schema, c.field), "$ref"); r == nil || r.Value != componentPrefix+"NullableProblemType" {
			t.Errorf("%s.%s must share the bounded nullable URN component", c.schema, c.field)
		}
	}
	paused := lookup(s, "SchedulePausedReason")
	if limit := lookup(paused, "maxLength"); limit == nil || limit.Value != "64" || !slices.Equal(names(lookup(paused, "enum")), []string{"schedule_authority_lost"}) {
		t.Fatal("paused reasons must be the spec-defined ASCII enum, bounded to 64 bytes")
	}
	variants := lookup(property("Schedule", "paused_reason"), "oneOf")
	if variants == nil || len(variants.Content) != 2 || lookup(variants.Content[0], "$ref").Value != componentPrefix+"SchedulePausedReason" || lookup(variants.Content[1], "type").Value != "null" {
		t.Fatal("paused_reason must allow its bounded reason or null")
	}
	for _, c := range []struct{ schema, field, keyword, value string }{
		{"ScheduleCreate", "name", "minLength", "1"}, {"ScheduleCreate", "name", "maxLength", "191"},
		{"ScheduleCreate", "tasks", "maxItems", "10"}, {"ScheduleUpdate", "tasks", "maxItems", "10"}, {"Schedule", "tasks", "maxItems", "10"},
		{"Task", "sequence", "minimum", "1"}, {"Task", "sequence", "maximum", "10"},
		{"TaskCreate", "offset_seconds", "minimum", "0"}, {"TaskCreate", "offset_seconds", "maximum", "900"},
		{"TaskUpdate", "offset_seconds", "maximum", "900"}, {"TaskBackupOptions", "ignored", "maxItems", "1000"},
		{"ScheduleList", "data", "maxItems", "20"}, {"ScheduleRunList", "data", "maxItems", "50"},
		{"ScheduleRun", "steps", "maxItems", "10"}, {"DatabaseHostCreate", "container_access", "maxItems", "16"},
		{"DatabaseHostUpdate", "container_access", "maxItems", "16"}, {"DatabaseHost", "container_access", "maxItems", "16"},
		{"DatabaseCreate", "name", "maxLength", "48"}, {"DatabaseCreate", "remote", "maxLength", "255"},
		{"DatabaseCreate", "max_connections", "maximum", "1000"}, {"DatabaseContainerAccess", "port", "minimum", "1"},
		{"DatabaseContainerAccess", "port", "maximum", "65535"}, {"DatabaseOperation", "attempt", "maximum", "1000"},
		{"CronPreview", "next", "minItems", "5"}, {"CronPreview", "next", "maxItems", "5"},
		{"OrphanedDatabaseList", "data", "maxItems", "100"}, {"ServerCreateRequest", "database_limit", "maximum", "100"},
		{"FeatureLimitsUpdate", "database_limit", "maximum", "100"}, {"Server", "database_limit", "maximum", "100"},
		{"Server", "schedule_count", "maximum", "20"},
	} {
		v := lookup(property(c.schema, c.field), c.keyword)
		if v == nil || v.Value != c.value {
			t.Errorf("%s.%s.%s != %s", c.schema, c.field, c.keyword, c.value)
		}
	}
	for schema, max := range map[string]string{"ScheduleCron": "640", "ScheduleTimezone": "64", "ConsoleCommandLine": "1024"} {
		if v := lookup(lookup(s, schema), "maxLength"); v == nil || v.Value != max {
			t.Errorf("%s maxLength != %s", schema, max)
		}
	}
	for _, c := range []struct{ schema, field, values string }{
		{"DatabaseOperation", "kind", "create rotate delete"},
		{"DatabaseOperation", "state", "pending running unknown succeeded failed canceled"},
		{"DatabaseOperation", "phase", "none user_created schema_created granted verified altered revoked user_dropped schema_dropped"},
	} {
		if !slices.Equal(names(lookup(property(c.schema, c.field), "enum")), strings.Fields(c.values)) {
			t.Errorf("%s.%s enum drift", c.schema, c.field)
		}
	}
	if !slices.Contains(names(lookup(lookup(s, "DatabaseState"), "enum")), "orphaned") {
		t.Fatal("database orphaned state missing")
	}
	for name, prefix := range map[string]ids.Prefix{"ScheduleID": ids.Schedule, "TaskID": ids.Task, "ScheduleRunID": ids.ScheduleRun, "DatabaseHostID": ids.DatabaseHost, "DatabaseID": ids.Database, "DatabaseOperationID": ids.DatabaseOperation} {
		pattern := lookup(lookup(s, name), "pattern")
		if pattern == nil || pattern.Value != "^"+string(prefix)+"_[0-9a-z]{26}$" || !regexp.MustCompile(pattern.Value).MatchString(ids.New(prefix)) {
			t.Errorf("%s prefix drift", name)
		}
	}
	// Closed, disjoint payload branches reject extra/mixed action fields.
	branches := lookup(lookup(s, "TaskPayload"), "oneOf")
	if branches == nil || len(branches.Content) != 4 {
		t.Fatal("TaskPayload must be oneOf four actions")
	}
	for i, field := range []string{"power", "command", "backup", "delete_files"} {
		name := strings.TrimPrefix(lookup(branches.Content[i], "$ref").Value, componentPrefix)
		closedObject(t, s, name, field, field)
	}
	for _, name := range []string{"Task", "TaskCreate"} {
		if v := lookup(lookup(s, name), "oneOf"); v == nil || len(v.Content) != 4 {
			t.Errorf("%s action/payload correlation missing", name)
		}
	}
	command := regexp.MustCompile(lookup(lookup(s, "ConsoleCommandLine"), "pattern").Value)
	for _, text := range []string{"say hello", "say Grüße"} {
		if !command.MatchString(text) {
			t.Errorf("valid command rejected: %q", text)
		}
	}
	for _, text := range []string{"", "say a\nb", "say a\rb", "a\x00b", "a\tb", "a\u0085b"} {
		if command.MatchString(text) {
			t.Errorf("control/empty command accepted: %q", text)
		}
	}
	namePattern := regexp.MustCompile(lookup(property("DatabaseCreate", "name"), "pattern").Value)
	for _, bad := range []string{"%", "UPPER", "a-b", "a`b", "a/b", "a\\b"} {
		if namePattern.MatchString(bad) {
			t.Errorf("database name accepted: %q", bad)
		}
	}
	remotePattern := regexp.MustCompile(lookup(property("DatabaseCreate", "remote"), "pattern").Value)
	for _, value := range []string{"%", "192.0.2.1", "2001:db8::1", "192.0.2.0/24", "192.0.2.0/255.255.255.0"} {
		if !remotePattern.MatchString(value) {
			t.Errorf("valid remote rejected: %q", value)
		}
	}
	for _, value := range []string{"192.0.2.%", "f%", "db.example", "x; DROP USER"} {
		if remotePattern.MatchString(value) {
			t.Errorf("unsafe remote accepted: %q", value)
		}
	}
	if !namePattern.MatchString("game_1") {
		t.Fatal("valid database name rejected")
	}
	for _, name := range []string{"ScheduleUpdate", "TaskUpdate", "DatabaseHostUpdate"} {
		if len(names(lookup(lookup(s, name), "required"))) != 0 {
			t.Errorf("%s is not partial", name)
		}
	}
}

func TestSPEC0007CrossReviewDecisions(t *testing.T) {
	doc := loadPanel(t, "contracts/openapi/panel.yaml")
	paths, schemas := lookup(doc, "paths"), lookup(lookup(doc, "components"), "schemas")
	requireText := func(node *yaml.Node, fragments ...string) {
		t.Helper()
		description := lookup(node, "description")
		for _, fragment := range fragments {
			if description == nil || !strings.Contains(description.Value, fragment) {
				t.Errorf("missing normative description: %s", fragment)
			}
		}
	}
	for _, id := range []string{"createSchedule", "updateSchedule", "createScheduleTask", "updateScheduleTask", "deleteScheduleTask"} {
		requireText(operationNode(t, paths, id), "every task in the resulting task set", "403 forbidden and nothing is stored", "no authority transfer")
	}
	requireText(operationNode(t, paths, "executeSchedule"), "server.schedules.update", "every task in the current task set", "403 forbidden and no run row", "schedule's existing authority")
	for _, id := range []string{"createDatabase", "createAdminDatabase", "createScheduleTask", "updateScheduleTask"} {
		codes, _ := apierrors.OperationErrors(id)
		if !slices.Contains(codes, apierrors.Conflict) {
			t.Errorf("%s must declare 409 conflict", id)
		}
		requireText(operationNode(t, paths, id), "409 conflict")
	}
	for _, name := range []string{"ScheduleCreate", "ScheduleUpdate"} {
		requireText(lookup(schemas, name), "422 validation_failed", "/tasks/<i>/sequence")
	}
	props := func(name string) *yaml.Node { return lookup(lookup(schemas, name), "properties") }
	for _, name := range []string{"DatabaseHostCreate", "DatabaseHostUpdate", "DatabaseHost"} {
		requireText(lookup(props(name), "container_access"), "16 entries per node across all hosts", "/container_access", "node_id must belong to node_ids", "no allowance-acknowledgement field")
		if unique := lookup(lookup(props(name), "node_ids"), "uniqueItems"); unique == nil || unique.Value != "true" {
			t.Errorf("%s node_ids must be a set", name)
		}
	}
	for _, name := range []string{"DatabaseHostCreate", "DatabaseHostUpdate"} {
		ca := lookup(lookup(props(name), "ca_pem"), "oneOf")
		if ca == nil || len(ca.Content) != 2 || lookup(ca.Content[0], "minLength").Value != "1" || lookup(ca.Content[1], "type").Value != "null" {
			t.Errorf("%s CA must be nonempty or null", name)
		}
		requireText(lookup(props(name), "ca_pem"), "system roots", "empty string is invalid")
		requireText(lookup(props(name), "admin_user"), "admin_user or admin_password", "pinned pair", "retain both values")
	}
	requireText(lookup(props("DatabaseHostUpdate"), "max_databases"), "Absent keeps", "null means unbounded")
	requireText(lookup(props("DatabaseHostUpdate"), "ca_pem"), "Absent keeps", "null removes")
	requireText(lookup(props("FeatureLimitsUpdate"), "database_limit"), "Absent keeps", "null is invalid", "zero disables")
	requireText(lookup(schemas, "ScheduleRun"), "command_expired -> failed", "command_lost -> uncertain", "Hello proves it never journaled", "never replay")
	for _, id := range []string{"getDatabasePassword", "rotateDatabasePassword", "rotateAdminDatabasePassword"} {
		requireText(operationNode(t, paths, id), "requires ready", "failed, orphaned", "409 database_busy", "404 for detached orphaned")
	}
	for _, id := range []string{"deleteDatabase", "deleteAdminDatabase"} {
		requireText(operationNode(t, paths, id), "ready or failed", "pending or unknown", "409 database_busy", "orphan cleanup/forget")
	}
	pattern := regexp.MustCompile(lookup(lookup(schemas, "NullableProblemType"), "pattern").Value)
	if !pattern.MatchString("urn:halvo:problem:database_host_unreachable") || pattern.MatchString("database_host_unreachable") || pattern.MatchString("urn:halvo:problem:bad\nvalue") {
		t.Fatal("problem type pattern must distinguish URNs from bare/unsafe values")
	}
}

func TestAttackSPEC0007ResponseSecrets(t *testing.T) {
	doc := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas := lookup(lookup(doc, "components"), "schemas")
	for _, name := range []string{"DatabaseHostCreate", "DatabaseHostUpdate"} {
		p := lookup(lookup(lookup(schemas, name), "properties"), "admin_password")
		if lookup(p, "writeOnly") == nil || lookup(p, "writeOnly").Value != "true" || !strings.Contains(lookup(p, "description").Value, "Secret") {
			t.Errorf("%s password must be documented secret/write-only", name)
		}
	}
	var walk func(*yaml.Node, bool, map[string]bool)
	walk = func(n *yaml.Node, allowPassword bool, seen map[string]bool) {
		if n == nil {
			return
		}
		if r := lookup(n, "$ref"); r != nil {
			if name, ok := strings.CutPrefix(r.Value, componentPrefix); ok && !seen[name] {
				seen[name] = true
				walk(lookup(schemas, name), allowPassword, seen)
			}
		}
		if props := lookup(n, "properties"); props != nil {
			for _, name := range keysOf(props) {
				if name == "admin_password" || name == "pending_password" || name == "host_credential_version" || (name == "password" && !allowPassword) {
					t.Errorf("response exposes %s", name)
				}
			}
		}
		for _, child := range n.Content {
			walk(child, allowPassword, seen)
		}
	}
	for id := range spec0007Operations {
		op := operationNode(t, lookup(doc, "paths"), id)
		walk(lookup(op, "responses"), id == "getDatabasePassword", map[string]bool{})
	}
}

// AC: SPEC-0007 AC-01
func TestSPEC0007NodeLinkNumbersAndUncertainRoundTrip(t *testing.T) {
	fd := daemonv1.File_halvo_daemon_v1_node_link_proto
	for msg, fields := range map[string]map[string]protoreflect.FieldNumber{
		"Command": {"send_console_command": 25}, "CommandResult": {"console": 12},
		"NodeSettings":       {"container_access": 10, "protected_tuples": 12},
		"SendConsoleCommand": {"server_id": 1, "command": 2, "idempotency_key": 3},
		"ContainerAccess":    {"address": 1, "port": 2}, "ProtectedTuple": {"address": 1, "port": 2},
		"ConsoleCommandOutcome": {"state": 1, "bytes_written": 2},
		"RestoreOutcome":        {"skipped_absolute_symlinks": 4, "skipped_sample": 5},
	} {
		m := fd.Messages().ByName(protoreflect.Name(msg))
		for field, number := range fields {
			f := m.Fields().ByName(protoreflect.Name(field))
			if f == nil || f.Number() != number {
				t.Errorf("%s.%s != %d", msg, field, number)
			}
		}
	}
	// Field 11 is SPEC-0010's sftp_read_only (D42, D46), nothing of this spec.
	if f := fd.Messages().ByName("NodeSettings").Fields().ByNumber(11); f != nil && (f.Name() != "sftp_read_only" || f.Kind() != protoreflect.BoolKind) {
		t.Fatal("NodeSettings field 11 belongs to SPEC-0010's sftp_read_only, not this spec")
	}
	for msg, numbers := range map[string][]protoreflect.FieldNumber{"NodeSettings": {8, 9}} {
		for _, number := range numbers {
			if fd.Messages().ByName(protoreflect.Name(msg)).Fields().ByNumber(number) != nil {
				t.Errorf("%s.%d must remain free", msg, number)
			}
		}
	}
	for i, name := range []string{"CONSOLE_WRITE_STATE_UNSPECIFIED", "CONSOLE_WRITE_STATE_WRITTEN", "CONSOLE_WRITE_STATE_NOT_WRITTEN", "CONSOLE_WRITE_STATE_UNCERTAIN"} {
		v := fd.Enums().ByName("ConsoleWriteState").Values().ByName(protoreflect.Name(name))
		if v == nil || int(v.Number()) != i {
			t.Errorf("%s enum number", name)
		}
	}
	before := &daemonv1.CommandStatus{Result: &daemonv1.CommandResult{CommandId: ids.New(ids.Command), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, ErrorCode: string(apierrors.ConsoleWriteUncertain), Console: &daemonv1.ConsoleCommandOutcome{State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN, BytesWritten: 3}}}
	data, err := proto.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	after := new(daemonv1.CommandStatus)
	if err := proto.Unmarshal(data, after); err != nil || !proto.Equal(before, after) {
		t.Fatalf("Hello status outcome lost: %v", err)
	}
	// The coordinator refined D52 during TASK-0061 on 2026-11-24: no
	// prose-only error aliases; every console result uses the frozen catalog.
	for _, code := range []apierrors.Code{apierrors.ServerNotRunning, apierrors.ValidationFailed, apierrors.NotFound, apierrors.ConsoleWriteUncertain} {
		if _, ok := apierrors.Describe(code); !ok {
			t.Errorf("console result code is not cataloged: %s", code)
		}
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, doc := range []string{"SPEC-0007 D25 introduced v1.6", "SPEC-0008 D28 requires v1.7", "<= 1024 bytes", "<= 16;", "<= 64;", "absent refuses all container_access", "timeout after first byte", "server_not_running, validation_failed (invalid command), or not_found"} {
		if !strings.Contains(text, doc) {
			t.Errorf("missing wire requirement: %s", doc)
		}
	}
}

func TestAttackSPEC0007FrozenBaseline(t *testing.T) {
	// Byte hashes pin the complete integration/spec0007 base (6112d528), including D112.
	for file, want := range spec0006BaselineHashes {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0006Baseline+"/"+file)))); got != want {
			t.Errorf("SPEC-0006 baseline %s changed", file)
		}
	}
	base, err := loadBaseline(realInputs(t).spec0006)
	if err != nil {
		t.Fatal(err)
	}
	current, err := loadBaseline(baselineInputs{strings.NewReader(contractText(t, "contracts/openapi/panel.yaml")), strings.NewReader(contractText(t, "contracts/errors.yaml")), strings.NewReader(contractText(t, "contracts/permissions.yaml"))})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkAdditive(base, current); err != nil {
		t.Fatal(err)
	}
	current.operations[firstBaselineOperation(t, base, current)].Permission = "server.schedules.read"
	if checkAdditive(base, current) == nil {
		t.Fatal("frozen permission mutation accepted")
	}
}

var spec0006BaselineHashes = map[string]string{
	"errors.yaml":                     "7428ad65098c9d59ca9769cedf9f78efe0b8f8a09cbab8f7652b8954c226915c",
	"halvo/daemon/v1/node_link.proto": "23bad6063fc92bd05db1ffb80f5986a7283ac26866078c156178df76392ed335",
	"openapi/daemon.yaml":             "ce45e982a33c90806536fbde97b1f8115ea98542fc64de343bd4997dd714439a",
	"openapi/panel.yaml":              "ed6ecdcb63263f3a56d6b01d1d27c5d88db1d41963e7d8c3f070289ddba68807",
	"permissions.yaml":                "241eea66c06a6f473809fbc872f2d334d6178413c672ebad8ad44977968e412a",
}
