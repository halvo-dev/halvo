package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	activity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// SPEC-0010 AC-01 (TASK-0090): the 26 operations with their generated rule,
// access class, owner task, error codes and bodies; the error codes, the
// permissions and their catalog entries.
// AC: SPEC-0010 AC-01
func TestSPEC0010OperationsAndCatalogs(t *testing.T) {
	if len(spec0010Manifest) != 27 || len(spec0010ErrorStatuses) != 6 || len(spec0010PermissionKeys) != 11 {
		t.Fatal("SPEC-0010 delta counts")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	owners := map[string]int{}
	for _, op := range spec0010Manifest {
		owners[op.Owner]++
		rules := permissions.OperationRules(op.ID)
		codes, ok := apierrors.OperationErrors(op.ID)
		if len(rules) != 1 || rules[0].Authenticated != op.Authenticated || rules[0].Method != op.Method || rules[0].Path != op.Path ||
			rules[0].Permission != op.Permission || rules[0].None != (op.Permission == "") || !ok || !slices.Equal(codes, withSpec0012Errors(op.ID, op.Errors)) {
			t.Errorf("%s generated rule/error drift: %+v %v", op.ID, rules, codes)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class %q, want %q", op.ID, class, op.Class)
		}
		node := operationNode(t, paths, op.ID)
		if !strings.HasPrefix(lookup(node, "description").Value, op.Owner+" implements this SPEC-0010 operation") {
			t.Errorf("%s owner", op.ID)
		}
		success := lookup(lookup(node, "responses"), fmt.Sprint(op.Status))
		if success == nil {
			t.Fatalf("%s success %d", op.ID, op.Status)
		}
		for _, c := range []struct{ part, want string }{{"requestBody", op.Request}, {"response", op.Response}} {
			part := lookup(node, c.part)
			if c.part == "response" {
				part = success
			}
			schema := lookup(lookup(lookup(part, "content"), "application/json"), "schema")
			if c.want != "" && (lookup(schema, "$ref") == nil || lookup(schema, "$ref").Value != componentPrefix+c.want) {
				t.Errorf("%s %s schema, want %s", op.ID, c.part, c.want)
			}
			if c.want == "" && schema != nil {
				t.Errorf("%s unexpected %s body", op.ID, c.part)
			}
		}
	}
	// D48, D50: roles TASK-0091; users and branding TASK-0092; health,
	// logs and dashboards TASK-0093.
	if !maps.Equal(owners, map[string]int{"TASK-0091": 5, "TASK-0092": 10, "TASK-0093": 11, "TASK-0179": 1}) {
		t.Errorf("owners %v", owners)
	}
	for code, status := range spec0010ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(d.Title) == "" {
			t.Errorf("%s = %+v", code, d)
		}
	}
	// D46 removed node_capability_missing; D49 keeps health.token out of the store.
	if _, ok := apierrors.Describe("node_capability_missing"); ok && spec0012D58ErrorStatuses["node_capability_missing"] != 409 {
		t.Error("node_capability_missing was removed by D46")
	}
	for _, key := range spec0010PermissionKeys {
		d, ok := permissions.Describe(key)
		wantTargets := []permissions.GrantTarget{"admin_role", "api_key"}
		if key == "admin.api_keys.read" {
			wantTargets = []permissions.GrantTarget{"admin_role"} // SPEC-0009 D38: no key reaches API-key routes
		}
		if !ok || d.Scope != permissions.AdminScope || !slices.Equal(d.GrantableTo, wantTargets) || d.DescriptionEN == "" || d.DescriptionDE == "" {
			t.Errorf("%s = %+v", key, d)
		}
	}
}

// specImplicationRows parses SPEC-0010 § Permission implications: every
// listed key with the keys it implies and whether it is node-scoped. A
// leading "." continues the row's first key's group ("`.details`").
func specImplicationRows(t *testing.T) map[string]implicationRow {
	t.Helper()
	spec := contractText(t, "specs/SPEC-0010-admin.md")
	start := strings.Index(spec, "## Permission implications (normative, D30)")
	end := strings.Index(spec, "## Contract delta")
	if start < 0 || end < start {
		t.Fatal("§ Permission implications not found")
	}
	ticked := regexp.MustCompile("`([^`]+)`")
	rows := map[string]implicationRow{}
	for _, line := range strings.Split(spec[start:end], "\n") {
		cells := strings.Split(line, "|")
		if len(cells) != 5 || !strings.Contains(cells[1], "`admin.") {
			continue
		}
		var keys []string
		prefix := ""
		for _, m := range ticked.FindAllStringSubmatch(cells[1], -1) {
			key := m[1]
			if key == "*.read" {
				continue
			}
			if strings.HasPrefix(key, ".") {
				key = prefix + key
			} else {
				prefix = key[:strings.LastIndex(key, ".")]
			}
			keys = append(keys, key)
		}
		var implies []string
		for _, m := range ticked.FindAllStringSubmatch(cells[2], -1) {
			implies = append(implies, m[1])
		}
		if strings.TrimSpace(cells[2]) != "–" && len(implies) == 0 {
			t.Fatalf("unparsed implies cell %q", cells[2])
		}
		scope := strings.TrimSpace(cells[3])
		nodeScoped := strings.HasPrefix(scope, "yes")
		if !nodeScoped && !strings.HasPrefix(scope, "no") && !strings.HasPrefix(scope, "`admin.activity.ips`") {
			t.Fatalf("unparsed node-scoped cell %q", scope)
		}
		for _, key := range keys {
			if _, twice := rows[key]; twice {
				t.Fatalf("%s listed twice", key)
			}
			rows[key] = implicationRow{implies: implies, nodeScoped: nodeScoped}
		}
	}
	return rows
}

// D30: the generator's table is § Permission implications row by row, and
// the generated catalog carries exactly it (implies, node_scoped) for every
// admin key; read keys imply nothing and follow their pair.
func TestSPEC0010PermissionImplicationsMatchSpec(t *testing.T) {
	spec := specImplicationRows(t)
	if len(spec) != len(normativeImplications) || len(spec) != 28 {
		t.Fatalf("spec rows %d, generator rows %d", len(spec), len(normativeImplications))
	}
	for key, want := range spec {
		got, ok := normativeImplications[key]
		if !ok || !slices.Equal(got.implies, want.implies) || got.nodeScoped != want.nodeScoped {
			t.Errorf("%s: generator %+v, spec %+v", key, got, want)
		}
	}
	for _, key := range permissions.All() {
		d, _ := permissions.Describe(key)
		if d.Scope != permissions.AdminScope {
			if len(d.Implies) > 0 || d.NodeScoped {
				t.Errorf("server key %s carries SPEC-0010 fields", key)
			}
			continue
		}
		row, listed := implicationRowFor(string(key))
		if !listed {
			if d.Action != "read" {
				t.Errorf("%s is not in § Permission implications", key)
			}
			row = implicationRow{nodeScoped: readKeyNodeScoped(string(key))}
		}
		var implies []string
		for _, p := range d.Implies {
			implies = append(implies, string(p))
		}
		if !slices.Equal(implies, row.implies) || d.NodeScoped != row.nodeScoped {
			t.Errorf("%s = implies %v node_scoped %t, table %+v", key, d.Implies, d.NodeScoped, row)
		}
	}
	// D30 AC: a key with only admin.servers.suspend can read servers and
	// nothing else; manage implies read; reads and specials imply nothing.
	for _, c := range []struct {
		keys []permissions.Permission
		want []permissions.Permission
	}{
		{[]permissions.Permission{permissions.AdminServersSuspend}, []permissions.Permission{permissions.AdminServersRead, permissions.AdminServersSuspend}},
		{[]permissions.Permission{permissions.AdminUsersSetup}, []permissions.Permission{permissions.AdminUsersRead, permissions.AdminUsersSetup}},
		{[]permissions.Permission{permissions.AdminSettingsManage, permissions.AdminNodesManage}, []permissions.Permission{permissions.AdminNodesManage, permissions.AdminNodesRead, permissions.AdminSettingsManage, permissions.AdminSettingsRead}},
		{[]permissions.Permission{permissions.AdminHealthRead, permissions.AdminAuditRead}, []permissions.Permission{permissions.AdminAuditRead, permissions.AdminHealthRead}},
		{[]permissions.Permission{permissions.ServerFilesUpdate}, []permissions.Permission{permissions.ServerFilesUpdate}},
	} {
		if got := permissions.Expand(c.keys...); !slices.Equal(got, c.want) {
			t.Errorf("Expand(%v) = %v, want %v", c.keys, got, c.want)
		}
	}
	if implied := permissions.Implied(permissions.AdminServersCreate); len(implied) != 1 || implied[0] != permissions.AdminServersRead {
		t.Errorf("Implied(admin.servers.create) = %v", implied)
	}
	implied := permissions.Implied(permissions.AdminServersCreate)
	implied[0] = permissions.AdminUsersManage
	if permissions.Implied(permissions.AdminServersCreate)[0] != permissions.AdminServersRead {
		t.Fatal("Implied returns the catalog's own slice")
	}
}

// Negative case 1 (D3, D30): implies only within a scope, no cycles, and
// the table enforced; one broken catalog fixture per rule.
func TestAttackSPEC0010ImplicationValidator(t *testing.T) {
	base := contractText(t, "contracts/permissions.yaml")
	entry := func(key, scope, action string, extra string) string {
		group := strings.Split(key, ".")[1]
		return fmt.Sprintf("  - key: %s\n    group: %s\n    action: %s\n    scope: %s\n    description_en: Fixture.\n    description_de: Fixture.\n    grantable_to: [admin_role, api_key]\n%s", key, group, action, scope, extra)
	}
	suspend := "    description_de: Beliebige Server sperren und entsperren.\n    grantable_to: [admin_role, api_key]\n    implies: [admin.servers.read]\n    node_scoped: true\n"
	if strings.Count(base, suspend) != 1 {
		t.Fatal("admin.servers.suspend anchor")
	}
	for _, tc := range []struct{ name, text, want string }{
		// Structural checks (every catalog, checkImplicationGraph).
		{"cycle", base + entry("admin.cycle.read", "admin", "read", "    implies: [admin.cycle.write]\n") + entry("admin.cycle.write", "admin", "write", "    implies: [admin.cycle.read]\n"), "form a cycle"},
		{"cross scope", base + entry("admin.cross.manage", "admin", "manage", "    implies: [server.files.read]\n"), "across scopes"},
		{"unknown key", base + entry("admin.ghost.manage", "admin", "manage", "    implies: [admin.ghost.read]\n"), "unknown permission"},
		{"self", base + entry("admin.self.manage", "admin", "manage", "    implies: [admin.self.manage]\n"), "implies itself"},
		{"duplicate", replaceOnce(t, base, suspend, strings.Replace(suspend, "[admin.servers.read]", "[admin.servers.read, admin.servers.read]", 1)), "twice"},
		{"unsorted", replaceOnce(t, base, suspend, strings.Replace(suspend, "[admin.servers.read]", "[admin.servers.read, admin.servers.details]", 1)), "sorted"},
		{"not grantable to the holder", strings.Replace(base, "    grantable_to: [admin_role]\n    implies: [admin.api_keys.read]\n", "    grantable_to: [admin_role, api_key]\n    implies: [admin.api_keys.read]\n", 1), "not grantable to api_key"},
		{"node-scoped server key", replaceOnce(t, base, "  - key: server.console.read\n    group: console\n    action: read\n    scope: server\n    description_en: Read the server console.\n    description_de: Serverkonsole lesen.\n    grantable_to: [subuser, admin_role, api_key]\n", "  - key: server.console.read\n    group: console\n    action: read\n    scope: server\n    description_en: Read the server console.\n    description_de: Serverkonsole lesen.\n    grantable_to: [subuser, admin_role, api_key]\n    node_scoped: true\n"), "admin permissions only"},
		{"node_scoped false", replaceOnce(t, base, suspend, strings.Replace(suspend, "node_scoped: true", "node_scoped: false", 1)), "node_scoped must be true or absent"},
		// The table (current catalog, checkPermissionImplications).
		{"missing implication", replaceOnce(t, base, suspend, strings.Replace(suspend, "    implies: [admin.servers.read]\n", "", 1)), "§ Permission implications lists [admin.servers.read]"},
		{"extra implication", replaceOnce(t, base, suspend, strings.Replace(suspend, "[admin.servers.read]", "[admin.servers.read, admin.users.read]", 1)), "§ Permission implications lists [admin.servers.read]"},
		{"wrong node scope", replaceOnce(t, base, suspend, strings.Replace(suspend, "    node_scoped: true\n", "", 1)), "node_scoped false"},
		{"key outside the table", base + entry("admin.reports.export", "admin", "export", ""), "must be a row of § Permission implications"},
		{"manage key without its read", base + entry("admin.reports.manage", "admin", "manage", ""), "must be a row of § Permission implications"},
		{"read key with an implication", base + entry("admin.reports.read", "admin", "read", "    implies: [admin.users.read]\n"), "§ Permission implications lists []"},
		{"server key with an implication", base + "  - key: server.fixture.write\n    group: fixture\n    action: write\n    scope: server\n    description_en: Fixture.\n    description_de: Fixture.\n    grantable_to: [subuser, admin_role, api_key]\n    implies: [server.files.read]\n", "server permissions imply nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries, err := parsePermissions(strings.NewReader(tc.text))
			if err == nil {
				err = checkPermissionImplications(entries)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// The current catalog passes both checks.
	entries, err := parsePermissions(strings.NewReader(base))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPermissionImplications(entries); err != nil {
		t.Fatal(err)
	}
}

// D25, D31, D11, D17: one broken fixture per new OpenAPI rule
// (x-halvo-dominance, x-halvo-widgets, routes outside /api/).
func TestAttackSPEC0010AnnotationValidator(t *testing.T) {
	base := contractText(t, "contracts/openapi/panel.yaml")
	access, err := parseAccess(strings.NewReader(contractText(t, accessSource)))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parsePermissions(strings.NewReader(contractText(t, "contracts/permissions.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"target mutation without dominance", inOperation(t, base, "updateAdminUser", "      x-halvo-dominance: true\n", ""), "needs x-halvo-dominance"},
		{"setup resend without dominance", inOperation(t, base, `"resendAdminAccountSetup"`, "      x-halvo-dominance: true\n", ""), "needs x-halvo-dominance"},
		{"dominance on a read", inOperation(t, base, "getAdminUser", "      x-halvo-access: application\n", "      x-halvo-access: application\n      x-halvo-dominance: true\n"), "marks only mutations"},
		{"dominance outside the user routes", inOperation(t, base, "updateRole", "      x-halvo-access: application\n", "      x-halvo-access: application\n      x-halvo-dominance: true\n"), "marks only mutations"},
		{"dominance false", inOperation(t, base, "deleteAdminUser", "x-halvo-dominance: true", "x-halvo-dominance: false"), "must be true"},
		{"dominance without its code", inOperation(t, base, "deleteAdminUser", "target_not_dominated, ", ""), `shared code "target_not_dominated"`},
		{"dashboard without widgets", inOperation(t, base, "getAdminDashboard", "      x-halvo-widgets:\n", "      x-halvo-unused:\n"), "unknown extension"},
		{"widget missing", inOperation(t, base, "getAdminDashboard", "        onboarding_mail: {permission: admin.settings.read, node_filter: false}\n", ""), "every optional response property needs a widget permission"},
		{"widget for a required property", inOperation(t, base, "getAdminDashboard", "        nodes: {permission", "        panel_version: {permission: admin.nodes.read, node_filter: false}\n        nodes: {permission"), "not an optional property"},
		{"widget with a server key", inOperation(t, base, "getAdminDashboard", "health: {permission: admin.health.read", "health: {permission: server.details.read"), "catalog admin permission"},
		{"widget without node_filter", inOperation(t, base, "getAdminDashboard", "health: {permission: admin.health.read, node_filter: false}", "health: {permission: admin.health.read}"), "exactly permission and node_filter"},
		{"widgets with an operation permission", inOperation(t, base, "getAdminDashboard", "      x-halvo-permission: none\n", "      x-halvo-permission: admin.health.read\n"), "with x-halvo-permission none has widgets"},
		{"widgets on a client route", inOperation(t, base, "getClientDashboard", "      x-halvo-access: client\n", "      x-halvo-access: client\n      x-halvo-widgets:\n        servers: {permission: admin.servers.read, node_filter: true}\n"), "only a GET on /api/application/"},
		{"widgets without forbidden", inOperation(t, base, "getAdminDashboard", "bad_request, forbidden, ", "bad_request, "), `shared code "forbidden"`},
		{"node filter on a node-independent key", inOperation(t, base, "getAdminDashboard", "users: {permission: admin.users.read, node_filter: false}", "users: {permission: admin.users.read, node_filter: true}"), "is not node-scoped"},
		{"unlisted path outside /api", replaceOnce(t, base, "  /health/live:\n", "  /metrics:\n"), "outside /api/"},
		{"root route with a session", inOperation(t, base, "getHealthLive", "      security: []\n", "      security:\n        - session: []\n"), "outside /api/ is an unauthenticated GET"},
		{"root route with a permission", inOperation(t, base, "getBrandingLogo", "x-halvo-permission: none", "x-halvo-permission: admin.settings.read"), "outside /api/ is an unauthenticated GET"},
		{"root route in a session class", inOperation(t, base, "getHealthProbe", "x-halvo-access: public", "x-halvo-access: primary_login"), "routes outside /api/ are public"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operations, err := validateOpenAPIText(t, tc.text)
			if err == nil {
				err = checkOperationAccess(operations, access)
			}
			if err == nil {
				err = checkAdminAnnotations(operations, entries)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// D25, D31: the generated dominance set and dashboard widgets.
func TestSPEC0010DominanceAndWidgets(t *testing.T) {
	var dominance []string
	for _, rule := range permissions.Rules() {
		if permissions.RequiresDominance(rule.OperationID) {
			dominance = append(dominance, rule.OperationID)
		}
	}
	if want := []string{"deleteAdminUser", "deleteAdminUserApiKey", "deleteAdminUserAvatar", "deleteAdminUserSshKey", "resendAdminAccountSetup", "resetAdminUserMfa", "sendAdminUserPasswordReset", "setAdminUserRoot", "setAdminUserServersSuspension", "unlinkAdminUserIdentity", "updateAdminUser", "updateAdminUserPreferences"}; !slices.Equal(dominance, want) {
		t.Errorf("dominance set %v, want %v", dominance, want)
	}
	for _, id := range dominance {
		if codes, _ := apierrors.OperationErrors(id); !slices.Contains(codes, "target_not_dominated") {
			t.Errorf("%s lacks target_not_dominated", id)
		}
	}
	want := []permissions.Widget{
		{Property: "nodes", Permission: permissions.AdminNodesRead, NodeFilter: true},
		{Property: "servers", Permission: permissions.AdminServersRead, NodeFilter: true},
		{Property: "users", Permission: permissions.AdminUsersRead},
		{Property: "admins_without_mfa", Permission: permissions.AdminUsersRead},
		{Property: "health", Permission: permissions.AdminHealthRead},
		{Property: "onboarding_nodes", Permission: permissions.AdminNodesManage},
		{Property: "onboarding_eggs", Permission: permissions.AdminEggsManage},
		{Property: "onboarding_backup_target", Permission: permissions.AdminSettingsRead},
		{Property: "onboarding_mail", Permission: permissions.AdminSettingsRead},
	}
	if got := permissions.OperationWidgets("getAdminDashboard"); !slices.Equal(got, want) {
		t.Errorf("widgets %+v", got)
	}
	if permissions.OperationWidgets("getClientDashboard") != nil || permissions.OperationWidgets("getNode") != nil {
		t.Error("only the admin dashboard has widgets")
	}
	// Root and API-key holders: root flag changes and the health token are
	// auth trust (human root in sudo, D25, D35); the admin user mutations
	// and role routes are the application class.
	for id, class := range map[string]permissions.RouteClass{
		"setAdminUserRoot": permissions.ClassAuthTrust, "rotateHealthToken": permissions.ClassAuthTrust,
		"updateAdminUser": permissions.ClassApplication, "resetAdminUserMfa": permissions.ClassApplication,
		"getHealthProbe": permissions.ClassPublic, "getBrandingLogo": permissions.ClassPublic, "getClientDashboard": permissions.ClassClient,
	} {
		if got, _ := permissions.OperationClass(id); got != class {
			t.Errorf("%s class %s, want %s", id, got, class)
		}
	}
}

// Negative case 1 (D11, D35): /health is documented as unauthenticated with
// the token header, 404 without it, 503 with only check IDs; /health/live
// has no token.
func TestSPEC0010HealthEndpointDocumented(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(document, "paths")
	probe := operationNode(t, paths, "getHealthProbe")
	if security := lookup(probe, "security"); security == nil || len(security.Content) != 0 {
		t.Fatal("/health must declare security: []")
	}
	param := lookup(lookup(lookup(document, "components"), "parameters"), "HealthToken")
	if v, _ := stringValue(lookup(param, "name")); v != "X-Halvo-Health-Token" || lookup(param, "in").Value != "header" || lookup(param, "required").Value != "false" {
		t.Fatalf("health token header = %v", param)
	}
	refs := names(lookup(probe, "parameters"))
	if p := lookup(probe, "parameters"); p == nil || len(p.Content) != 1 || lookup(p.Content[0], "$ref").Value != "#/components/parameters/HealthToken" {
		t.Fatalf("/health parameters %v", refs)
	}
	description := lookup(probe, "description").Value
	for _, text := range []string{"constant time", "wrong single header value", "404 not_found", "no oracle", "fail closed", "repeated X-Halvo-Health-Token header", "422 validation_failed", "503", "no details beyond check IDs", "60 requests per minute"} {
		if !strings.Contains(description, text) {
			t.Errorf("/health description lacks %q", text)
		}
	}
	// D52 (cross-review F3): the router answers a repeated header 422 before
	// the handler, so the operation lists the code and both texts say so.
	if codes, _ := apierrors.OperationErrors("getHealthProbe"); !slices.Contains(codes, "validation_failed") {
		t.Error("/health must list validation_failed for a repeated header")
	}
	if d := lookup(param, "description").Value; !strings.Contains(d, "every single header value other than the current token answers 404") || !strings.Contains(d, "repeated header 422 validation_failed") {
		t.Errorf("HealthToken description %q", d)
	}
	responses := lookup(probe, "responses")
	for _, status := range []string{"200", "503"} {
		if ref := lookup(lookup(lookup(lookup(lookup(responses, status), "content"), "application/json"), "schema"), "$ref"); ref == nil || ref.Value != componentPrefix+"HealthProbe" {
			t.Errorf("/health %s body", status)
		}
	}
	schemas := lookup(lookup(document, "components"), "schemas")
	if got := mappingKeys(lookup(lookup(schemas, "HealthProbe"), "properties")); !slices.Equal(got, []string{"status", "failed"}) {
		t.Errorf("HealthProbe carries %v (only status and check IDs, D11)", got)
	}
	if got := names(lookup(lookup(lookup(lookup(schemas, "HealthProbe"), "properties"), "status"), "enum")); !slices.Equal(got, []string{"ok", "failing", "stale"}) {
		t.Errorf("HealthProbe.status %v", got)
	}
	live := operationNode(t, paths, "getHealthLive")
	if lookup(live, "parameters") != nil || len(lookup(live, "security").Content) != 0 {
		t.Error("/health/live takes no token and no session")
	}
	// D35: the token is shown once and never readable afterwards.
	read := readSchemaNames(t, document)
	if read["HealthTokenCreated"] {
		t.Error("HealthTokenCreated is reachable from a GET response")
	}
	token := lookup(lookup(lookup(schemas, "HealthTokenCreated"), "properties"), "token")
	if lookup(token, "readOnly") == nil || lookup(token, "readOnly").Value != "true" {
		t.Error("HealthTokenCreated.token must be readOnly")
	}
	for _, schema := range []string{"AdminUserCreate", "AdminUserUpdate"} {
		if p := lookup(lookup(lookup(schemas, schema), "properties"), "password"); lookup(p, "writeOnly") == nil || lookup(p, "writeOnly").Value != "true" {
			t.Errorf("%s.password must be writeOnly", schema)
		}
	}
	for _, schema := range []string{"AdminUser", "Role", "HealthReport", "AdminDashboard", "PanelLogPage", "BrandingAssetInfo"} {
		for _, field := range mappingKeys(lookup(lookup(schemas, schema), "properties")) {
			if slices.Contains([]string{"password", "token", "secret", "key", "totp_secret", "recovery_codes"}, field) {
				t.Errorf("read model %s carries %s (S-13)", schema, field)
			}
		}
	}
}

// D18, D49: the added settings keys and their bounds; app.logo,
// app.favicon and health.token are not store keys; TASK-0080's keys stay.
func TestSPEC0010Settings(t *testing.T) {
	for key, want := range map[settings.Key]struct {
		typ      string
		def      any
		min, max int64
		values   []string
	}{
		settings.AppName:                    {"string", "Halvo", 0, 0, []string{}},
		settings.AppDebug:                   {"bool", false, 0, 0, []string{}},
		settings.AppUnits:                   {"enum", "binary", 0, 0, []string{"binary", "decimal"}},
		settings.AppDefaultNavigation:       {"enum", "sidebar", 0, 0, []string{"sidebar", "top"}},
		settings.AppDefaultConsoleFont:      {"enum", "system", 0, 0, []string{"system", "jetbrains_mono", "fira_code", "source_code_pro", "ibm_plex_mono"}},
		settings.DaemonConnectTimeout:       {"int", 5, 1, 60, []string{}},
		settings.DaemonRequestTimeout:       {"int", 30, 1, 600, []string{}},
		settings.ServersDescriptionEditable: {"bool", true, 0, 0, []string{}},
		settings.BackupsThrottleLimit:       {"int", 2, 1, 1000, []string{}},
		settings.BackupsThrottlePeriod:      {"int", 600, 0, 86400, []string{}},
		settings.LogsRetentionDays:          {"int", 14, 1, 90, []string{}},
	} {
		d, ok := settings.Describe(key)
		if !ok || d.Type != want.typ || fmt.Sprint(d.Default) != fmt.Sprint(want.def) || d.Min != want.min || d.Max != want.max || !slices.Equal(d.Values, want.values) || d.Secret || d.RootOnly {
			t.Errorf("%s = %+v", key, d)
		}
	}
	if d, _ := settings.Describe(settings.AppName); d.MaxLen != 64 {
		t.Errorf("app.name max_len %d", d.MaxLen)
	}
	for _, key := range []settings.Key{"app.logo", "app.favicon", "health.token"} {
		if _, ok := settings.Describe(key); ok {
			t.Errorf("%s must not be a settings key (D17, D49: database rows)", key)
		}
	}
	frozen, err := parseSettings(strings.NewReader(contractText(t, spec0009Baseline+"/settings.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	current, err := parseSettings(strings.NewReader(contractText(t, "contracts/settings.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	now := map[string]settingEntry{}
	for _, e := range current {
		now[e.Key] = e
	}
	for _, e := range frozen {
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(withoutTask0514Value(now[e.Key]))
		if string(a) != string(b) {
			t.Errorf("frozen SPEC-0009 key %s changed", e.Key)
		}
	}
	if len(current) != len(frozen)+spec0010SettingCount+spec0011SettingCount+spec0012SettingCount+spec0014SettingCount+spec0012D56SettingCount+task0509SettingCount+task0512SettingCount+task0514SettingCount+task0614SettingCount {
		t.Errorf("%d settings, want %d + %d + %d + %d + %d + %d", len(current), len(frozen), spec0010SettingCount, spec0011SettingCount, spec0012SettingCount, spec0014SettingCount, spec0012D56SettingCount)
	}
}

// D21, D50, SPEC-0009 D75: the admin events, the role subject type and the
// frozen SPEC-0009 events unchanged.
func TestSPEC0010ActivityDelta(t *testing.T) {
	baseline, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0009Baseline+"/activity.yaml")))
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
		b, _ := json.Marshal(withoutLaterEventChanges(now[e.Name]))
		if string(a) != string(b) {
			t.Errorf("frozen event %s changed", e.Name)
		}
	}
	// SPEC-0010 records every new write operation: it adds nothing to
	// not_recorded (the SPEC-0010 operations are checked below by name), and
	// no earlier entry is lost. Later specs' additions are theirs to check.
	for _, id := range baseline.NotRecorded {
		if !slices.Contains(current.NotRecorded, id) {
			t.Errorf("not_recorded lost %s", id)
		}
	}
	if len(spec0010Events) != spec0010EventCount {
		t.Fatalf("%d SPEC-0010 events, want %d", len(spec0010Events), spec0010EventCount)
	}
	for name, want := range spec0010Events {
		e, ok := now[name]
		if !ok || !slices.Equal(e.Subjects, want.subjects) || e.EmittedBy != want.emittedBy || e.Scope != "admin" || e.NodeAllowed || e.Mail != nil || !e.Webhook {
			t.Errorf("%s = %+v", name, e)
		}
	}
	if p := now["admin:role.update"].Properties["changed"]; p.Type != "string_list" {
		t.Error("admin:role.update carries changed: string_list")
	}
	if p := now["admin:user.update"].Properties["changed"]; p.Type != "string_list" {
		t.Error("admin:user.update carries changed: string_list (field names, never values)")
	}
	if got, ok := activity.SubjectPrefix("role"); !ok || got != string(ids.Role) {
		t.Errorf("subject role prefix %q", got)
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	if !slices.Contains(names(lookup(lookup(schemas, "ActivitySubjectType"), "enum")), "role") {
		t.Error("ActivitySubjectType lacks role")
	}
	// Branding records the existing settings event (D50).
	for _, id := range []string{"uploadBrandingAsset", "deleteBrandingAsset"} {
		description := lookup(operationNode(t, lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths"), id), "description").Value
		if !strings.Contains(description, "admin:settings.update with the key app.logo or app.favicon") {
			t.Errorf("%s does not record admin:settings.update", id)
		}
	}
}

// D42, D46: NodeSettings.sftp_read_only = 11 on v1.8, every other number
// unchanged; the OpenAPI node settings and state of D46.
func TestSPEC0010NodeLinkAmendment(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	settingsMessage := file.Messages().ByName("NodeSettings")
	f := settingsMessage.Fields().ByNumber(11)
	if f == nil || f.Name() != "sftp_read_only" || f.Kind() != protoreflect.BoolKind || f.Cardinality() != protoreflect.Optional || f.HasPresence() {
		t.Fatalf("NodeSettings.11 = %v", f)
	}
	for number, name := range map[protoreflect.FieldNumber]protoreflect.Name{
		5: "backup_upload_limit_kib", 6: "backup_download_limit_kib", 7: "backup_local_max_bytes",
		10: "container_access", 12: "protected_tuples", 13: "settings_revision",
	} {
		if got := settingsMessage.Fields().ByNumber(number); got == nil || got.Name() != name {
			t.Errorf("NodeSettings.%d moved", number)
		}
	}
	for _, number := range []protoreflect.FieldNumber{8, 9} {
		if settingsMessage.Fields().ByNumber(number) != nil {
			t.Errorf("NodeSettings.%d must stay free", number)
		}
	}
	// SPEC-0013 D28 adds field 14 (macvlan, TestSPEC0013NodeLinkNumbers),
	// SPEC-0014 D13 field 15 (pull_disabled, TestSPEC0014NodeLinkNumbers).
	if settingsMessage.Fields().Len() != 13+spec0012D58SettingsFieldCount+task0508NodeSettingsFieldCount+task0509NodeSettingsFieldCount+task0511NodeSettingsFieldCount+len(strings.Fields(task0512NodeSettingsFieldNames)) {
		t.Errorf("NodeSettings has %d fields", settingsMessage.Fields().Len())
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, requirement := range []string{"additive amendment of the unreleased v1.8, no\n  // version change", "fails its next WriteAt and is discarded at\n  // Close without publishing"} {
		if !strings.Contains(text, requirement) {
			t.Errorf("proto comment lacks %q", requirement)
		}
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	if p := lookup(lookup(lookup(schemas, "NodeSettings"), "properties"), "sftp_read_only"); p == nil || lookup(p, "type").Value != "boolean" {
		t.Error("NodeSettings.sftp_read_only")
	}
	if p := lookup(lookup(lookup(schemas, "NodeSettingsUpdate"), "properties"), "sftp_read_only"); p == nil || !slices.Equal(names(lookup(p, "type")), []string{"boolean", "null"}) {
		t.Error("NodeSettingsUpdate.sftp_read_only")
	}
	state := lookup(lookup(lookup(schemas, "Node"), "properties"), "sftp_read_only_state")
	if got := names(lookup(state, "enum")); !slices.Equal(got, []string{"off", "pending", "applied"}) {
		t.Errorf("Node.sftp_read_only_state %v (D46: no unsupported)", got)
	}
	for _, schema := range []string{"Node", "NodeSettings", "NodeSettingsUpdate"} {
		if slices.Contains(names(lookup(lookup(schemas, schema), "required")), "sftp_read_only") || slices.Contains(names(lookup(lookup(schemas, schema), "required")), "sftp_read_only_state") {
			t.Errorf("%s: the SPEC-0010 fields stay optional (additive)", schema)
		}
	}
}

// D46: the contract is additive to the frozen SPEC-0009 tree (TASK-0080),
// the re-annotation allowlist is exact, and mutations of frozen operations
// are refused.
func TestAttackSPEC0010FrozenBaseline(t *testing.T) {
	base, err := loadBaseline(baselineInputs{
		openAPI:     strings.NewReader(contractText(t, spec0009OpenAPIFile)),
		errors:      strings.NewReader(contractText(t, spec0009ErrorsFile)),
		permissions: strings.NewReader(contractText(t, spec0009PermissionsFile)),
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
	if len(permissionReannotations) != 15 {
		t.Fatalf("%d re-annotations", len(permissionReannotations))
	}
	for id, move := range permissionReannotations {
		if !strings.HasSuffix(move[0], ".manage") || move[1] != strings.TrimSuffix(move[0], ".manage")+".read" {
			t.Errorf("%s: %v is not a manage → read move", id, move)
		}
	}
	for _, tc := range []struct{ name, text, want string }{
		{"read moved to an unrelated key", inOperation(t, text, "getNode", "x-halvo-permission: admin.nodes.read", "x-halvo-permission: admin.servers.read"), "getNode changed its security or permission"},
		{"read not on the allowlist", inOperation(t, text, "getEggImport", "x-halvo-permission: admin.eggs.manage", "x-halvo-permission: admin.eggs.read"), "getEggImport changed its security or permission"},
		{"write moved to read", inOperation(t, text, "updateNodeSettings", "x-halvo-permission: admin.nodes.manage", "x-halvo-permission: admin.nodes.read"), "updateNodeSettings changed its security or permission"},
		{"frozen code dropped", inOperation(t, text, `"resendAdminAccountSetup"`, "\"mail_not_configured\", ", ""), "no longer lists the error code mail_not_configured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkAdditive(base, load(tc.text)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// Implications may be added to a key of an older catalog, never changed
	// once set.
	now := load(text)
	idx := slices.IndexFunc(now.permissions, func(p permissionEntry) bool { return p.Key == "admin.nodes.manage" })
	frozen10 := &contractState{document: now.document, operations: now.operations, errors: now.errors, permissions: slices.Clone(now.permissions)}
	changed := slices.Clone(now.permissions)
	changed[idx].Implies = []string{"admin.nodes.read", "admin.servers.read"}
	if err := checkAdditive(frozen10, &contractState{document: now.document, operations: now.operations, errors: now.errors, permissions: changed}); err == nil || !strings.Contains(err.Error(), "permission admin.nodes.manage changed") {
		t.Fatalf("a changed implication was accepted: %v", err)
	}
}

// The SPEC-0009 baseline is integration/m5's tree at cdab690.
func TestSPEC0009BaselineHashes(t *testing.T) {
	var hashes map[string]string
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0009-baseline-hashes.json")), &hashes); err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 8 {
		t.Fatalf("%d pinned baseline files, want 8", len(hashes))
	}
	for file, want := range hashes {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0009Baseline+"/"+file)))); got != want {
			t.Errorf("%s hash %s, want %s", file, got, want)
		}
	}
}

// D49 and the access matrix: no SPEC-0010 operation adds an access class;
// the public row already names /health and /branding.
func TestSPEC0010AccessMatrixUnchanged(t *testing.T) {
	if withoutSpec0012AccessClass(t, contractText(t, accessSource)) != contractText(t, spec0009Baseline+"/access.yaml") {
		t.Error("contracts/access.yaml changed; SPEC-0010 uses the SPEC-0009 classes")
	}
}

// D52 (TASK-0090 cross-review F1, F2, F4): role narrowing needs dominance
// over every holder; dominance counts the target's server-scope access; the
// health refresh is limited per actor and coalesced, never a global key.
func TestSPEC0010CrossReviewAnnotations(t *testing.T) {
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for id, texts := range map[string][]string{
		"updateRole":              {"dominates every current holder", "D52", "403 target_not_dominated"},
		"updateAdminUser":         {"server-scope access", "owning a server or holding subuser grants", "admin.servers.read", "self is its creator"},
		"deleteAdminUser":         {"server-scope access", "D52"},
		"resetAdminUserMfa":       {"server-scope access", "D52"},
		"setAdminUserRoot":        {"server-scope access", "D52"},
		"resendAdminAccountSetup": {"server-scope access", "D52"},
		"refreshAdminHealth":      {"per actor", "never a global key", "coalesced"},
		"getPanelLogPage":         {"part is validated as 0–9", "client IP addresses"},
		"deletePanelLog":          {"UTC"},
	} {
		description := lookup(operationNode(t, paths, id), "description").Value
		for _, text := range texts {
			if !strings.Contains(description, text) {
				t.Errorf("%s description lacks %q", id, text)
			}
		}
	}
	if codes, _ := apierrors.OperationErrors("updateRole"); !slices.Contains(codes, "target_not_dominated") {
		t.Error("updateRole lists target_not_dominated (D52)")
	}
	if permissions.RequiresDominance("updateRole") {
		t.Error("x-halvo-dominance stays on the user routes; updateRole enforces D52 in its handler")
	}
	if d, _ := permissions.Describe(permissions.AdminLogsRead); !strings.Contains(d.DescriptionEN, "client IP addresses") || !strings.Contains(d.DescriptionDE, "Client-IP-Adressen") {
		t.Error("admin.logs.read must say that logs include client IP addresses (F7)")
	}
	if d, _ := activity.Describe(activity.AdminUserDelete); d.Properties["username"].Type != "string" {
		t.Error("admin:user.delete keeps the former username (N2)")
	}
}
