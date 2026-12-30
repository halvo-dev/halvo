package main

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

var task0508PermissionKeys = []permissions.Permission{permissions.ServerSettingsDescription}

var task0508Operations = []spec0011Operation{
	{ID: "createConsoleLogToken", Method: "POST", Path: "/api/client/servers/{server_id}/console-log-token", Authenticated: true, Permission: permissions.ServerConsoleRead},
	{ID: "deleteAccountConsoleFont", Method: "DELETE", Path: "/api/client/account/console-font", Authenticated: true},
	{ID: "getAccountConsoleFont", Method: "GET", Path: "/api/client/account/console-font", Authenticated: true},
	{ID: "getDatabase", Method: "GET", Path: "/api/client/servers/{server_id}/databases/{database_id}", Authenticated: true, Permission: permissions.ServerDatabasesRead},
	{ID: "getServerResources", Method: "GET", Path: "/api/client/servers/{server_id}/resources", Authenticated: true, Permission: permissions.ServerConsoleRead},
	{ID: "getSubuser", Method: "GET", Path: "/api/client/servers/{server_id}/subusers/{subuser_id}", Authenticated: true, Permission: permissions.ServerSubusersRead},
	{ID: "listAdminWebhookEvents", Method: "GET", Path: "/api/application/webhooks/events", Authenticated: true, Permission: permissions.AdminWebhooksRead},
	{ID: "listPermissions", Method: "GET", Path: "/api/client/permissions", Authenticated: true},
	{ID: "listServerWebhookEvents", Method: "GET", Path: "/api/client/servers/{server_id}/webhooks/events", Authenticated: true, Permission: permissions.ServerWebhooksRead},
	{ID: "sendServerCommand", Method: "POST", Path: "/api/client/servers/{server_id}/command", Authenticated: true, Permission: permissions.ServerConsoleCommand, Transfer: transferConflict},
	{ID: "updateServerDescription", Method: "PATCH", Path: "/api/client/servers/{server_id}/settings/description", Authenticated: true, Permission: permissions.ServerSettingsDescription},
	{ID: "uploadAccountConsoleFont", Method: "PUT", Path: "/api/client/account/console-font", Authenticated: true},
}

var task0508NotRecorded = []string{
	"createConsoleLogToken", "deleteAccountConsoleFont", "uploadAccountConsoleFont",
}

const task0508NodeSettingsFieldCount = 8
const task0508NodeSettingsFieldNames = " tmpfs_size_mib tmpfs_exec pids dns_servers bridge_mtu chown_on_start console_lines_per_second console_backlog_lines"

// Task: TASK-0508 AC-02 AC-04 AC-05
func TestTASK0508PanelShapes(t *testing.T) {
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	schemas := lookup(lookup(panel, "components"), "schemas")
	container := lookup(schemas, "ServerContainerSettings")
	labels := lookup(lookup(container, "properties"), "docker_labels")
	key := lookup(lookup(lookup(labels, "items"), "properties"), "key")
	denied := lookup(lookup(key, "not"), "pattern")
	const reservedLabels = `^(halvo\.|com\.docker\.|io\.containerd\.|org\.opencontainers\.)`
	if denied == nil || denied.Value != reservedLabels {
		t.Errorf("Docker label denial = %v, want %s", denied, reservedLabels)
	}
	for _, field := range []struct {
		schema, name, key, value string
	}{
		{"ServerLimits", "swap_mib", "minimum", "-1"},
		{"ServerLimits", "swap_mib", "maximum", "1048576"},
		{"ServerLimits", "pids", "maximum", "32768"},
		{"ServerContainerSettings", "docker_labels", "maxItems", "32"},
		{"ServerContainerSettings", "tmpfs_size_mib", "maximum", "4096"},
		{"ServerContainerSettings", "tmpfs_exec", "type", "boolean"},
		{"ServerCreateRequest", "start_on_completion", "type", "boolean"},
		{"ServerCreateRequest", "container_settings", "$ref", componentPrefix + "ServerContainerSettings"},
		{"ServerResourcesUpdate", "container_settings", "$ref", componentPrefix + "ServerContainerSettings"},
		{"AdminServer", "container_settings", "$ref", componentPrefix + "ServerContainerSettings"},
		{"AccountPreferences", "has_custom_console_font", "readOnly", "true"},
		{"NodeSettings", "node_outdated", "readOnly", "true"},
		{"NodeSettings", "node_outdated", "type", "boolean"},
		{"NodeSettings", "unapplied_fields", "readOnly", "true"},
		{"NodeSettings", "unapplied_fields", "maxItems", "17"},
		{"ServerCommandRequest", "line", "maxLength", "1024"},
	} {
		schema := lookup(schemas, field.schema)
		property := lookup(lookup(schema, "properties"), field.name)
		leaf := lookup(property, field.key)
		if leaf == nil || leaf.Value != field.value {
			t.Errorf("%s.%s %s = %v, want %s", field.schema, field.name, field.key, leaf, field.value)
		}
	}
	unapplied := lookup(lookup(schemas, "UnappliedNodeSetting"), "properties")
	for key, want := range map[string][]string{
		"field":  strings.Fields(task0508NodeSettingsFieldNames + task0509NodeSettingsFieldNames + task0511NodeSettingsFieldNames),
		"reason": {"feature_unavailable", "node_outdated"},
	} {
		if got := names(lookup(lookup(unapplied, key), "enum")); !slices.Equal(got, want) {
			t.Errorf("UnappliedNodeSetting.%s = %v, want %v", key, got, want)
		}
	}
	for _, name := range []string{"NodeSettings", "NodeSettingsUpdate"} {
		properties := lookup(lookup(schemas, name), "properties")
		for key, upper := range map[string]string{
			"tmpfs_size_mib": "4096", "pids": "32768", "bridge_mtu": "65535",
			"console_lines_per_second": "20000", "console_backlog_lines": "5000",
		} {
			maximum := lookup(lookup(properties, key), "maximum")
			if maximum == nil || maximum.Value != upper {
				t.Errorf("%s.%s maximum = %v, want %s", name, key, maximum, upper)
			}
		}
		maxItems := lookup(lookup(properties, "dns_servers"), "maxItems")
		if maxItems == nil || maxItems.Value != "3" || lookup(properties, "chown_on_start") == nil || lookup(properties, "tmpfs_exec") == nil {
			t.Errorf("%s must expose DNS, chown and tmpfs execution settings", name)
		}
		description := lookup(lookup(properties, "dns_servers"), "description")
		for _, policy := range []string{"0.0.0.0/8", "255.255.255.255", "IPv4-compatible (::/96)", "IPv4-mapped", "SPEC-0007 D41"} {
			if description == nil || !strings.Contains(description.Value, policy) {
				t.Errorf("%s.dns_servers must document %s", name, policy)
			}
		}
	}
	for _, name := range []string{"AccountPreferences", "AccountPreferencesUpdate"} {
		properties := lookup(lookup(schemas, name), "properties")
		for field, want := range map[string][]string{
			"navigation":          {"sidebar", "top", "mixed"},
			"console_font_family": {"system", "jetbrains_mono", "fira_code", "source_code_pro", "ibm_plex_mono"},
			"content_width":       {"default", "narrow", "wide", "full"},
			"dashboard_layout":    {"grid", "table"},
			"button_style":        {"icon", "icon_button"},
		} {
			if got := names(lookup(lookup(properties, field), "enum")); !slices.Equal(got, want) {
				t.Errorf("%s.%s = %v, want %v", name, field, got, want)
			}
		}
		maximum := lookup(lookup(properties, "servers_per_page"), "maximum")
		if maximum == nil || maximum.Value != "100" || lookup(properties, "redirect_to_admin") == nil ||
			lookup(properties, "use_custom_console_font") == nil {
			t.Errorf("%s must expose redirect, bounded pagination and a custom-font preference", name)
		}
	}
	for path, params := range map[string][]string{
		"/api/client/servers":          {"ownership", "search"},
		"/api/client/account/activity": {"event", "ip"},
	} {
		get := lookup(lookup(paths, path), "get")
		for _, name := range params {
			if task0508Query(get, name) == nil {
				t.Errorf("%s lacks %s", path, name)
			}
		}
	}
	ownership := task0508Query(lookup(lookup(paths, "/api/client/servers"), "get"), "ownership")
	if got := names(lookup(ownership, "enum")); !slices.Equal(got, []string{"owner", "others", "all"}) {
		t.Errorf("ownership = %v", got)
	}
	for _, entry := range task0508Operations {
		op := operationNode(t, paths, entry.ID)
		codes, _ := apierrors.OperationErrors(entry.ID)
		if lookup(op, "security") == nil || lookup(op, "x-halvo-access") == nil ||
			!slices.Contains(codes, apierrors.NotImplemented) {
			t.Errorf("%s must declare authentication, access and 501", entry.ID)
		}
	}
	command := operationNode(t, paths, "sendServerCommand")
	if lookup(lookup(command, "responses"), "204") == nil {
		t.Error("sendServerCommand must return 204 after a confirmed write")
	}
	p, _ := permissions.Describe(permissions.ServerSettingsDescription)
	if p.DescriptionEN == "" || p.DescriptionDE == "" || strings.Contains(p.DescriptionDE, "Sie") || !slices.Contains(p.GrantableTo, permissions.Subuser) {
		t.Errorf("description permission has invalid catalog metadata: %+v", p)
	}
}

func task0508Query(op *yaml.Node, name string) *yaml.Node {
	list := lookup(op, "parameters")
	if list != nil {
		for _, param := range list.Content {
			if v, ok := stringValue(lookup(param, "name")); ok && v == name {
				return lookup(param, "schema")
			}
		}
	}
	return nil
}

// Task: TASK-0508 AC-01 AC-04 AC-05
func TestTASK0508NodeLinkFields(t *testing.T) {
	for message, fields := range map[protoreflect.Name]map[protoreflect.FieldNumber]protoreflect.Name{
		"NodeRuntimeReport": {9: "unsupported_node_settings"},
		"ServerLimits":      {4: "pids", 7: "swap_mib"},
		"ServerSpec":        {30: "docker_labels", 31: "tmpfs_size_mib", 32: "tmpfs_exec"},
		"NodeSettings": {
			17: "tmpfs_size_mib", 18: "tmpfs_exec", 19: "pids", 20: "dns_servers",
			21: "bridge_mtu", 22: "chown_on_start", 23: "console_lines_per_second", 24: "console_backlog_lines",
		},
	} {
		m := daemonv1.File_halvo_daemon_v1_node_link_proto.Messages().ByName(message)
		for number, name := range fields {
			if f := m.Fields().ByNumber(number); f == nil || f.Name() != name {
				t.Errorf("%s field %d must be %s", message, number, name)
			}
		}
	}
	report := (&daemonv1.NodeRuntimeReport{}).ProtoReflect().Descriptor().Fields().ByNumber(9)
	if report == nil || !report.IsList() || report.Kind() != protoreflect.StringKind {
		t.Error("unsupported_node_settings must be a repeated string")
	}
	server := (&daemonv1.ServerSpec{}).ProtoReflect().Descriptor()
	if !server.Fields().ByName("docker_labels").IsMap() || !server.Fields().ByName("tmpfs_size_mib").HasOptionalKeyword() ||
		!server.Fields().ByName("tmpfs_exec").HasOptionalKeyword() {
		t.Error("ServerSpec needs a label map and explicit presence for both tmpfs overrides")
	}
	if (&daemonv1.ServerLimits{}).ProtoReflect().Descriptor().Fields().ByName("swap_mib").Kind() != protoreflect.Int32Kind {
		t.Error("swap must fit the signed -1 sentinel")
	}
}

// Task: TASK-0508 AC-06
func TestTASK0508ConsoleScopeAndTail(t *testing.T) {
	doc := loadPanel(t, daemonOpenAPI)
	op := lookup(lookup(lookup(doc, "paths"), consoleLogPath), "get")
	tail := task0508Query(op, "tail")
	body := lookup(lookup(lookup(lookup(lookup(op, "responses"), "200"), "content"), "application/json"), "schema")
	if maxBytes := lookup(body, "x-halvo-max-output-bytes"); maxBytes == nil || maxBytes.Value != "1048576" {
		t.Error("console tail must declare the 1 MiB aggregate response cap")
	}
	for key, want := range map[string]string{"minimum": "1", "maximum": "100", "default": "100"} {
		if node := lookup(tail, key); node == nil || node.Value != want {
			t.Errorf("tail %s must be %s", key, want)
		}
	}
	count := 0
	for _, endpoint := range datapath.Endpoints() {
		if endpoint.Scope == datapath.ScopeConsoleRead || endpoint.Path == consoleLogPath {
			count++
			if endpoint.Method != "GET" || endpoint.Path != consoleLogPath || endpoint.OperationID != consoleLogOperation ||
				endpoint.Scope != datapath.ScopeConsoleRead || len(endpoint.Perms) != 0 || endpoint.CredentialFormField != "" {
				t.Errorf("unexpected console log endpoint: %+v", endpoint)
			}
		}
	}
	if count != 1 {
		t.Errorf("console scope or path matched %d endpoints, want exactly one", count)
	}
	components := lookup(doc, "components")
	if _, err := validateDaemonOperation("/api/servers/{server_id}/fs/log", "get", op, components, nil); err == nil ||
		!strings.Contains(err.Error(), "scope console.read is exactly GET") {
		t.Errorf("console.read on another path got %v", err)
	}
	lookup(op, "x-halvo-scope").Value = "console"
	if _, err := validateDaemonOperation(consoleLogPath, "get", op, components, nil); err == nil ||
		!strings.Contains(err.Error(), "scope console.read is exactly GET") {
		t.Errorf("console token on the HTTP tail got %v", err)
	}
}
