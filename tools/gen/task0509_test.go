package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
)

var task0509PermissionKeys = []permissions.Permission{
	"admin.nodes.power",
	"admin.users.api_keys_delete",
	"admin.users.api_keys_read",
	"admin.users.identity_unlink",
	"admin.users.password_reset",
	"admin.users.preferences",
	"admin.users.servers_suspension",
	"admin.users.ssh_keys_delete",
	"admin.users.ssh_keys_read",
}
var task0509Operations = []spec0011Operation{
	{ID: "bulkUpdateNodeAllocationIP", Method: "PATCH", Path: "/api/application/nodes/{node_id}/allocations/ip", Authenticated: true, Permission: "admin.nodes.manage"},
	{ID: "deleteAdminUserApiKey", Method: "DELETE", Path: "/api/application/users/{user_id}/api-keys/{key_id}", Authenticated: true, Permission: "admin.users.api_keys_delete"},
	{ID: "deleteAdminUserSshKey", Method: "DELETE", Path: "/api/application/users/{user_id}/ssh-keys/{ssh_key_id}", Authenticated: true, Permission: "admin.users.ssh_keys_delete"},
	{ID: "deleteAllServerBackups", Method: "DELETE", Path: "/api/client/servers/{server_id}/backups", Authenticated: true, Permission: "server.backups.delete", Transfer: transferConflict},
	{ID: "exportSchedule", Method: "GET", Path: "/api/client/servers/{server_id}/schedules/{schedule_id}/export", Authenticated: true, Permission: "server.schedules.read"},
	{ID: "getAdminServerByExternalID", Method: "GET", Path: "/api/application/servers/by-external-id/{external_id}/lookup", Authenticated: true, Permission: "admin.servers.read"},
	{ID: "getAdminUserByExternalID", Method: "GET", Path: "/api/application/users/by-external-id/{external_id}/lookup", Authenticated: true, Permission: "admin.users.read"},
	{ID: "importSchedule", Method: "POST", Path: "/api/client/servers/{server_id}/schedules/import", Authenticated: true, Permission: "server.schedules.create", Transfer: transferConflict},
	{ID: "listAdminUserApiKeys", Method: "GET", Path: "/api/application/users/{user_id}/api-keys", Authenticated: true, Permission: "admin.users.api_keys_read"},
	{ID: "listAdminUserSshKeys", Method: "GET", Path: "/api/application/users/{user_id}/ssh-keys", Authenticated: true, Permission: "admin.users.ssh_keys_read"},
	{ID: "listDatabaseHostDatabases", Method: "GET", Path: "/api/application/database-hosts/{host_id}/databases", Authenticated: true, Permission: "admin.database_hosts.read"},
	{ID: "listDeployableNodes", Method: "GET", Path: "/api/application/nodes/deployable", Authenticated: true, Permission: "admin.nodes.read"},
	{ID: "sendAdminUserPasswordReset", Method: "POST", Path: "/api/application/users/{user_id}/password-reset", Authenticated: true, Permission: "admin.users.password_reset"},
	{ID: "sendNodePowerAction", Method: "POST", Path: "/api/application/nodes/{node_id}/power", Authenticated: true, Permission: "admin.nodes.power", Transfer: transferConflict},
	{ID: "setAdminUserServersSuspension", Method: "PUT", Path: "/api/application/users/{user_id}/servers/suspension", Authenticated: true, Permission: "admin.users.servers_suspension", Transfer: transferConflict},
	{ID: "unlinkAdminUserIdentity", Method: "DELETE", Path: "/api/application/users/{user_id}/identities/{idp_id}", Authenticated: true, Permission: "admin.users.identity_unlink"},
	{ID: "updateAdminUserPreferences", Method: "PATCH", Path: "/api/application/users/{user_id}/preferences", Authenticated: true, Permission: "admin.users.preferences"},
}

const task0509NodeSettingsFieldNames = " upload_limit_mib sftp_max_sessions_per_user_server sftp_max_authenticating_connections_per_ip sftp_key_only"
const task0509NodeSettingsFieldCount = 4
const task0509SettingCount = 10

// Task: TASK-0509 AC-02 AC-03 AC-04 AC-05
func TestTASK0509Operations(t *testing.T) {
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	sudo := []string{"deleteAdminUserApiKey", "deleteAdminUserSshKey", "unlinkAdminUserIdentity", "sendAdminUserPasswordReset", "setAdminUserServersSuspension"}
	sessionReads := []string{"listAdminUserApiKeys", "listAdminUserSshKeys"}
	for _, entry := range task0509Operations {
		t.Run(entry.ID, func(t *testing.T) {
			op := lookup(lookup(paths, entry.Path), strings.ToLower(entry.Method))
			requireTask0509Value(t, op, "operationId", entry.ID)
			requireTask0509Value(t, op, "x-halvo-permission", string(entry.Permission))
			access := "application"
			switch {
			case slices.Contains(sudo, entry.ID):
				access = "account_mutation"
				requireTask0509Value(t, op, "x-halvo-dominance", "true")
			case slices.Contains(sessionReads, entry.ID):
				access = "account_read"
			case strings.HasPrefix(entry.Path, "/api/client/"):
				access = "client"
			}
			requireTask0509Value(t, op, "x-halvo-access", access)
			security := lookup(op, "security")
			if security == nil || len(security.Content) == 0 || lookup(security.Content[0], "session") == nil {
				t.Fatal("session authentication is missing")
			}
			if (access == "account_read" || access == "account_mutation") && len(security.Content) != 1 {
				t.Error("account administration route allows another credential class")
			}
			codes, _ := apierrors.OperationErrors(entry.ID)
			if !slices.Contains(codes, apierrors.NotImplemented) || !slices.Contains(codes, apierrors.Forbidden) ||
				(access == "account_mutation" && !slices.Contains(codes, apierrors.SudoRequired)) {
				t.Errorf("wrong error set %v", codes)
			}
		})
	}
	for _, key := range task0509PermissionKeys {
		d, ok := permissions.Describe(key)
		if !ok || d.DescriptionEN == "" || d.DescriptionDE == "" || strings.Contains(d.DescriptionDE, "Sie") || d.Scope != permissions.AdminScope {
			t.Errorf("permission %s: %+v", key, d)
		}
	}
}

// Task: TASK-0509 AC-03
func TestTASK0509NativeMuxRegistration(t *testing.T) {
	// ServeMux refuses intersecting method patterns during registration.
	// The full generated router includes external lookups and all legacy subroutes.
	_ = openapi.Handler(nil)
}

func requireTask0509Value(t *testing.T, item *yaml.Node, key, want string) {
	t.Helper()
	if got := lookup(item, key); got == nil || got.Value != want {
		t.Errorf("%s = %v, want %s", key, got, want)
	}
}

// Task: TASK-0509 AC-01 AC-04
func TestTASK0509PanelShapes(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	for _, row := range []struct {
		schemas, field, key, value string
	}{
		{"AdminUser AdminUserCreate AdminUserUpdate", "external_id", "maxLength", "64"},
		{"AdminUser AdminUserCreate AdminUserUpdate", "external_id", "pattern", "^[.]*[A-Za-z0-9_:-][A-Za-z0-9._:-]*$"},
		{"AdminUser AdminUserCreate AdminUserUpdate Account", "first_name", "maxLength", "64"},
		{"AdminUser AdminUserCreate AdminUserUpdate Account", "last_name", "maxLength", "64"},
		{"AdminUser AdminUserCreate AdminUserUpdate Account", "is_managed_externally", "type", "boolean"},
		{"AdminUser AdminUserPreferencesUpdate", "timezone", "$ref", componentPrefix + "ScheduleTimezone"},
		{"Node NodeCreateRequest NodeSettingsUpdate", "description", "maxLength", "500"},
		{"Node NodeCreateRequest NodeSettingsUpdate", "public", "type", "boolean"},
		{"Node NodeCreateRequest NodeSettingsUpdate", "sftp_alias", "maxLength", "253"},
		{"Node NodeCreateRequest NodeSettingsUpdate", "cpu_capacity_percent", "maximum", "25600"},
		{"Node NodeCreateRequest NodeSettingsUpdate", "cpu_overallocation_percent", "maximum", "1000"},
		{"Allocation ServerAllocation AllocationRef AllocationUpdateRequest", "show_port", "type", "boolean"},
		{"Allocation ServerAllocation AllocationRef AllocationUpdateRequest", "is_locked", "type", "boolean"},
		{"AllocationBulkIPUpdate", "old_ip", "$ref", componentPrefix + "IPAddress"},
		{"AllocationBulkIPUpdate", "new_ip", "$ref", componentPrefix + "IPAddress"},
		{"AllocationBulkIPUpdateResult", "updated", "maximum", "10000"},
		{"NodePowerAccepted", "queued", "maximum", "1000"},
		{"NodeSettings NodeSettingsUpdate FilesToken", "upload_limit_mib", "minimum", "0"},
		{"NodeSettings NodeSettingsUpdate FilesToken", "upload_limit_mib", "maximum", "1048576"},
		{"NodeSettings NodeSettingsUpdate", "sftp_max_sessions_per_user_server", "minimum", "1"},
		{"NodeSettings NodeSettingsUpdate", "sftp_max_sessions_per_user_server", "maximum", "128"},
		{"NodeSettings NodeSettingsUpdate", "sftp_max_authenticating_connections_per_ip", "minimum", "1"},
		{"NodeSettings NodeSettingsUpdate", "sftp_max_authenticating_connections_per_ip", "maximum", "256"},
		{"TaskDeleteFilesPayload", "delete_files", "minItems", "1"},
		{"TaskDeleteFilesPayload", "delete_files", "maxItems", "20"},
		{"TaskDeleteFilesPayload", "delete_files", "uniqueItems", "true"},
		{"ScheduleDocument", "schedule", "$ref", componentPrefix + "ScheduleCreate"},
		{"AdminUserServerSuspension", "suspended", "type", "boolean"},
		{"HostedDatabase", "database", "$ref", componentPrefix + "Database"},
	} {
		for _, name := range strings.Fields(row.schemas) {
			t.Run(name+"."+row.field+"."+row.key, func(t *testing.T) {
				schema := lookup(schemas, name)
				requireTask0509Value(t, lookup(lookup(schema, "properties"), row.field), row.key, row.value)
			})
		}
	}
	for _, name := range []string{"Task", "TaskCreate", "TaskUpdate"} {
		action := lookup(lookup(lookup(schemas, name), "properties"), "action")
		if got := names(lookup(action, "enum")); !slices.Equal(got, []string{"power", "command", "backup", "delete_files"}) {
			t.Errorf("%s action = %v", name, got)
		}
	}
	for _, name := range []string{"AdminUser", "AdminUserPreferencesUpdate"} {
		language := lookup(lookup(lookup(schemas, name), "properties"), "language")
		if got := names(lookup(language, "enum")); !slices.Equal(got, halvoLanguages) {
			t.Errorf("%s language = %v", name, got)
		}
	}
	document := lookup(lookup(lookup(schemas, "ScheduleDocument"), "properties"), "format")
	if got := names(lookup(document, "enum")); !slices.Equal(got, []string{"halvo.schedule.v1"}) {
		t.Errorf("schedule document format = %v", got)
	}
	deletion := lookup(lookup(lookup(schemas, "TaskDeleteFilesPayload"), "properties"), "delete_files")
	requireTask0509Value(t, lookup(deletion, "items"), "maxLength", "512")
}

// Task: TASK-0509 AC-01 AC-03 AC-04
func TestTASK0509NodeLinkFields(t *testing.T) {
	fields := (&daemonv1.NodeSettings{}).ProtoReflect().Descriptor().Fields()
	for i, name := range strings.Fields(task0509NodeSettingsFieldNames) {
		field := fields.ByNumber(protoreflect.FieldNumber(25 + i))
		kind := protoreflect.Uint32Kind
		if name == "sftp_key_only" {
			kind = protoreflect.BoolKind
		}
		if field == nil || string(field.Name()) != name || field.Kind() != kind || !field.HasOptionalKeyword() {
			t.Errorf("NodeSettings field %d = %v, want optional %s %s", 25+i, field, kind, name)
		}
	}
}

// Task: TASK-0509 AC-04 AC-06
func TestAttackTASK0509SettingsAndReadProjection(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	reads := func(name string) *yaml.Node { return lookup(lookup(schemas, name), "properties") }
	update := lookup(lookup(reads("SettingsUpdate"), "values"), "properties")
	secrets := []settings.Key{"mail.mailgun_api_key", "mail.mandrill_api_key", "mail.postmark_token"}
	for _, key := range secrets {
		definition, ok := settings.Describe(key)
		if !ok || !definition.Secret || !definition.RootOnly || definition.Default != "" || definition.MaxLen != 512 {
			t.Errorf("credential metadata %s = %+v", key, definition)
		}
		field := lookup(update, string(key))
		requireTask0509Value(t, field, "writeOnly", "true")
		if !slices.Contains(names(lookup(lookup(reads("SecretSetting"), "key"), "enum")), string(key)) ||
			slices.Contains(names(lookup(lookup(reads("PublicSetting"), "key"), "enum")), string(key)) {
			t.Errorf("%s must only occur in the secret setting read model", key)
		}
	}
	requireTask0509Value(t, lookup(reads("SecretSetting"), "value"), "type", "null")
	closedObject(t, schemas, "AdminUserApiKey", "id kind description expires_at last_used_at created_at", "id kind description expires_at last_used_at created_at")
	for _, row := range []struct {
		key              settings.Key
		defaultValue     any
		minimum, maximum int64
	}{
		{"databases.client_creation_enabled", true, 0, 0},
		{"databases.prefer_local_hosts", false, 0, 0},
		{"files.editor_max_bytes", 4194304, 1, 16777216},
		{"schedules.task_limit", 10, 1, 10},
		{"mail.transport", "smtp", 0, 0},
		{"mail.mailgun_region", "us", 0, 0},
		{"mail.mailgun_domain", "", 0, 0},
	} {
		definition, ok := settings.Describe(row.key)
		if !ok || definition.Default != row.defaultValue || definition.Min != row.minimum || definition.Max != row.maximum || definition.Secret {
			t.Errorf("setting %s = %+v", row.key, definition)
		}
	}
	transport, _ := settings.Describe("mail.transport")
	if !transport.RootOnly || !slices.Equal(transport.Values, []string{"smtp", "mailgun", "postmark", "mandrill", "sendmail", "log"}) {
		t.Errorf("mail transports = %+v", transport)
	}
}

// Task: TASK-0509 AC-01
func TestAttackTASK0509AdditiveUnionBranches(t *testing.T) {
	const power = "{type: object, additionalProperties: false, required: [power], properties: {power: {type: string}}}"
	const command = "{type: object, additionalProperties: false, required: [command], properties: {command: {type: string}}}"
	const remove = "{type: object, additionalProperties: false, required: [delete_files], properties: {delete_files: {type: array}}}"
	schemas := func(keyword string, branches ...string) *yaml.Node {
		t.Helper()
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(keyword+": ["+strings.Join(branches, ", ")+"]"), &node); err != nil {
			t.Fatal(err)
		}
		return node.Content[0]
	}
	for _, row := range []struct {
		name, keyword string
		branches      []string
		want          string
	}{
		{"insert", "oneOf", []string{power, remove, command}, "required entry command was removed"},
		{"reorder", "oneOf", []string{command, power, remove}, "required entry power was removed"},
		{"change legacy type", "oneOf", []string{strings.Replace(power, "type: string", "type: integer", 1), command, remove}, "type was changed"},
		{"append overlap", "oneOf", []string{power, command, power}, "not provably disjoint"},
		{"append overlapping new branches", "anyOf", []string{power, command, remove, remove}, "not provably disjoint"},
		{"append allOf", "allOf", []string{power, command, remove}, "allOf was changed"},
		{"remove", "oneOf", []string{power}, "oneOf was changed"},
		{"append delete files", "oneOf", []string{power, command, remove}, ""},
		{"append anyOf", "anyOf", []string{power, command, remove}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			var problems []string
			compareSchema(schemas(row.keyword, power, command), schemas(row.keyword, row.branches...), schemaComparison{}, "TaskPayload", func(problem string) {
				problems = append(problems, problem)
			})
			if row.want == "" {
				if len(problems) != 0 {
					t.Fatalf("disjoint extension was refused: %v", problems)
				}
			} else if !strings.Contains(strings.Join(problems, "\n"), row.want) {
				t.Fatalf("expected %s, got %v", row.want, problems)
			}
		})
	}

	outer := func(first, second string) string {
		return "  Outer: {oneOf: [" + first + ", " + second + "]}\n"
	}
	inner := func(branches string) string { return "{oneOf: [" + branches + "]}" }
	withProperty := func(value string) string {
		return "{type: object, required: [x], properties: {x: " + value + "}}"
	}
	const ref = "{$ref: '#/components/schemas/Alias'}"
	const alias = "  Alias: {$ref: '#/components/schemas/Inner'}\n"
	openPower := strings.Replace(power, "additionalProperties: false, ", "", 1)
	const notRef = "  Outer: {type: object, not: {$ref: '#/components/schemas/Inner'}}\n"
	const ifRef = "  Outer: {type: object, if: {$ref: '#/components/schemas/Inner'}, then: {required: [extra]}}\n"
	const containsRef = "  Outer: {type: array, contains: {$ref: '#/components/schemas/Inner'}, maxContains: 1}\n"
	for _, row := range []struct{ name, base, current, want string }{
		{"nested inline", outer(inner(power), command), outer(inner(power+", "+command), command), "cannot gain branches inside"},
		{"nested in property", outer(withProperty(inner(power)), withProperty(command)), outer(withProperty(inner(power+", "+command)), withProperty(command)), "cannot gain branches inside"},
		{"nested through transitive refs", outer(ref, command) + alias + "  Inner: " + inner(power), outer(ref, command) + alias + "  Inner: " + inner(power+", "+command), "cannot gain branches inside"},
		{"nested through not reference", notRef + "  Inner: " + inner(power), notRef + "  Inner: " + inner(power+", "+command), "cannot gain branches inside"},
		{"nested through if reference", ifRef + "  Inner: " + inner(power), ifRef + "  Inner: " + inner(power+", "+command), "cannot gain branches inside"},
		{"nested through contains reference", containsRef + "  Inner: " + inner(power), containsRef + "  Inner: " + inner(power+", "+command), "cannot gain branches inside"},
		{"close legacy branch", "  Inner: " + inner(openPower), "  Inner: " + inner(power+", "+remove), "not provably disjoint"},
		{"close referenced legacy branch", "  Inner: " + inner(ref) + "\n  Alias: " + openPower, "  Inner: " + inner(ref+", "+remove) + "\n  Alias: " + power, "not provably disjoint"},
	} {
		t.Run(row.name, func(t *testing.T) {
			load := func(schemas string) *contractState {
				t.Helper()
				var doc yaml.Node
				if err := yaml.Unmarshal([]byte("components:\n schemas:\n"+schemas+"\n"), &doc); err != nil {
					t.Fatal(err)
				}
				return &contractState{document: doc.Content[0]}
			}
			if err := checkAdditive(load(row.base), load(row.current)); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("additivity error = %v, want %q", err, row.want)
			}
		})
	}

	base := lookup(loadPanel(t, spec0007OpenAPIFile), "components")
	doc := loadPanel(t, "contracts/openapi/panel.yaml")
	current := lookup(doc, "components")
	comparison := schemaComparison{base, current, nestedUnionSchemas(doc)}
	for _, name := range []string{"TaskPayload", "TaskCreate", "Task"} {
		compareSchema(lookup(lookup(base, "schemas"), name), lookup(lookup(current, "schemas"), name), comparison, name, func(problem string) {
			t.Error(problem)
		})
	}
}

func TestTASK0509ReviewContractPins(t *testing.T) {
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	schemas := lookup(lookup(panel, "components"), "schemas")
	prop := func(name, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, name), "properties"), field)
	}
	for id, wants := range map[string][]string{
		"updateNodeSettings":         {"NodeLink v1.12", "503 feature_unavailable with reason node_outdated", "No part of a refused update is saved"},
		"getAdminServerByExternalID": {"All-dot server external IDs are unavailable through this path"},
		"listDatabaseHostDatabases":  {"admin.servers.read on that server's node", "Out-of-scope rows are filtered before pagination", "only to callers without a node restriction"},
	} {
		description := lookup(operationNode(t, paths, id), "description").Value
		for _, want := range wants {
			if !strings.Contains(description, want) {
				t.Errorf("%s must document %q", id, want)
			}
		}
	}
	for _, schema := range []string{"NodeSettings", "NodeSettingsUpdate"} {
		d := lookup(prop(schema, "sftp_max_sessions_per_user_server"), "description").Value
		if !strings.Contains(d, "per user and server") || !strings.Contains(d, "Defaults to 4.") ||
			!strings.Contains(d, "32 is only comparable per user") {
			t.Errorf("%s must state the user/server scope, legacy default and Wings comparison", schema)
		}
	}
	power, _ := apierrors.OperationErrors("powerServer")
	nodePower, _ := apierrors.OperationErrors("sendNodePowerAction")
	for _, code := range power {
		if code != apierrors.NodeMaintenance && !slices.Contains(nodePower, code) {
			t.Errorf("sendNodePowerAction lacks %s", code)
		}
	}
	for id, wants := range map[string][]apierrors.Code{
		"setAdminUserServersSuspension": {apierrors.ServerBusy, apierrors.ServerDeleting, apierrors.ServerTransferring},
		"createSchedule":                {apierrors.ScheduleTaskLimitReached},
		"updateSchedule":                {apierrors.ScheduleTaskLimitReached},
	} {
		got, _ := apierrors.OperationErrors(id)
		for _, want := range wants {
			if !slices.Contains(got, want) {
				t.Errorf("%s lacks %s", id, want)
			}
		}
	}
}

func TestAttackTASK0509InputPatterns(t *testing.T) {
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	schemas := lookup(lookup(panel, "components"), "schemas")
	prop := func(name, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, name), "properties"), field)
	}
	pattern := func(n *yaml.Node) *regexp.Regexp {
		t.Helper()
		value := lookup(n, "pattern")
		if value == nil {
			t.Fatal("missing input pattern")
		}
		return regexp.MustCompile(value.Value)
	}
	legacy := lookup(schemas, "NullableExternalID")
	requireTask0509Value(t, legacy, "pattern", "^[A-Za-z0-9._:-]{1,64}$")
	var external []*yaml.Node
	for _, schema := range []string{"AdminUser", "AdminUserCreate", "AdminUserUpdate"} {
		external = append(external, prop(schema, "external_id"))
	}
	for _, op := range []string{"getAdminUserByExternalID", "getAdminServerByExternalID"} {
		external = append(external, lookup(lookup(operationNode(t, paths, op), "parameters").Content[0], "schema"))
	}
	for _, n := range external {
		re := pattern(n)
		requireTask0509Value(t, n, "maxLength", "64")
		for _, bad := range []string{".", "..", "...", strings.Repeat(".", 64), "/", "a/b"} {
			if re.MatchString(bad) {
				t.Errorf("external ID pattern accepts %q", bad)
			}
		}
		if !re.MatchString("a..b") || !re.MatchString(".billing-42") {
			t.Error("valid dotted external IDs were refused")
		}
	}
	inputs := []*yaml.Node{lookup(prop("TaskDeleteFilesPayload", "delete_files"), "items")}
	for _, schema := range []string{"AdminUser", "AdminUserCreate", "AdminUserUpdate", "Account"} {
		inputs = append(inputs, prop(schema, "first_name"), prop(schema, "last_name"))
	}
	for _, schema := range []string{"Node", "NodeCreateRequest", "NodeSettingsUpdate"} {
		inputs = append(inputs, prop(schema, "description"), prop(schema, "sftp_alias"))
	}
	for _, n := range inputs {
		re := pattern(n)
		for _, bad := range []string{"a\x00b", "a\nb", "a\x7fb", "a\u0085b"} {
			if re.MatchString(bad) {
				t.Errorf("input pattern admits control characters: %q", bad)
			}
		}
	}
}
