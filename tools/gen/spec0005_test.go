package main

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/gen/egg"
	catalogerrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The eleven SPEC-0005 error codes with their statuses (§ Contract delta →
// Error codes); node_capacity_exceeded exists since SPEC-0004 (D67).
var spec0005ErrorStatuses = map[catalogerrors.Code]int{
	"allocation_in_use": 409, "allocation_conflict": 409, "allocation_unavailable": 409, "allocation_limit_reached": 409,
	"auto_allocation_unavailable": 409, "server_suspended": 409, "server_deleting": 409, "server_must_be_offline": 409,
	"subuser_limit_reached": 409, "server_delete_timeout": 504, "install_state_overridden": 409,
}

func spec0005Permission(key, en, de string) permissions.Description {
	parts := strings.Split(key, ".")
	targets := []permissions.GrantTarget{"admin_role", "api_key", "subuser"}
	if parts[0] == "admin" {
		targets = []permissions.GrantTarget{"admin_role", "api_key"}
	}
	return permissions.Description{Key: permissions.Permission(key), Group: parts[1], Action: parts[2], Scope: permissions.Scope(parts[0]),
		DescriptionEN: en, DescriptionDE: de, GrantableTo: targets}
}

// The twenty SPEC-0005 permissions (§ Contract delta → Permissions, D14).
var spec0005Permissions = func() map[permissions.Permission]permissions.Description {
	out := map[permissions.Permission]permissions.Description{}
	for _, p := range []permissions.Description{
		spec0005Permission("server.power.restart", "Restart the server.", "Server neu starten."),
		spec0005Permission("server.allocations.read", "See all allocations of the server.", "Alle Allocations des Servers ansehen."),
		spec0005Permission("server.allocations.create", "Add allocations from the node's automatic range.", "Allocations aus dem automatischen Bereich des Knotens hinzufügen."),
		spec0005Permission("server.allocations.update", "Change allocation notes and the primary allocation.", "Notizen und primäre Allocation ändern."),
		spec0005Permission("server.allocations.delete", "Remove allocations from the server.", "Allocations vom Server entfernen."),
		spec0005Permission("server.subusers.read", "See the server's subusers and their permissions.", "Unterbenutzer des Servers und ihre Rechte ansehen."),
		spec0005Permission("server.subusers.create", "Add subusers.", "Unterbenutzer hinzufügen."),
		spec0005Permission("server.subusers.update", "Change subuser permissions.", "Rechte von Unterbenutzern ändern."),
		spec0005Permission("server.subusers.delete", "Remove subusers.", "Unterbenutzer entfernen."),
		spec0005Permission("server.startup.read", "See the startup settings and variables.", "Starteinstellungen und Variablen ansehen."),
		spec0005Permission("server.startup.update", "Change editable startup variables.", "Änderbare Startvariablen ändern."),
		spec0005Permission("server.startup.image", "Switch the Docker image among the egg's images.", "Docker-Image zwischen den Images des Eggs wechseln."),
		spec0005Permission("server.settings.rename", "Change the server's name and description.", "Name und Beschreibung des Servers ändern."),
		spec0005Permission("server.settings.reinstall", "Reinstall the server.", "Server neu installieren."),
		spec0005Permission("admin.servers.details", "Change name, description, external ID and owner of any server.", "Name, Beschreibung, externe ID und Besitzer beliebiger Server ändern."),
		spec0005Permission("admin.servers.allocations", "Change allocations and network settings of any server.", "Allocations und Netzwerkeinstellungen beliebiger Server ändern."),
		spec0005Permission("admin.servers.startup", "Change egg, image, startup command and variables of any server.", "Egg, Image, Startbefehl und Variablen beliebiger Server ändern."),
		spec0005Permission("admin.servers.suspend", "Suspend and unsuspend any server.", "Beliebige Server sperren und entsperren."),
		spec0005Permission("admin.servers.delete", "Delete any server.", "Beliebige Server löschen."),
		spec0005Permission("admin.users.read", "See the user directory.", "Benutzerverzeichnis ansehen."),
	} {
		out[p.Key] = p
	}
	return out
}()

// spec0005Codes is an operation's complete error list: the shared codes of
// its kind plus the codes of § Contract delta.
func spec0005Codes(write, body, params bool, extra ...catalogerrors.Code) []catalogerrors.Code {
	codes := []catalogerrors.Code{"forbidden", "internal", "not_implemented", "rate_limited", "unauthorized"}
	if write {
		codes = append(codes, "cross_origin_rejected")
	}
	if body {
		codes = append(codes, "bad_request")
	}
	if body || params {
		codes = append(codes, "validation_failed")
	}
	codes = append(codes, extra...)
	slices.Sort(codes)
	return slices.Compact(codes)
}

// The 26 SPEC-0005 operations (§ Contract delta → OpenAPI) with their exact
// error lists; every one is a D35/D58 contract stub, so not_implemented.
var spec0005Operations = map[string]spec0002Operation{
	// TASK-0043: node allocations.
	"listNodeAllocations":       {"GET", "/api/application/nodes/{node_id}/allocations", permissions.AdminNodesManage, spec0005Codes(false, false, true, "not_found")},
	"createNodeAllocations":     {"POST", "/api/application/nodes/{node_id}/allocations", permissions.AdminNodesManage, spec0005Codes(true, true, true, "not_found", "allocation_conflict", "idempotency_key_reused")},
	"updateNodeAllocation":      {"PATCH", "/api/application/nodes/{node_id}/allocations/{allocation_id}", permissions.AdminNodesManage, spec0005Codes(true, true, true, "not_found")},
	"deleteNodeAllocation":      {"DELETE", "/api/application/nodes/{node_id}/allocations/{allocation_id}", permissions.AdminNodesManage, spec0005Codes(true, false, true, "not_found", "allocation_in_use")},
	"bulkDeleteNodeAllocations": {"POST", "/api/application/nodes/{node_id}/allocations/delete", permissions.AdminNodesManage, spec0005Codes(true, true, true, "not_found", "allocation_in_use")},
	// TASK-0043: server allocations.
	"updateServerAllocations": {"PATCH", "/api/application/servers/{server_id}/allocations", permissions.AdminServersAllocations,
		spec0005Codes(true, true, true, "not_found", "allocation_in_use", "allocation_unavailable", "conflict", "node_capacity_exceeded", "server_busy", "server_deleting")},
	"listServerAllocations": {"GET", "/api/client/servers/{server_id}/allocations", permissions.ServerAllocationsRead, spec0005Codes(false, false, true, "not_found", "server_suspended")},
	"createServerAllocation": {"POST", "/api/client/servers/{server_id}/allocations", permissions.ServerAllocationsCreate,
		spec0005Codes(true, false, true, "not_found", "server_suspended", "auto_allocation_unavailable", "allocation_limit_reached", "allocation_unavailable", "node_capacity_exceeded", "server_busy", "idempotency_key_reused")},
	"updateServerAllocation":     {"PATCH", "/api/client/servers/{server_id}/allocations/{allocation_id}", permissions.ServerAllocationsUpdate, spec0005Codes(true, true, true, "not_found", "server_suspended")},
	"setPrimaryServerAllocation": {"POST", "/api/client/servers/{server_id}/allocations/{allocation_id}/primary", permissions.ServerAllocationsUpdate, spec0005Codes(true, false, true, "not_found", "server_suspended", "server_busy")},
	"deleteServerAllocation":     {"DELETE", "/api/client/servers/{server_id}/allocations/{allocation_id}", permissions.ServerAllocationsDelete, spec0005Codes(true, false, true, "not_found", "server_suspended", "conflict", "server_busy")},
	// TASK-0047: subusers and the user directory.
	"listUsers":     {"GET", "/api/application/users", permissions.AdminUsersRead, spec0005Codes(false, false, true)},
	"listSubusers":  {"GET", "/api/client/servers/{server_id}/subusers", permissions.ServerSubusersRead, spec0005Codes(false, false, true, "not_found", "server_suspended")},
	"createSubuser": {"POST", "/api/client/servers/{server_id}/subusers", permissions.ServerSubusersCreate, spec0005Codes(true, true, true, "not_found", "server_suspended", "conflict", "subuser_limit_reached", "idempotency_key_reused")},
	"updateSubuser": {"PATCH", "/api/client/servers/{server_id}/subusers/{subuser_id}", permissions.ServerSubusersUpdate, spec0005Codes(true, true, true, "not_found", "server_suspended")},
	"deleteSubuser": {"DELETE", "/api/client/servers/{server_id}/subusers/{subuser_id}", permissions.ServerSubusersDelete, spec0005Codes(true, false, true, "not_found", "server_suspended")},
	// TASK-0048: lifecycle.
	"listAdminServers":    {"GET", "/api/application/servers", permissions.AdminServersRead, spec0005Codes(false, false, true)},
	"updateServerDetails": {"PATCH", "/api/application/servers/{server_id}/details", permissions.AdminServersDetails, spec0005Codes(true, true, true, "not_found", "conflict", "server_deleting")},
	"updateAdminServerStartup": {"PATCH", "/api/application/servers/{server_id}/startup", permissions.AdminServersStartup,
		spec0005Codes(true, true, true, "not_found", "conflict", "server_must_be_offline", "server_installing", "node_offline", "server_busy", "server_deleting", "server_suspended", "server_not_ready")},
	"setServerSuspension":   {"POST", "/api/application/servers/{server_id}/suspension", permissions.AdminServersSuspend, spec0005Codes(true, true, true, "not_found", "server_busy", "server_deleting")},
	"setServerInstallState": {"POST", "/api/application/servers/{server_id}/install-state", permissions.AdminServersReinstall, spec0005Codes(true, true, true, "not_found", "server_installing", "server_deleting")},
	"deleteServer":          {"DELETE", "/api/application/servers/{server_id}", permissions.AdminServersDelete, spec0005Codes(true, false, true, "not_found", "conflict", "idempotency_key_reused")},
	"getServerStartup":      {"GET", "/api/client/servers/{server_id}/startup", permissions.ServerStartupRead, spec0005Codes(false, false, true, "not_found", "server_suspended")},
	"updateServerStartup":   {"PATCH", "/api/client/servers/{server_id}/startup", permissions.ServerStartupUpdate, spec0005Codes(true, true, true, "not_found", "server_suspended", "server_busy")},
	"updateServerSettings":  {"PATCH", "/api/client/servers/{server_id}/settings", permissions.ServerSettingsRename, spec0005Codes(true, true, true, "not_found", "server_suspended")},
	"reinstallClientServer": {"POST", "/api/client/servers/{server_id}/reinstall", permissions.ServerSettingsReinstall,
		spec0005Codes(true, false, true, "not_found", "server_suspended", "node_offline", "server_installing", "server_not_ready")},
}

// spec0005AddedErrors are the codes SPEC-0005 (and the SPEC-0004 amendments
// D88 it carries) add to existing operations; the historical exact-list
// tests expect them on top of their frozen lists.
var spec0005AddedErrors = map[string][]catalogerrors.Code{
	"createServer":       {"allocation_in_use", "allocation_unavailable", "auto_allocation_unavailable", "conflict"},
	"powerServer":        {"server_suspended"},
	"createConsoleToken": {"server_suspended"},
	"createFilesToken":   {"server_suspended"},
	"getSftpDetails":     {"server_suspended"},
	"updateEgg":          {"server_busy"}, // SPEC-0004 D88
	"confirmEggImport":   {"server_busy"}, // SPEC-0004 D88
	// TASK-0041 review M1/M2: reinstall is refused while suspended (D30);
	// admin mutations answer server_deleting in a deletion state.
	"reinstallServer":       {"server_suspended", "server_deleting"},
	"updateServerResources": {"server_deleting"},
}

func withSpec0005Errors(id string, frozen []catalogerrors.Code) []catalogerrors.Code {
	codes := append(slices.Clone(frozen), spec0005AddedErrors[id]...)
	slices.Sort(codes)
	return withSpec0006Errors(id, slices.Compact(codes))
}

// SPEC-0004 D89: the File API writers that enter the repair gate.
var spec0004RepairGateWriters = map[string]bool{
	"writeContent": true, "moveEntries": true, "deleteEntries": true, "createDirectory": true,
	"changeMode": true, "createArchive": true, "extractArchive": true,
	// SPEC-0014 D10, D13 (TASK-0128): copy and pull write through fs too.
	"copyFile": true, "createPull": true,
}

// TASK-0041 AC-7: the eleven codes and twenty permissions with their exact
// metadata; node_capacity_exceeded keeps its SPEC-0004 status (D67).
func TestSPEC0005Catalogs(t *testing.T) {
	if len(spec0005ErrorStatuses) != 11 || len(spec0005Permissions) != 20 {
		t.Fatal("SPEC-0005 lists eleven new codes and twenty permissions")
	}
	for code, status := range spec0005ErrorStatuses {
		d, ok := catalogerrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(d.Title) == "" {
			t.Errorf("%s = %+v, %v", code, d, ok)
		}
	}
	if d, ok := catalogerrors.Describe("node_capacity_exceeded"); !ok || d.Status != 409 {
		t.Errorf("node_capacity_exceeded = %+v", d)
	}
	// The description of each new code is the catalog comment above it.
	text := contractText(t, "contracts/errors.yaml")
	for code := range spec0005ErrorStatuses {
		i := strings.Index(text, "  - code: "+string(code)+"\n")
		if i < 0 || !strings.HasSuffix(strings.TrimRight(text[:i], " "), "\n") || !strings.HasPrefix(strings.TrimSpace(text[strings.LastIndex(text[:i-1], "\n")+1:i]), "#") {
			t.Errorf("%s has no description comment", code)
		}
	}
	if i := strings.Index(text, "  - code: node_capacity_exceeded\n"); i < 0 || !strings.Contains(text[i-400:i], "4 000 port bindings") {
		t.Error("node_capacity_exceeded description does not name the 4 000 port bindings (D67)")
	}
	for key, want := range spec0005Permissions {
		got, ok := permissions.Describe(key)
		if !ok || got.Key != want.Key || got.Group != want.Group || got.Action != want.Action || got.Scope != want.Scope ||
			got.DescriptionEN != want.DescriptionEN || got.DescriptionDE != want.DescriptionDE || !slices.Equal(got.GrantableTo, want.GrantableTo) {
			t.Errorf("%s = %+v, want %+v", key, got, want)
		}
	}
	// S-01: no admin.* key is grantable to subusers, in the whole catalog.
	for _, key := range permissions.All() {
		d, _ := permissions.Describe(key)
		if d.Scope == permissions.AdminScope && slices.Contains(d.GrantableTo, permissions.Subuser) {
			t.Errorf("%s is grantable to subusers", key)
		}
	}
	if _, err := parsePermissions(strings.NewReader(strings.Replace(contractText(t, "contracts/permissions.yaml"),
		"  - key: admin.users.read\n    group: users\n    action: read\n    scope: admin\n    description_en: See the user directory.\n    description_de: Benutzerverzeichnis ansehen.\n    grantable_to: [admin_role, api_key]",
		"  - key: admin.users.read\n    group: users\n    action: read\n    scope: admin\n    description_en: See the user directory.\n    description_de: Benutzerverzeichnis ansehen.\n    grantable_to: [subuser, admin_role, api_key]", 1))); err == nil {
		t.Error("an admin key grantable to subusers was accepted")
	}
}

// TASK-0041 AC-1, AC-4, AC-7: exactly the 26 new operations with their
// permission and complete error list; the changed operations gain exactly
// their codes; powerServer maps restart and kill.
// AC: SPEC-0005 AC-01
func TestSPEC0005Operations(t *testing.T) {
	if len(spec0005Operations) != 26 {
		t.Fatalf("%d SPEC-0005 operations, want 26", len(spec0005Operations))
	}
	for id, op := range spec0005Operations {
		rules := permissions.OperationRules(id)
		codes, _ := catalogerrors.OperationErrors(id)
		if len(rules) != 1 || rules[0].Method != op.method || rules[0].Path != op.path || rules[0].Permission != withSpec0010Permission(id, op.permission) ||
			rules[0].None || !rules[0].Authenticated || !slices.Equal(codes, withSpec0006Errors(id, op.errors)) {
			t.Errorf("%s = %+v %v, want %+v", id, rules, codes, op)
		}
		if d, _ := permissions.Describe(op.permission); (d.Scope == permissions.AdminScope) != strings.HasPrefix(op.path, "/api/application/") {
			t.Errorf("%s: permission %s does not fit %s", id, op.permission, op.path)
		}
	}
	// Every client server operation except reading the server declares
	// server_suspended (D30); the client API never answers server_deleting.
	for _, rule := range permissions.Rules() {
		codes, _ := catalogerrors.OperationErrors(rule.OperationID)
		client := strings.HasPrefix(rule.Path, "/api/client/servers/{server_id}")
		if client && rule.OperationID != "getServer" && !slices.Contains(codes, "server_suspended") {
			t.Errorf("client server operation %s lacks server_suspended", rule.OperationID)
		}
		if strings.HasPrefix(rule.Path, "/api/client/") && slices.Contains(codes, "server_deleting") {
			t.Errorf("client operation %s declares server_deleting (the client API answers 404, D15)", rule.OperationID)
		}
	}
	// D67: every capacity-increasing operation declares node_capacity_exceeded.
	for _, id := range []string{"createServer", "updateServerAllocations", "createServerAllocation"} {
		if codes, _ := catalogerrors.OperationErrors(id); !slices.Contains(codes, "node_capacity_exceeded") {
			t.Errorf("%s lacks node_capacity_exceeded", id)
		}
	}
	for id, added := range spec0005AddedErrors {
		codes, _ := catalogerrors.OperationErrors(id)
		for _, code := range added {
			if !slices.Contains(codes, code) {
				t.Errorf("%s lacks %s", id, code)
			}
		}
	}
	power := permissions.OperationRules("powerServer")
	var rows []string
	for _, r := range power {
		rows = append(rows, r.Value+"="+string(r.Permission))
	}
	if !slices.Equal(rows, []string{"start=server.power.start", "stop=server.power.stop", "restart=server.power.restart", "kill=server.power.stop"}) {
		t.Errorf("powerServer rows = %v", rows)
	}
	// D16, AC-04: the self-removal exception is documented on the operation.
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	del := lookup(lookup(paths, "/api/client/servers/{server_id}/subusers/{subuser_id}"), "delete")
	if d, _ := stringValue(lookup(del, "description")); !strings.Contains(d, "may remove its own membership") || !strings.Contains(d, "without any permission") {
		t.Errorf("deleteSubuser description: %q", d)
	}
	// The frozen contract carries no time-bound stub wording (TASK-0041
	// review m2): the stub owners live in the stub files and the matrix.
	for _, field := range []string{"description", "summary"} {
		for i := 0; i < len(paths.Content); i += 2 {
			item := paths.Content[i+1]
			for j := 0; j < len(item.Content); j += 2 {
				d, _ := stringValue(lookup(item.Content[j+1], field))
				if lower := strings.ToLower(d); strings.Contains(lower, "stub") || strings.Contains(lower, "until task-") {
					t.Errorf("%s %s has stub wording: %q", paths.Content[i].Value, field, d)
				}
			}
		}
	}
	if len(spec0005StubOwners) != len(spec0005Operations) {
		t.Errorf("%d stub owners for %d operations", len(spec0005StubOwners), len(spec0005Operations))
	}
}

// The panel task that replaces each stub (SPEC-0005 § Contract delta, D58).
var spec0005StubOwners = map[string]string{
	"listNodeAllocations": "TASK-0043", "createNodeAllocations": "TASK-0043", "updateNodeAllocation": "TASK-0043",
	"deleteNodeAllocation": "TASK-0043", "bulkDeleteNodeAllocations": "TASK-0043", "updateServerAllocations": "TASK-0043",
	"listServerAllocations": "TASK-0043", "createServerAllocation": "TASK-0043", "updateServerAllocation": "TASK-0043",
	"setPrimaryServerAllocation": "TASK-0043", "deleteServerAllocation": "TASK-0043",
	"listUsers": "TASK-0047", "listSubusers": "TASK-0047", "createSubuser": "TASK-0047", "updateSubuser": "TASK-0047", "deleteSubuser": "TASK-0047",
	"listAdminServers": "TASK-0048", "updateServerDetails": "TASK-0048", "updateAdminServerStartup": "TASK-0048",
	"setServerSuspension": "TASK-0048", "setServerInstallState": "TASK-0048", "deleteServer": "TASK-0048",
	"getServerStartup": "TASK-0048", "updateServerStartup": "TASK-0048", "updateServerSettings": "TASK-0048", "reinstallClientServer": "TASK-0048",
}

func loadPanel(t *testing.T, name string) *yaml.Node {
	t.Helper()
	document, err := loadOpenAPI([]byte(contractText(t, name)))
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func operationNode(t *testing.T, paths *yaml.Node, id string) *yaml.Node {
	t.Helper()
	for i := 0; i < len(paths.Content); i += 2 {
		item := paths.Content[i+1]
		for j := 0; j < len(item.Content); j += 2 {
			if got, _ := stringValue(lookup(item.Content[j+1], "operationId")); got == id {
				return item.Content[j+1]
			}
		}
	}
	t.Fatalf("operation %s not found", id)
	return nil
}

// closedObject checks additionalProperties false, the property set and the
// required set of a new SPEC-0005 object schema.
func closedObject(t *testing.T, schemas *yaml.Node, name, properties, required string) {
	t.Helper()
	n := lookup(schemas, name)
	if n == nil {
		t.Errorf("schema %s is missing", name)
		return
	}
	if a := lookup(n, "additionalProperties"); a == nil || a.Value != "false" {
		t.Errorf("%s is not closed", name)
	}
	// SPEC-0013 (TASK-0120) and SPEC-0014 (TASK-0128) add optional
	// properties to some of them (TestSPEC0013Schemas, TestSPEC0014Schemas).
	if got := withoutSpec0014Properties(name, withoutSpec0013Properties(name, mappingKeys(lookup(n, "properties")))); !slices.Equal(got, strings.Fields(properties)) {
		t.Errorf("%s properties = %v", name, got)
	}
	if got := names(lookup(n, "required")); !slices.Equal(got, strings.Fields(required)) {
		t.Errorf("%s required = %v", name, got)
	}
}

// TASK-0041 AC-1, AC-5, AC-6: the schemas of § Contract delta, additive
// changes of existing schemas, the ID patterns and the narrow results.
// AC: SPEC-0005 AC-01
func TestSPEC0005Schemas(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas := lookup(lookup(document, "components"), "schemas")
	all := "id node_id ip port alias server_id server_name held_by_server_id notes primary"
	for _, c := range []struct{ name, properties, required string }{
		{"Allocation", all + " show_port is_locked", all},
		{"AllocationList", "data next_cursor", "data next_cursor"},
		{"AllocationCreateRequest", "ip ports alias", "ip ports alias"},
		{"AllocationCreateResult", "created skipped", "created skipped"},
		{"AllocationUpdateRequest", "alias show_port is_locked", "alias"},
		{"AllocationBulkDeleteRequest", "ids ip", "ids ip"},
		{"AllocationBulkDeleteResult", "deleted", "deleted"},
		{"AutoAllocationSettings", "enabled port_start port_end", "enabled port_start port_end"},
		{"ServerAllocationExplicit", "primary_id additional_ids", "primary_id additional_ids"},
		{"ServerAllocationAuto", "auto", "auto"},
		{"AutoAllocationRequest", "ip port_start port_end dedicated_ip count", "ip port_start port_end dedicated_ip"},
		{"AllocationRef", "id ip port alias show_port is_locked", "id ip port alias"},
		{"ServerAllocation", "id ip port alias notes primary running show_port is_locked", "id ip port alias notes primary running"},
		{"ServerAllocationList", "data", "data"},
		{"ServerAllocationUpdate", "notes", "notes"},
		{"ServerAllocationsUpdate", "expected_generation add_ids remove_ids primary_id allocation_limit force_outgoing_ip", "expected_generation add_ids remove_ids"},
		{"ServerDeletion", "state error_type", "state error_type"},
		// TASK-0571 adds the optional effective_icon_updated_at.
		{"AdminServerListItem", "id name node_id owner_id external_id primary_allocation runtime_state suspended deletion_state effective_icon_updated_at", "id name node_id owner_id external_id primary_allocation runtime_state suspended deletion_state"},
		{"AdminServerList", "data next_cursor", "data next_cursor"},
		{"ServerDetailsUpdate", "name description external_id owner_id", ""},
		{"ServerDetailsResult", "id name description external_id owner_id", "id name description external_id owner_id"},
		{"ServerAllocationsResult", "generation allocations allocation_limit force_outgoing_ip", "generation allocations allocation_limit force_outgoing_ip"},
		{"AdminStartupUpdate", "expected_generation egg_id image_label custom_image startup_label variables reinstall", "expected_generation"},
		{"StartupUpdateResult", "generation egg_id image_label custom_image startup_label reinstall_command_id", "generation egg_id image_label custom_image startup_label reinstall_command_id"},
		{"StartupImage", "label", "label"},
		{"StartupVariable", "env_name name description value user_access rules", "env_name name description value user_access rules"},
		{"ServerStartup", "image_label custom_image images startup_label startup_argv variables", "image_label custom_image images startup_label startup_argv variables"},
		{"ServerStartupUpdate", "variables image_label", ""},
		{"ClientStartupUpdateResult", "generation image_label", "generation image_label"},
		{"ServerSettingsUpdate", "name description", ""},
		{"ServerSettingsResult", "name description", "name description"},
		{"SuspensionRequest", "suspended", "suspended"},
		{"SuspensionResult", "suspended generation stop_command_id", "suspended generation stop_command_id"},
		{"InstallStateRequest", "installed", "installed"},
		{"InstallStateResult", "install_state install_error_type", "install_state install_error_type"},
		// SPEC-0009 D104 adds the optional avatar_url.
		{"Subuser", "avatar_url id email permissions created_at updated_at", "id email permissions created_at updated_at"},
		{"SubuserList", "data", "data"},
		{"SubuserCreateRequest", "email permissions", "email permissions"},
		{"SubuserUpdateRequest", "permissions", "permissions"},
		// SPEC-0010 D8 adds the optional suspended and roles, TASK-0666 avatar_url.
		{"UserDirectoryEntry", "avatar_url id username email root_admin setup_pending created_at suspended roles", "id username email root_admin setup_pending created_at"},
		{"UserDirectoryList", "data next_cursor", "data next_cursor"},
	} {
		closedObject(t, schemas, c.name, c.properties, c.required)
	}
	// Existing schemas gain only optional properties (SPEC-0002 D30).
	for schema, fields := range map[string]string{
		"Server":              "description primary_allocation suspended access subuser_id effective_permissions config_pending_restart",
		"AdminServer":         "external_id allocations allocation_limit force_outgoing_ip custom_image deletion generation",
		"ServerCreateRequest": "allocations allocation_limit force_outgoing_ip description external_id",
		"Node":                "auto_allocation", "NodeSettingsUpdate": "auto_allocation",
	} {
		n := lookup(schemas, schema)
		for _, field := range strings.Fields(fields) {
			if lookup(lookup(n, "properties"), field) == nil || slices.Contains(names(lookup(n, "required")), field) {
				t.Errorf("%s.%s absent or required", schema, field)
			}
		}
	}
	for _, c := range []struct{ schema, property, key, value string }{
		{"Port", "", "minimum", "1024"}, {"Port", "", "maximum", "65535"}, {"IPAddress", "", "maxLength", "45"},
		{"AllocationList", "data", "maxItems", "500"}, {"AllocationCreateRequest", "ports", "maxItems", "64"}, {"AllocationCreateRequest", "ports", "minItems", "1"},
		{"AllocationCreateRequest", "ip", "maxLength", "253"}, {"AllocationBulkDeleteRequest", "ids", "maxItems", "1000"},
		{"ServerAllocationExplicit", "additional_ids", "maxItems", "99"}, {"AutoAllocationRequest", "count", "minimum", "1"}, {"AutoAllocationRequest", "count", "maximum", "20"},
		{"ServerAllocationList", "data", "maxItems", "100"}, {"ServerAllocationsUpdate", "add_ids", "maxItems", "100"}, {"ServerAllocationsUpdate", "remove_ids", "maxItems", "100"},
		{"ServerAllocationsUpdate", "allocation_limit", "maximum", "100"}, {"ServerCreateRequest", "allocation_limit", "maximum", "100"},
		{"AdminServer", "allocations", "maxItems", "100"}, {"AdminServerList", "data", "maxItems", "100"}, {"Server", "effective_permissions", "maxItems", "64"},
		{"ServerStartup", "images", "maxItems", "32"}, {"ServerStartup", "startup_argv", "maxItems", "128"}, {"ServerStartup", "variables", "maxItems", "64"},
		{"StartupVariableValues", "", "maxProperties", "64"}, {"ServerDescription", "", "maxLength", "500"}, {"NullableExternalID", "", "maxLength", "64"},
		{"NullableAlias", "", "maxLength", "255"}, {"NullableNotes", "", "maxLength", "256"},
		{"Subuser", "permissions", "maxItems", "64"}, {"SubuserList", "data", "maxItems", "50"}, {"SubuserCreateRequest", "email", "minLength", "3"},
		{"SubuserCreateRequest", "email", "maxLength", "254"}, {"SubuserCreateRequest", "permissions", "maxItems", "64"}, {"UserDirectoryList", "data", "maxItems", "100"},
	} {
		n := lookup(schemas, c.schema)
		if c.property != "" {
			n = lookup(lookup(n, "properties"), c.property)
		}
		if got := lookup(n, c.key); got == nil || got.Value != c.value {
			t.Errorf("%s.%s.%s != %s", c.schema, c.property, c.key, c.value)
		}
	}
	enum := func(schema, property string) []string {
		n := lookup(schemas, schema)
		if property != "" {
			n = lookup(lookup(n, "properties"), property)
		}
		return names(lookup(n, "enum"))
	}
	for _, c := range []struct {
		schema, property string
		want             []string
	}{
		{"PowerRequest", "action", []string{"start", "stop", "restart", "kill"}},
		{"Server", "access", []string{"owner", "subuser", "admin"}},
		{"DeletionState", "", []string{"pending", "failed", "forced"}},
		{"StartupVariable", "user_access", []string{"read", "write"}},
		{"PendingResourceUpdate", "state", []string{"pending", "uncertain", "failed", "drift"}}, // SPEC-0004 D87
	} {
		if got := enum(c.schema, c.property); !slices.Equal(got, c.want) {
			t.Errorf("%s.%s enum = %v", c.schema, c.property, got)
		}
	}

	// AC-5: the ID patterns accept exactly the generated IDs of their prefix.
	for schema, prefix := range map[string]ids.Prefix{"AllocationID": ids.Alloc, "SubuserID": ids.Subuser} {
		pattern, _ := stringValue(lookup(lookup(schemas, schema), "pattern"))
		re := regexp.MustCompile(pattern)
		for _, p := range ids.Prefixes() {
			if id := ids.New(p); re.MatchString(id) != (p == prefix) {
				t.Errorf("%s pattern %s on %s", schema, pattern, id)
			}
		}
	}
	// Permission accepts every catalog key.
	permission, _ := stringValue(lookup(lookup(schemas, "Permission"), "pattern"))
	for _, key := range permissions.All() {
		if !regexp.MustCompile(permission).MatchString(string(key)) {
			t.Errorf("Permission pattern rejects %s", key)
		}
	}

	// AC-5 (D52): no client response schema reveals a subuser's user ID: the
	// subuser schemas reference no UserID and have no user_id property.
	for _, schema := range []string{"Subuser", "SubuserList"} {
		for _, ref := range schemaRefs(schemas, schema) {
			if ref == "UserID" || ref == "User" {
				t.Errorf("%s reaches %s", schema, ref)
			}
		}
		if lookup(lookup(lookup(schemas, schema), "properties"), "user_id") != nil {
			t.Errorf("%s has user_id", schema)
		}
	}
	for _, schema := range []string{"Server", "ServerList"} {
		if slices.Contains(schemaRefs(schemas, schema), "Subuser") {
			t.Errorf("%s embeds Subuser", schema)
		}
	}

	// AC-6 (D53): mutation operations respond only with their narrow result,
	// and no narrow result reaches a variable value.
	paths := lookup(document, "paths")
	for id, want := range map[string]string{
		"updateServerDetails": "ServerDetailsResult", "updateServerAllocations": "ServerAllocationsResult",
		"updateAdminServerStartup": "StartupUpdateResult", "setServerSuspension": "SuspensionResult",
		"setServerInstallState": "InstallStateResult", "updateServerSettings": "ServerSettingsResult",
		"updateServerStartup": "ClientStartupUpdateResult", "createNodeAllocations": "AllocationCreateResult",
		"updateNodeAllocation": "Allocation", "bulkDeleteNodeAllocations": "AllocationBulkDeleteResult",
		"createServerAllocation": "ServerAllocation", "updateServerAllocation": "ServerAllocation",
		"setPrimaryServerAllocation": "ServerAllocation", "createSubuser": "Subuser", "updateSubuser": "Subuser",
		"deleteServer": "CommandQueued", "reinstallClientServer": "CommandQueued",
	} {
		responses := lookup(operationNode(t, paths, id), "responses")
		var got []string
		for _, status := range mappingKeys(responses) {
			if status == "default" {
				continue
			}
			ref, _ := stringValue(lookup(lookup(lookup(lookup(lookup(responses, status), "content"), "application/json"), "schema"), "$ref"))
			got = append(got, strings.TrimPrefix(ref, "#/components/schemas/"))
		}
		if !slices.Equal(got, []string{want}) {
			t.Errorf("%s responds with %v, want %s", id, got, want)
		}
		for _, ref := range append(schemaRefs(schemas, want), want) {
			if ref == "AdminServer" || ref == "AdminServerVariable" || ref == "Server" || ref == "StartupVariableValues" || ref == "StartupVariable" {
				t.Errorf("%s result reaches %s", id, ref)
			}
			if lookup(lookup(lookup(schemas, ref), "properties"), "value") != nil || lookup(lookup(lookup(schemas, ref), "properties"), "variables") != nil {
				t.Errorf("%s result %s carries a variable value", id, ref)
			}
		}
	}
	// Hidden variables never reach the client startup page (D27): its
	// variables are StartupVariable with user_access read or write only.
	if !slices.Contains(schemaRefs(schemas, "ServerStartup"), "StartupVariable") || slices.Contains(schemaRefs(schemas, "ServerStartup"), "AdminServerVariable") {
		t.Error("ServerStartup variables")
	}
	// SPEC-0004 D87: drift is documented with its error_type.
	if d, _ := stringValue(lookup(lookup(schemas, "PendingResourceUpdate"), "description")); !strings.Contains(d, "Drift (SPEC-0004 D87)") || !strings.Contains(d, "error_type") {
		t.Errorf("PendingResourceUpdate description: %q", d)
	}
}

// schemaRefs lists every component a schema reaches through $ref.
func schemaRefs(schemas *yaml.Node, name string) []string {
	seen := map[string]bool{}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n == nil {
			return
		}
		if n.Kind == yaml.MappingNode {
			if ref, ok := stringValue(lookup(n, "$ref")); ok {
				target := strings.TrimPrefix(ref, "#/components/schemas/")
				if !seen[target] {
					seen[target] = true
					walk(lookup(schemas, target))
				}
			}
		}
		for _, child := range n.Content {
			walk(child)
		}
	}
	walk(lookup(schemas, name))
	return slices.Sorted(func(yield func(string) bool) {
		for k := range seen {
			if !yield(k) {
				return
			}
		}
	})
}

// TASK-0041 AC-1, negative cases 2 and 3: the NodeLink v1.4 delta with its
// field numbers, bounds in comments and no host access (T-P04).
// AC: SPEC-0005 AC-01
func TestSPEC0005NodeLink(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	for _, c := range []struct {
		message string
		fields  map[string]int
	}{
		{"PortBinding", map[string]int{"host_ip": 1, "host_port": 2, "container_port": 3, "primary": 4}},
		{"ServerPorts", map[string]int{"server_id": 1, "container_id": 2, "ports": 3}},
		{"PortSetRef", map[string]int{"generation": 1, "sha256": 2}},
		{"HelloTruncation", map[string]int{"command_entries": 1, "start_outcome_argv": 2}},
		{"RestartServer", map[string]int{"server_id": 1, "generation": 2}},
		{"KillServer", map[string]int{"server_id": 1}},
		{"DeleteServer", map[string]int{"server_id": 1}},
		{"ServerSpec", map[string]int{"ports": 21, "suspended": 22, "egress_ip": 23}},
		{"SystemInfo", map[string]int{"bridge_ipv6": 17, "api_port": 18}},
		{"StartOutcome", map[string]int{"applied_port_set": 6}},
		{"HelloRequest", map[string]int{"applied_ports": 12, "truncation": 13}},
		{"Command", map[string]int{"delete_server": 16, "restart_server": 17, "kill_server": 18}},
	} {
		m := file.Messages().ByName(protoreflect.Name(c.message))
		if m == nil {
			t.Fatalf("missing %s", c.message)
		}
		for name, number := range c.fields {
			f := m.Fields().ByName(protoreflect.Name(name))
			if f == nil || int(f.Number()) != number {
				t.Errorf("%s.%s is not field %d", c.message, name, number)
			}
		}
	}
	command := file.Messages().ByName("Command")
	for name, message := range map[string]string{"delete_server": "DeleteServer", "restart_server": "RestartServer", "kill_server": "KillServer"} {
		if f := command.Fields().ByName(protoreflect.Name(name)); f.ContainingOneof() == nil || f.ContainingOneof().Name() != "action" || string(f.Message().Name()) != message {
			t.Errorf("Command.%s is not in the action oneof", name)
		}
	}
	for _, c := range []struct{ message, field, kind string }{
		{"ServerSpec", "ports", "PortBinding"}, {"ServerPorts", "ports", "PortBinding"}, {"HelloRequest", "applied_ports", "ServerPorts"},
	} {
		if f := file.Messages().ByName(protoreflect.Name(c.message)).Fields().ByName(protoreflect.Name(c.field)); !f.IsList() || string(f.Message().Name()) != c.kind {
			t.Errorf("%s.%s is not repeated %s", c.message, c.field, c.kind)
		}
	}
	// SPEC-0005 adds no enum, so no new value can lack UNSPECIFIED; the
	// ServerSpec additions are only literal data (T-P04).
	base := contractText(t, "tools/gen/breaking-spec0004/halvo/daemon/v1/node_link.proto")
	if strings.Count(contractText(t, spec0005Baseline+"/halvo/daemon/v1/node_link.proto"), "\nenum ") != strings.Count(base, "\nenum ") {
		t.Error("SPEC-0005 adds no proto enum")
	}
	for _, f := range []string{"ports", "suspended", "egress_ip"} {
		kind := file.Messages().ByName("ServerSpec").Fields().ByName(protoreflect.Name(f)).Kind()
		if kind != protoreflect.MessageKind && kind != protoreflect.BoolKind && kind != protoreflect.StringKind {
			t.Errorf("ServerSpec.%s kind %v", f, kind)
		}
	}
	// S-04 / S-07: the bounds and the contract version are documented.
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, want := range []string{
		"contract_version v1.5", "at most 1 MiB", "512 KiB", "install tails ≤ 256 KiB", "argv (≤ 64 KiB",
		"repeated PortBinding ports = 21;", "≤ 100 bindings, primary first", "≤ 4 000 bindings per node", "// 1024–65535",
		"for another node's server and duplicate server IDs (S-04)",
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		"f82245dbab4cff681ef53a46c740d0815c3565a247f516c7bd15cb962ab0e29a",
		`"127.0.0.2|25571|25571|0\n2001:db8::5|25570|25570|0\n203.0.113.5|25566|25565|1\n"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("node_link.proto does not document %q", want)
		}
	}
}

// AC-61's shared vector, checked here against the contract comment: the D70
// encoding of the stated binding set and of the empty set.
// AC: SPEC-0005 AC-61
func TestSPEC0005PortSetRefVector(t *testing.T) {
	encode := func(bindings []string) string {
		slices.Sort(bindings) // already in the canonical "<ip>|<port>|<port>|<0/1>" form
		var b strings.Builder
		for _, line := range bindings {
			b.WriteString(line)
			b.WriteByte('\n')
		}
		return b.String()
	}
	set := encode([]string{"203.0.113.5|25566|25565|1", "2001:db8::5|25570|25570|0", "127.0.0.2|25571|25571|0"})
	if set != "127.0.0.2|25571|25571|0\n2001:db8::5|25570|25570|0\n203.0.113.5|25566|25565|1\n" {
		t.Fatalf("encoding = %q", set)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(set))); got != "f82245dbab4cff681ef53a46c740d0815c3565a247f516c7bd15cb962ab0e29a" {
		t.Errorf("vector hash = %s", got)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(nil)); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Errorf("empty hash = %s", got)
	}
}

// TASK-0041 AC-3 (SPEC AC-02), negative case 1 (S-05): the two typed keys,
// their vectors in egg.NetworkVectors, literal placeholders in values and
// rejected unknown server.primary_* keys and context fields.
// AC: SPEC-0005 AC-02
func TestSPEC0005TemplateVectors(t *testing.T) {
	for _, key := range []egg.Key{{Name: "server.primary_ip", Type: egg.KeyTypeString}, {Name: "server.primary_port", Type: egg.KeyTypeInteger}} {
		if !slices.Contains(egg.Keys(), key) || !regexp.MustCompile(egg.KeyPattern).MatchString(key.Name) {
			t.Errorf("key %+v missing or outside key_pattern", key)
		}
	}
	byName := map[string]egg.Vector{}
	for _, v := range egg.NetworkVectors() {
		byName[v.Name] = v
	}
	for name, want := range map[string]string{
		"key.server.primary_ip": "203.0.113.5", "key.server.primary_ip.ipv6": "2001:db8::5", "key.server.primary_port": "25566",
		"primary.compose": "203.0.113.5:25566", "primary.none.ip": "", "primary.none.port": "0",
		"primary.value.placeholder": "{{server.primary_port}}",
		"primary.value.inside_text": "--motd=join {{server.primary_ip}}:{{server.primary_port}}",
	} {
		if v, ok := byName[name]; !ok || v.Error != "" || v.Output != want {
			t.Errorf("vector %s = %+v, want output %q", name, v, want)
		}
	}
	for _, name := range []string{"unknown_key.server_primary_host", "unknown_key.server_primary", "unknown_key.server_primary_ports",
		"unknown_key.server_primary_ip_uppercase", "unknown_key.server_primary_ip_trailing"} {
		if v, ok := byName[name]; !ok || v.Error != egg.ErrorUnknownKey {
			t.Errorf("vector %s = %+v, want unknown_key", name, v)
		}
	}
	if v := byName["primary.none.port"]; v.Context.ServerPrimaryPort == nil || *v.Context.ServerPrimaryPort != 0 {
		t.Error("the empty primary renders port 0 from an explicit 0")
	}
	// The earlier sets stay frozen: no SPEC-0005 vector leaks into them.
	for _, v := range append(egg.Vectors(), egg.ResourceVectors()...) {
		if v.Context.ServerPrimaryIp != nil || v.Context.ServerPrimaryPort != nil || strings.Contains(v.Template, "primary_") {
			t.Errorf("vector %s of an earlier set uses a SPEC-0005 key", v.Name)
		}
	}
	template, vectors := eggContractTexts(t)
	for name, c := range map[string]struct{ vector, want string }{
		"unknown context field": {"- name: fixture\n  spec: SPEC-0005\n  template: \"{{server.primary_ip}}\"\n  context: {server: {primary_ip: \"203.0.113.5\", primary_host: x}}\n  expect: {output: \"203.0.113.5\"}\n", "field outside the allowlist"},
		"unknown key positive":  {"- name: fixture\n  spec: SPEC-0005\n  template: \"{{server.primary_host}}\"\n  context: {server: {primary_ip: x}}\n  expect: {output: x}\n", "outside the allowlist"},
		"port as string":        {"- name: fixture\n  spec: SPEC-0005\n  template: \"{{server.primary_port}}\"\n  context: {server: {primary_port: \"25566\"}}\n  expect: {output: \"25566\"}\n", "integer"},
		"second pass":           {"- name: fixture\n  spec: SPEC-0005\n  template: \"{{var.A}}\"\n  context: {server: {primary_port: 25566}, vars: {A: \"{{server.primary_port}}\"}}\n  expect: {output: \"25566\"}\n", "differs from the single-pass rendering"},
		"splice in SPEC-0005":   {"- name: fixture\n  spec: SPEC-0005\n  template: \"{{JVM_OPTS}}\"\n  context: {splices: {JVM_OPTS: []}}\n  expect: {elements: []}\n", ""},
		"unknown spec":          {"- name: fixture\n  spec: SPEC-0006\n  template: \"{{server.id}}\"\n  context: {server: {id: x}}\n  expect: {output: x}\n", "unsupported spec"},
	} {
		_, err := parseEggTexts(template, vectors+c.vector)
		if err == nil || (c.want != "" && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: error = %v, want %q", name, err, c.want)
		}
	}
	mutated := egg.NetworkVectors()
	mutated[0].Template = "mutated"
	if egg.NetworkVectors()[0].Template == "mutated" {
		t.Fatal("NetworkVectors shares mutable data")
	}
}

// SPEC-0004 D88, D89: the amendments TASK-0041 carries for SPEC-0004.
func TestSPEC0004Amendments(t *testing.T) {
	for _, id := range []string{"updateEgg", "confirmEggImport"} {
		if codes, _ := catalogerrors.OperationErrors(id); !slices.Contains(codes, "server_busy") {
			t.Errorf("%s lacks server_busy (D88)", id)
		}
	}
	for _, e := range datapath.Endpoints() {
		if got := slices.Contains(e.Errors, "server_busy"); got != spec0004RepairGateWriters[e.OperationID] {
			t.Errorf("%s server_busy = %v (D89: exactly the repair-gate writers)", e.OperationID, got)
		}
		if e.OperationID != "downloadBackup" && !slices.Contains(e.Errors, "server_deleting") {
			t.Errorf("%s lacks server_deleting (SPEC-0005 D47 Retire)", e.OperationID)
		}
	}
}

// Pin the SPEC-0004 baseline to the contracts of integration/m1 at 5483756,
// so additivity cannot be weakened by silently editing it.
func TestSPEC0004BaselineIntegrity(t *testing.T) {
	for file, want := range map[string]string{
		"openapi/panel.yaml":              "b0610a1897bce4d282145574e88138fb0cf695ccd0be3137486d28f7ef5ff18e",
		"openapi/daemon.yaml":             "05271369f4151783dc909f8333facdaa00d08b5590a953e64451a86f770ed72d",
		"halvo/daemon/v1/node_link.proto": "44ebaf635df62431f0e015d98da8759137dda29770e6820edee9a6b10bd52b8a",
		"errors.yaml":                     "23d84539d1c48c0e039531e2b27915e4aaa7def6949f8dc5815079841f424d91",
		"permissions.yaml":                "a72986f4048f3abcb3637b20cb4c928f576b4f2053bc9c22cc5fe8b0f695918b",
	} {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0004Baseline+"/"+file)))); got != want {
			t.Errorf("baseline %s changed", file)
		}
	}
}

// The SPEC-0004 baseline is wired into the generator: dropping an operation
// of the frozen contract, or changing one of its permissions, is rejected.
func TestSPEC0004BaselineAdditive(t *testing.T) {
	base, err := loadBaseline(baselineInputs{
		openAPI:     strings.NewReader(contractText(t, spec0004OpenAPIFile)),
		errors:      strings.NewReader(contractText(t, spec0004ErrorsFile)),
		permissions: strings.NewReader(contractText(t, spec0004PermissionsFile)),
	})
	if err != nil {
		t.Fatal(err)
	}
	current := func(openAPI string) *contractState {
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
	live := contractText(t, "contracts/openapi/panel.yaml")
	if err := checkAdditive(base, current(live)); err != nil {
		t.Fatalf("live contract is not additive to SPEC-0004: %v", err)
	}
	for name, mutate := range map[string]func(string) string{
		"by-field value remapped": func(s string) string {
			return strings.Replace(s, "          stop: server.power.stop\n          restart:", "          stop: server.power.start\n          restart:", 1)
		},
		"drift removed": func(s string) string {
			return strings.Replace(s, `enum: ["pending", "uncertain", "failed", "drift"]`, `enum: ["pending", "uncertain"]`, 1)
		},
	} {
		if err := checkAdditive(base, current(mutate(live))); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// TASK-0041 review m5: the catalog cannot outgrow the 64-item permission
// arrays of the contract.
func TestServerPermissionBound(t *testing.T) {
	var extra strings.Builder
	for i := range maxServerPermissions {
		fmt.Fprintf(&extra, "  - key: server.bound.k%d\n    group: bound\n    action: k%d\n    scope: server\n    description_en: x\n    description_de: x\n    grantable_to: [subuser]\n", i, i)
	}
	_, err := parsePermissions(strings.NewReader(contractText(t, "contracts/permissions.yaml") + extra.String()))
	if err == nil || !strings.Contains(err.Error(), "exceed the contract bound of 64") {
		t.Fatalf("error = %v", err)
	}
	entries, err := parsePermissions(strings.NewReader(contractText(t, "contracts/permissions.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	server := 0
	for _, e := range entries {
		if e.Scope == "server" {
			server++
		}
	}
	for _, schema := range []string{"Server", "Subuser"} {
		property := map[string]string{"Server": "effective_permissions", "Subuser": "permissions"}[schema]
		if n := lookup(lookup(lookup(componentSchemas(t, "contracts/openapi/panel.yaml"), schema), "properties"), property); lookup(n, "maxItems").Value != fmt.Sprint(maxServerPermissions) {
			t.Errorf("%s.%s maxItems differs from maxServerPermissions", schema, property)
		}
	}
	t.Logf("%d of %d server permissions used", server, maxServerPermissions)
}

// A by-field rule may only gain values (SPEC-0002 D30): the field, every
// existing value and its permission stay.
func TestByFieldExtends(t *testing.T) {
	rule := func(field string, values ...string) *permissionByField {
		r := &permissionByField{Field: field}
		for pair := range slices.Chunk(values, 2) {
			r.Values = append(r.Values, fieldPermission{pair[0], pair[len(pair)-1]})
		}
		return r
	}
	base := rule("action", "start", "server.power.start", "stop", "server.power.stop")
	for name, c := range map[string]struct {
		base, now *permissionByField
		want      bool
	}{
		"unchanged":       {base, rule("action", "start", "server.power.start", "stop", "server.power.stop"), true},
		"value added":     {base, rule("action", "start", "server.power.start", "stop", "server.power.stop", "kill", "server.power.stop"), true},
		"value removed":   {base, rule("action", "start", "server.power.start"), false},
		"value remapped":  {base, rule("action", "start", "server.power.start", "stop", "server.power.start"), false},
		"field renamed":   {base, rule("kind", "start", "server.power.start", "stop", "server.power.stop"), false},
		"rule dropped":    {base, nil, false},
		"rule introduced": {nil, base, false},
		"neither":         {nil, nil, true},
	} {
		if got := byFieldExtends(c.base, c.now); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
