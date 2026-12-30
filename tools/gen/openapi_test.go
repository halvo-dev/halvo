package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/tools/internal/notes"
)

// contractText reads a repository file. Specs are internal notes
// (TASK-0324): they resolve at the root, else under $HALVO_INTERNAL_DIR, and
// a test that compares a spec with the contracts is skipped without them.
func contractText(t *testing.T, name string) string {
	t.Helper()
	if strings.HasPrefix(name, "specs/") {
		data, err := os.ReadFile(filepath.Join("../..", notes.Require(t, "../..", name)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	data, err := fs.ReadFile(os.DirFS("../.."), name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func catalogSets(t *testing.T) (errorCodes, permissionKeys map[string]bool) {
	t.Helper()
	entries, err := parseErrors(strings.NewReader(contractText(t, "contracts/errors.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	permissionEntries, err := parsePermissions(strings.NewReader(contractText(t, "contracts/permissions.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	return keySet(entries, func(e errorEntry) string { return e.Code }), keySet(permissionEntries, func(p permissionEntry) string { return p.Key })
}

func validateOpenAPIText(t *testing.T, text string) ([]operation, error) {
	t.Helper()
	errorCodes, permissionKeys := catalogSets(t)
	document, err := loadOpenAPI([]byte(text))
	if err != nil {
		return nil, err
	}
	return validateOperations(document, errorCodes, permissionKeys)
}

// inOperation replaces old with new inside one operation's block, from its
// operationId up to the next operationId, so a fixture changes exactly one
// operation of the real contract.
func inOperation(t *testing.T, text, operationID, old, new string) string {
	t.Helper()
	start := strings.Index(text, "operationId: "+operationID+"\n")
	if start < 0 {
		t.Fatalf("operation %s not found", operationID)
	}
	end := len(text)
	if next := strings.Index(text[start+1:], "operationId: "); next >= 0 {
		end = start + 1 + next
	}
	block := text[start:end]
	if !strings.Contains(block, old) {
		t.Fatalf("operation %s does not contain %q", operationID, old)
	}
	return text[:start] + strings.Replace(block, old, new, 1) + text[end:]
}

func replaceOnce(t *testing.T, text, old, new string) string {
	t.Helper()
	if strings.Count(text, old) != 1 {
		t.Fatalf("fixture anchor %q is not unique", old)
	}
	return strings.Replace(text, old, new, 1)
}

func TestContractOperationsValidate(t *testing.T) {
	operations, err := validateOpenAPIText(t, contractText(t, "contracts/openapi/panel.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, op := range operations {
		ids = append(ids, op.ID)
	}
	want := []string{"changePassword", "confirmEggImport", "createConsoleToken", "createEgg", "createEggImport", "createEnrollmentToken", "createFilesToken", "createNode", "createServer", "deleteEgg", "getAdminServer", "getEgg", "getEggImport", "getHealth", "getNode", "getServer", "getSession", "getSftpDetails", "listEggs", "listNodes", "listServers", "login", "logout", "powerServer", "refreshEgg", "reinstallServer", "updateEgg", "updateNodeSettings", "updateServerResources"}
	for id := range spec0008Operations {
		want = append(want, id)
	}
	for _, op := range spec0009Manifest {
		want = append(want, op.ID)
	}
	for _, op := range spec0010Manifest {
		want = append(want, op.ID)
	}
	for _, op := range spec0011Manifest {
		want = append(want, op.ID)
	}
	for _, op := range spec0012Manifest {
		want = append(want, op.ID)
	}
	for _, op := range spec0013Manifest {
		want = append(want, op.ID)
	}
	for _, op := range spec0014Manifest {
		want = append(want, op.ID)
	}
	for _, op := range task0148Manifest {
		want = append(want, op.ID)
	}
	for _, op := range spec0015D67Manifest {
		want = append(want, op.ID)
	}
	want = append(want, task0450IDs()...)
	for _, op := range task0218Manifest {
		want = append(want, op.ID)
	}
	for _, op := range task0222Manifest {
		want = append(want, op.ID)
	}
	for _, op := range task0343Manifest {
		want = append(want, op.ID)
	}
	want = append(want, task0491Operation.ID)
	for _, op := range slices.Concat(task0508Operations, task0509Operations, task0510Operations, task0511Operations, task0512Operations, task0514Operations, task0666Operations, task0704Operations) {
		want = append(want, op.ID)
	}
	for id := range spec0007Operations {
		want = append(want, id)
	}
	for id := range spec0006Operations {
		want = append(want, id)
	}
	for id := range spec0005Operations {
		want = append(want, id)
	}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("operations = %v", ids)
	}
	rows := expandOperations(operations)
	if len(rows) != len(want)+4 {
		t.Fatalf("expanded rows = %d, want four extra rows for enum and presence permissions", len(rows))
	}
}

// One broken fixture per validator rule (TASK-0007 AC-3, SPEC-0001 AC-06),
// plus the structural rules that keep an operation from escaping the gate.
// AC: SPEC-0001 AC-06
func TestOpenAPIValidatorRejects(t *testing.T) {
	base := contractText(t, "contracts/openapi/panel.yaml")
	byField := "      x-halvo-permission-by-field:\n        field: action\n        values:\n          start: server.power.start\n          stop: server.power.stop\n          restart: server.power.restart\n          kill: server.power.stop\n"
	tests := []struct {
		name, text, want string
	}{
		// SPEC-0001 AC-06 rules.
		{"missing permission", inOperation(t, base, "getNode", "      x-halvo-permission: admin.nodes.read\n", ""), "missing x-halvo-permission or x-halvo-permission-by-field"},
		{"missing permission on health", inOperation(t, base, "getHealth", "      x-halvo-permission: none\n", ""), "missing x-halvo-permission"},
		{"missing errors", inOperation(t, base, "getNode", "      x-halvo-errors: [account_suspended, api_key_ip_denied, api_key_not_allowed, bad_request, forbidden, internal, mfa_required, not_found, rate_limited, token_invalid, unauthorized, validation_failed]\n", ""), "missing x-halvo-errors"},
		{"both permission extensions", inOperation(t, base, "powerServer", byField, byField+"      x-halvo-permission: server.power.start\n"), "mutually exclusive"},
		{"unknown permission", inOperation(t, base, "getNode", "x-halvo-permission: admin.nodes.read", "x-halvo-permission: admin.nodes.manage_all"), "unknown permission"},
		{"unknown by-field permission", inOperation(t, base, "powerServer", "start: server.power.start", "start: server.power.reboot"), "unknown permission"},
		{"unknown error code", inOperation(t, base, "getNode", "x-halvo-errors: [account_suspended,", "x-halvo-errors: [no_such_code, account_suspended,"), "unknown error code"},
		{"by-field field not in body", inOperation(t, base, "powerServer", "field: action", "field: kind"), "not a required property"},
		{"by-field field not top-level", inOperation(t, base, "powerServer", "field: action", "field: action.kind"), "not a required property"},
		{"by-field field not required", replaceOnce(t, base, "required: [action]\n", "required: []\n"), "not a required property"},
		{"by-field field not a string", replaceOnce(t, base, "type: string\n          enum: [start, stop, restart, kill]", "type: integer\n          enum: [start, stop, restart, kill]"), "must be of type string"},
		{"by-field field without enum", replaceOnce(t, base, "type: string\n          enum: [start, stop, restart, kill]", "type: string"), "must have an enum"},
		{"by-field value unmapped", inOperation(t, base, "powerServer", "          stop: server.power.stop\n", ""), "is not mapped"},
		{"by-field value mapped twice", inOperation(t, base, "powerServer", "          stop: server.power.stop\n", "          stop: server.power.stop\n          stop: server.power.start\n"), "duplicate"},
		{"by-field value outside the enum", inOperation(t, base, "powerServer", "          stop: server.power.stop\n", "          stop: server.power.stop\n          suspend: server.power.start\n"), "not in the enum"},
		{"by-field none", inOperation(t, base, "powerServer", "stop: server.power.stop", "stop: none"), "none is not a permission here"},
		{"by-field optional body", inOperation(t, base, "powerServer", "      requestBody:\n        required: true\n", "      requestBody:\n        required: false\n"), "request body must be required"},
		{"by-field second content type", inOperation(t, base, "powerServer", "              $ref: '#/components/schemas/PowerRequest'\n", "              $ref: '#/components/schemas/PowerRequest'\n          application/x-www-form-urlencoded:\n            schema:\n              $ref: '#/components/schemas/PowerRequest'\n"), "exactly one application/json content"},
		{"by-field without body", inOperation(t, base, "createConsoleToken", "      x-halvo-permission: server.console.read\n", byField), "no request body"},
		{"by-field extra key", inOperation(t, base, "powerServer", "        field: action\n", "        field: action\n        default: start\n"), "exactly the keys field and values"},
		{"non-string permission", inOperation(t, base, "getNode", "x-halvo-permission: admin.nodes.read", "x-halvo-permission: [admin.nodes.manage]"), "must be a string"},
		{"empty errors", inOperation(t, base, "getNode", "x-halvo-errors: [account_suspended, api_key_ip_denied, api_key_not_allowed, bad_request, forbidden, internal, mfa_required, not_found, rate_limited, token_invalid, unauthorized, validation_failed]", "x-halvo-errors: []"), "non-empty list"},
		{"duplicate error code", inOperation(t, base, "getNode", "x-halvo-errors: [account_suspended,", "x-halvo-errors: [account_suspended, account_suspended,"), "duplicate error code"},
		{"numeric error code", inOperation(t, base, "getNode", "x-halvo-errors: [account_suspended,", "x-halvo-errors: [404, account_suspended,"), "must be strings"},
		// Shared codes (SPEC-0001 § Contract delta, common rules).
		{"missing internal", inOperation(t, base, "getHealth", "[internal, rate_limited]", "[rate_limited]"), `shared code "internal"`},
		{"missing rate_limited", inOperation(t, base, "getHealth", "[internal, rate_limited]", "[internal]"), `shared code "rate_limited"`},
		{"missing unauthorized", inOperation(t, base, "getSession", "[account_suspended, api_key_not_allowed, internal, mfa_required, rate_limited, unauthorized]", "[account_suspended, api_key_not_allowed, internal, mfa_required, rate_limited]"), `shared code "unauthorized"`},
		{"unauthorized without session", inOperation(t, base, "getHealth", "[internal, rate_limited]", "[internal, rate_limited, unauthorized]"), "unauthenticated operation lists unauthorized"},
		{"missing validation_failed", inOperation(t, base, "getNode", ", validation_failed]", "]"), `shared code "validation_failed"`},
		{"missing bad_request", inOperation(t, base, "login", "api_key_not_allowed, bad_request, ", "api_key_not_allowed, "), `shared code "bad_request"`},
		{"missing cross_origin_rejected", inOperation(t, base, "logout", "cross_origin_rejected, ", ""), `shared code "cross_origin_rejected"`},
		// Security, scope and structure.
		{"missing security", inOperation(t, base, "getNode", "      security:\n        - session: []\n        - apiKeyBearer: []\n", ""), "security must be declared explicitly"},
		{"unknown security scheme", inOperation(t, base, "getNode", "        - session: []\n", "        - bearer: []\n"), "security must be [], [{session: []}] or [{session: []}, {apiKeyBearer: []}]"},
		{"second security alternative", inOperation(t, base, "getNode", "        - apiKeyBearer: []\n", "        - {}\n"), "security must be [], [{session: []}] or [{session: []}, {apiKeyBearer: []}]"},
		{"third security alternative", inOperation(t, base, "getNode", "        - apiKeyBearer: []\n", "        - apiKeyBearer: []\n        - session: []\n"), "security must be [], [{session: []}] or [{session: []}, {apiKeyBearer: []}]"},
		{"session scheme not the cookie", replaceOnce(t, base, "      name: __Host-halvo_session\n", "      name: session\n"), "__Host-halvo_session cookie"},
		{"top-level security", replaceOnce(t, base, "paths:\n", "security: []\npaths:\n"), "top-level security"},
		{"application operation with none", inOperation(t, base, "getNode", "x-halvo-permission: admin.nodes.read", "x-halvo-permission: none"), "require an admin permission"},
		{"application operation with server permission", inOperation(t, base, "getNode", "x-halvo-permission: admin.nodes.read", "x-halvo-permission: server.details.read"), "require an admin permission"},
		{"unknown halvo extension", inOperation(t, base, "getNode", "      x-halvo-permission: admin.nodes.read\n", "      x-halvo-permission: admin.nodes.read\n      x-halvo-permissions: none\n"), "unknown extension"},
		{"missing operationId", replaceOnce(t, base, "      operationId: getNode\n", ""), "missing or invalid operationId"},
		{"invalid operationId", replaceOnce(t, base, "operationId: getNode\n", "operationId: get-node\n"), "missing or invalid operationId"},
		{"duplicate operationId", replaceOnce(t, base, "operationId: getNode\n", "operationId: getServer\n"), "duplicate operationId"},
		{"callbacks", inOperation(t, base, "getNode", "      summary: Read a node\n", "      summary: Read a node\n      callbacks: {}\n"), "callbacks are not allowed"},
		{"path item reference", replaceOnce(t, base, "  /api/client/auth/session:\n", "  /api/client/other:\n    $ref: '#/paths/~1api~1client~1health'\n  /api/client/auth/session:\n"), `key "$ref" is not allowed`},
		{"path outside the API", replaceOnce(t, base, "  /api/client/auth/session:\n", "  /internal/session:\n"), "outside /api/"},
		{"webhooks", replaceOnce(t, base, "paths:\n", "webhooks: {}\npaths:\n"), "webhooks are not allowed"},
		{"no paths", replaceOnce(t, base, "paths:\n", "unused:\n"), "paths are missing"},
		// Bounded and unambiguous YAML (S-07).
		{"anchor", replaceOnce(t, base, "    Health:\n", "    Health: &health\n"), "anchors and aliases"},
		{"alias", replaceOnce(t, base, "    Health:\n", "    Copy: *health\n    Health: &health\n"), "decode OpenAPI"},
		{"merge key", replaceOnce(t, base, "    Health:\n      type: object\n", "    Health:\n      <<: {extra: true}\n      type: object\n"), "merge keys"},
		{"duplicate key", replaceOnce(t, base, "      summary: Read a node\n", "      summary: Read a node\n      summary: Again\n"), "duplicate"},
		{"bidi control", replaceOnce(t, base, "summary: Read a node", "summary: \"Read a \\u202Enode\""), "control or formatting"},
		{"second document", base + "---\nopenapi: 3.1.0\n", "decode OpenAPI"},
		{"too deep", replaceOnce(t, base, "    Health:\n", "    Deep: {a: {b: {c: {d: {e: {f: {g: {h: {i: {j: {k: {l: {m: {n: 1}}}}}}}}}}}}}}\n    Health:\n"), "depth"},
		{"not a mapping", "- openapi\n", "single mapping"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := validateOpenAPIText(t, tt.text)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestOpenAPIByFieldExpansion(t *testing.T) {
	operations, err := validateOpenAPIText(t, contractText(t, "contracts/openapi/panel.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var power []operationRow
	for _, row := range expandOperations(operations) {
		if row.op.ID == "powerServer" {
			power = append(power, row)
		}
	}
	want := []operationRow{
		{field: "action", value: "start", permission: "server.power.start"},
		{field: "action", value: "stop", permission: "server.power.stop"},
		// SPEC-0005 D31: kill needs the stop permission.
		{field: "action", value: "restart", permission: "server.power.restart"},
		{field: "action", value: "kill", permission: "server.power.stop"},
	}
	if len(power) != len(want) {
		t.Fatalf("power rows = %+v", power)
	}
	for i, row := range power {
		if row.field != want[i].field || row.value != want[i].value || row.permission != want[i].permission || row.op.Method != "POST" || !row.op.Authenticated {
			t.Fatalf("power row %d = %+v", i, row)
		}
	}
}

func TestAttackOpenAPIInputs(t *testing.T) {
	bomb := "a: &a [x, x]\nb: &b [*a, *a]\nc: &c [*b, *b]\nd: [*c, *c]\n"
	deep := strings.Repeat("[", 10000) + strings.Repeat("]", 10000)
	for name, input := range map[string]string{
		"alias bomb":        bomb,
		"deep flow nesting": deep,
		"oversized":         "openapi: 3.1.0\n# " + strings.Repeat("x", maxCatalogBytes) + "\n",
		"binary":            "openapi: !!binary AAAA\npaths: {}\n",
		"null document":     "null\n",
		"empty":             "",
	} {
		t.Run(name, func(t *testing.T) {
			errorCodes, permissionKeys := catalogSets(t)
			data, err := readBounded(strings.NewReader(input))
			if err == nil {
				document, loadErr := loadOpenAPI(data)
				err = loadErr
				if err == nil {
					_, err = validateOperations(document, errorCodes, permissionKeys)
				}
			}
			if err == nil {
				t.Fatal("hostile OpenAPI input was accepted")
			}
		})
	}
}
