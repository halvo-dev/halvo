package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	activity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// spec0009Operation is one SPEC-0009 operation of TASK-0080
// (testdata/spec0009-operations.json): route, access class, owner task,
// permission, every error code, success status and body schemas.
type spec0009Operation struct {
	ID, Method, Path, Class, Owner, Request, Response string
	Permission                                        permissions.Permission
	Errors                                            []apierrors.Code
	Status                                            int
	Authenticated                                     bool
}

var spec0009Manifest = func() []spec0009Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0009-operations.json")
	if err != nil {
		panic(err)
	}
	var entries []spec0009Operation
	if err := json.Unmarshal([]byte(text), &entries); err != nil {
		panic(err)
	}
	return entries
}()

var spec0009ErrorStatuses = map[apierrors.Code]int{
	"mfa_required": 403, "mfa_invalid": 422, "mfa_locked": 429, "sudo_required": 403, "captcha_failed": 422,
	"passkey_unavailable": 409, "passkey_suspect": 403, "oauth_failed": 400, "identity_last_login_method": 409,
	"api_key_ip_denied": 403, "api_key_limit_reached": 409, "ssh_key_invalid": 422, "ssh_key_exists": 409,
	"account_owns_servers": 409, "last_root_admin": 409, "email_change_limited": 429, "api_key_not_allowed": 403,
	"challenge_invalid": 422, "root_session_required": 403, "identity_provider_in_use": 409, "account_suspended": 403,
	"recovery_ticket_invalid": 422,
	// TASK-0080 additions for limits the spec states without a code.
	"passkey_limit_reached": 409, "ssh_key_limit_reached": 409, "username_change_limited": 429,
	// D90: the last-factor refusal (cross-review F4).
	"mfa_last_factor": 409,
}

var spec0009PermissionKeys = []permissions.Permission{"admin.api_keys.manage"}

// spec0009AddedErrors are the explicit D61 and D84 annotations of earlier
// operations, besides the codes their access class implies.
var spec0009AddedErrors = map[string][]apierrors.Code{
	"login":                {"account_suspended", "captcha_failed"},
	"requestPasswordReset": {"captcha_failed"},
	"resendAccountSetup":   {"captcha_failed"},
	"updateSettings":       {"root_session_required", "sudo_required"},
}

// withSpec0009Errors adds to the frozen error list of an earlier operation
// the codes SPEC-0009 adds to it: those its x-halvo-access class implies
// (§ Access matrix legend, D8, D18, D38, D49, D51) and the explicit
// annotations of spec0009AddedErrors. The historical tests keep their
// baseline assertions; nothing is discarded.
func withSpec0009Errors(id string, frozen []apierrors.Code) []apierrors.Code {
	codes := slices.Clone(frozen)
	class, ok := permissions.OperationClass(id)
	if !ok {
		panic("operation without an access class: " + id)
	}
	for _, code := range accessImpliedErrors(spec0009AccessClass(class)) {
		codes = append(codes, apierrors.Code(code))
	}
	codes = append(codes, spec0009AddedErrors[id]...)
	slices.Sort(codes)
	return withSpec0010Errors(id, slices.Compact(codes))
}

// spec0009AccessClass rebuilds the catalog entry of a generated class from
// the generated matrix, so the helper does not read files.
func spec0009AccessClass(class permissions.RouteClass) accessClass {
	c := accessClass{Class: string(class), Cells: map[string]string{}}
	for _, credential := range permissions.Credentials() {
		access, _ := permissions.ClassAccess(class, credential)
		c.Cells[string(credential)] = string(access)
	}
	return c
}

func TestSPEC0009OperationsAndCatalogs(t *testing.T) {
	if len(spec0009Manifest) != 63 || len(spec0009ErrorStatuses) != 26 || len(spec0009PermissionKeys) != 1 {
		t.Fatal("SPEC-0009 delta counts")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, op := range spec0009Manifest {
		rules := permissions.OperationRules(op.ID)
		codes, ok := apierrors.OperationErrors(op.ID)
		if len(rules) != 1 || rules[0].Authenticated != op.Authenticated || rules[0].Method != op.Method || rules[0].Path != op.Path ||
			rules[0].Permission != withSpec0010Permission(op.ID, op.Permission) || rules[0].None != (op.Permission == "") || !ok || !slices.Equal(codes, withSpec0012Errors(op.ID, op.Errors)) {
			t.Errorf("%s generated rule/error drift: %+v %v", op.ID, rules, codes)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class %q, want %q", op.ID, class, op.Class)
		}
		node := operationNode(t, paths, op.ID)
		if !strings.HasPrefix(lookup(node, "description").Value, "SPEC-0009") {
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
		if op.Status == 302 && lookup(lookup(success, "headers"), "Location") == nil {
			t.Errorf("%s redirect without Location", op.ID)
		}
	}
	for code, status := range spec0009ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(d.Title) == "" {
			t.Errorf("%s = %+v", code, d)
		}
	}
	d, ok := permissions.Describe("admin.api_keys.manage")
	if !ok || d.Scope != permissions.AdminScope || !slices.Equal(d.GrantableTo, []permissions.GrantTarget{"admin_role"}) || d.DescriptionDE != "Anwendungs-API-Schlüssel verwalten." {
		t.Fatalf("admin.api_keys.manage = %+v (no API key may hold it, D38)", d)
	}
	// D61, D79: the annotations of earlier operations.
	for id, texts := range map[string][]string{
		"login":                {"EstablishSession", "mfa_pending", "mfa_setup_required", "password_login"},
		"changePassword":       {"sudo mode", "rotateSession", "keepSudo = true"},
		"confirmPasswordReset": {"creates no session", "D79"},
		"setupAccount":         {"creates no session", "D79"},
		"updateSettings":       {"root_only", "root_session_required", "BumpPolicy"},
	} {
		description := lookup(operationNode(t, paths, id), "description").Value
		for _, text := range texts {
			if !strings.Contains(description, text) {
				t.Errorf("%s description lacks %q", id, text)
			}
		}
	}
	for id, added := range spec0009AddedErrors {
		codes, _ := apierrors.OperationErrors(id)
		for _, code := range added {
			if !slices.Contains(codes, code) {
				t.Errorf("%s lacks %s", id, code)
			}
		}
	}
}

// specAccessRows maps each row of SPEC-0009 § Access matrix (by the start
// of its first cell) to its route class in contracts/access.yaml.
var specAccessRows = map[string]string{
	"Primary login": "primary_login", "Reset request": "public_auth", "`GET /api/client/auth/state`": "auth_state",
	"`POST /api/client/account/email/confirm`": "email_confirm", "Identity link start": "identity_link",
	"Sudo by IdP re-authentication": "sudo_reauth", "MFA challenge": "mfa_challenge",
	"First-factor enrollment": "first_factor_setup", "Logout": "logout", "`POST /api/client/auth/sudo`": "sudo",
	"Account reads": "account_read", "Account mutations of D9": "account_mutation", "Other client API": "client",
	"Application API": "application", "Auth-trust settings and root flag": "auth_trust",
	// SPEC-0012 D45(9) (TASK-0111).
	"Setup wizard": "setup_session",
	// D102, D104 (TASK-0514).
	"Avatar image": "avatar",
}

// spec0009ExtraClasses are classes of contracts/access.yaml that are not a
// row of the spec table, each with its reason.
var spec0009ExtraClasses = map[string]string{
	"public":           "the sentence after the table: public routes outside the session model",
	"account_settings": "TASK-0080: profile and SFTP settings need a session but no sudo (D23, D25)",
}

// task0509AccountClasses are the routes of TASK-0509 and TASK-0666 below
// /api/application/users/{user_id} that act on another user's account. They
// need a session, and the changes also sudo mode; an application key, which
// other application routes accept, is refused.
var task0509AccountClasses = map[string]permissions.RouteClass{
	"listAdminUserApiKeys":          permissions.ClassAccountRead,
	"listAdminUserIdentities":       permissions.ClassAccountRead,
	"listAdminUserSshKeys":          permissions.ClassAccountRead,
	"deleteAdminUserApiKey":         permissions.ClassAccountMutation,
	"deleteAdminUserSshKey":         permissions.ClassAccountMutation,
	"unlinkAdminUserIdentity":       permissions.ClassAccountMutation,
	"sendAdminUserPasswordReset":    permissions.ClassAccountMutation,
	"setAdminUserServersSuspension": permissions.ClassAccountMutation,
}

// task0512Classes are the routes of TASK-0512 below /api/application/ that are
// stricter than the application class: they read or send out what a node or a
// log holds, or switch telemetry. An application key is refused.
var task0512Classes = map[string]permissions.RouteClass{
	"createNodeDiagnostics":           permissions.ClassAccountMutation,
	"getNodeDiagnostics":              permissions.ClassAccountRead,
	"downloadNodeDiagnostics":         permissions.ClassAccountRead,
	"getNodeDiagnosticsUploadPreview": permissions.ClassAccountRead,
	"uploadNodeDiagnostics":           permissions.ClassAccountMutation,
	"uploadPanelLog":                  permissions.ClassAccountMutation,
	"enableTelemetry":                 permissions.ClassAuthTrust,
	"disableTelemetry":                permissions.ClassAuthTrust,
	// TASK-0704: the check of the address of a node, which only a root admin changes.
	"checkNodeAddress": permissions.ClassAuthTrust,
}

// specCell reads a cell of the spec table: ✓ allow, ✗ deny, sudo, sudo +
// human root, – not applicable.
func specCell(cell string) string {
	cell = strings.TrimSpace(cell)
	switch {
	case strings.HasPrefix(cell, "✓"):
		return "allow"
	case strings.HasPrefix(cell, "✗"):
		return "deny"
	case strings.HasPrefix(cell, "sudo + human root"):
		return "root_sudo"
	case strings.HasPrefix(cell, "sudo"):
		return "sudo"
	case cell == "–":
		return "none"
	}
	return "unparsed: " + cell
}

// SPEC-0009 AC-01 (x-halvo-access test, D38, D63, D85): the generated access
// matrix equals § Access matrix cell by cell, every operation names a class,
// and every class of the catalog is a spec row or a listed extra.
// AC: SPEC-0009 AC-01
func TestSPEC0009AccessMatrixMatchesSpec(t *testing.T) {
	spec := contractText(t, "specs/SPEC-0009-auth-account.md")
	start := strings.Index(spec, "## Access matrix (normative, D38)")
	end := strings.Index(spec, "## Contract delta")
	if start < 0 || end < start {
		t.Fatal("§ Access matrix not found")
	}
	rows := 0
	seen := map[string]bool{}
	for _, line := range strings.Split(spec[start:end], "\n") {
		if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "| Route class") || strings.HasPrefix(line, "|---") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 7 {
			t.Fatalf("row with %d cells: %s", len(cells), line)
		}
		class := ""
		for prefix, c := range specAccessRows {
			if strings.HasPrefix(strings.TrimSpace(cells[0]), prefix) {
				class = c
			}
		}
		if class == "" {
			t.Fatalf("spec row without a class: %s", cells[0])
		}
		rows++
		seen[class] = true
		for i, credential := range permissions.Credentials() {
			got, ok := permissions.ClassAccess(permissions.RouteClass(class), credential)
			if want := specCell(cells[i+1]); !ok || string(got) != want {
				t.Errorf("%s × %s = %q, spec says %q (%s)", class, credential, got, want, strings.TrimSpace(cells[i+1]))
			}
		}
	}
	if rows != len(specAccessRows) {
		t.Fatalf("%d spec rows, want %d", rows, len(specAccessRows))
	}
	for _, class := range permissions.RouteClasses() {
		if _, extra := spec0009ExtraClasses[string(class)]; !seen[string(class)] && !extra {
			t.Errorf("class %s is neither a spec row nor a listed extra", class)
		}
	}
	for _, credential := range permissions.Credentials() {
		if access, _ := permissions.ClassAccess(permissions.ClassPublic, credential); access != permissions.AccessAllow {
			t.Errorf("public × %s = %s; public routes ignore credentials", credential, access)
		}
	}
	for _, rule := range permissions.Rules() {
		if _, ok := permissions.OperationClass(rule.OperationID); !ok {
			t.Errorf("%s has no access class", rule.OperationID)
		}
	}
	// The classes of the earlier operations (§ Access matrix, D63, D85).
	for id, want := range map[string]permissions.RouteClass{
		"getHealth": permissions.ClassPublic, "login": permissions.ClassPrimaryLogin, "logout": permissions.ClassLogout,
		"getSession": permissions.ClassAccountRead, "listAccountActivity": permissions.ClassAccountRead,
		"changePassword": permissions.ClassAccountMutation, "requestPasswordReset": permissions.ClassPublicAuth,
		"resendAccountSetup": permissions.ClassPublicAuth, "confirmPasswordReset": permissions.ClassPrimaryLogin,
		"setupAccount": permissions.ClassPrimaryLogin, "listServers": permissions.ClassClient,
		"updateSettings": permissions.ClassApplication, "getNotificationSettings": permissions.ClassClient,
	} {
		if got, _ := permissions.OperationClass(id); got != want {
			t.Errorf("%s class %s, want %s", id, got, want)
		}
	}
	for _, rule := range permissions.Rules() {
		class, _ := permissions.OperationClass(rule.OperationID)
		switch {
		case strings.HasPrefix(rule.Path, "/api/client/servers"):
			if class != permissions.ClassClient {
				t.Errorf("%s: server routes are client routes", rule.OperationID)
			}
		case rule.OperationID == "createIdentityProvider":
			if class != permissions.ClassAuthTrust {
				t.Errorf("createIdentityProvider is auth trust (D89)")
			}
		case isSpec0010Operation(rule.OperationID):
			// TestSPEC0010OperationsAndCatalogs pins the SPEC-0010 classes.
		case isTask0218Operation(rule.OperationID):
			// TASK-0218 (SPEC-0006 D114): decommissionNode and deleteNode are
			// auth_trust (a human root admin in sudo mode); TestTASK0218ContractDelta
			// pins both classes.
		case isTask0222Operation(rule.OperationID):
			// TASK-0222 (SPEC-0006 D115): moveBackupRepository is auth_trust;
			// TestTASK0222ContractDelta pins the class.
		case rule.OperationID == task0491Operation.ID:
			if class != permissions.ClassAccountMutation {
				t.Errorf("%s: account export requires a session in sudo mode", rule.OperationID)
			}
		case task0509AccountClasses[rule.OperationID] != "":
			if want := task0509AccountClasses[rule.OperationID]; class != want {
				t.Errorf("%s class %s, want %s", rule.OperationID, class, want)
			}
		case task0512Classes[rule.OperationID] != "":
			if want := task0512Classes[rule.OperationID]; class != want {
				t.Errorf("%s class %s, want %s", rule.OperationID, class, want)
			}
		case strings.HasPrefix(rule.Path, "/api/application/") && rule.Permission != permissions.AdminApiKeysManage && rule.Permission != permissions.AdminApiKeysRead:
			if class != permissions.ClassApplication {
				t.Errorf("%s: application routes are application routes", rule.OperationID)
			}
		}
	}
	// API keys never reach API-key routes (D38): both kinds are denied there.
	for _, id := range []string{"listApplicationApiKeys", "createApplicationApiKey", "deleteApplicationApiKey", "listAccountApiKeys", "createAccountApiKey", "deleteAccountApiKey"} {
		class, _ := permissions.OperationClass(id)
		for _, credential := range []permissions.Credential{permissions.CredentialAccountKey, permissions.CredentialApplicationKey} {
			if access, _ := permissions.ClassAccess(class, credential); access != permissions.AccessDeny {
				t.Errorf("%s reachable with %s", id, credential)
			}
		}
	}
}

// Every operation lists the codes its access class implies, and the
// earlier operations keep their frozen lists plus exactly those additions.
func TestSPEC0009AccessImpliedErrors(t *testing.T) {
	for _, rule := range permissions.Rules() {
		class, _ := permissions.OperationClass(rule.OperationID)
		codes, _ := apierrors.OperationErrors(rule.OperationID)
		for _, code := range accessImpliedErrors(spec0009AccessClass(class)) {
			if !slices.Contains(codes, apierrors.Code(code)) {
				t.Errorf("%s (%s) lacks %s", rule.OperationID, class, code)
			}
		}
	}
	if got := withSpec0009Errors("getHealth", []apierrors.Code{"internal", "rate_limited"}); !slices.Equal(got, []apierrors.Code{"internal", "rate_limited"}) {
		t.Fatalf("public routes gain no codes: %v", got)
	}
	want := []apierrors.Code{"account_suspended", "api_key_ip_denied", "api_key_not_allowed", "bad_request", "mfa_required", "token_invalid"}
	if got := accessImpliedErrors(spec0009AccessClass(permissions.ClassClient)); !slices.Equal(got, []string{"account_suspended", "api_key_ip_denied", "api_key_not_allowed", "bad_request", "mfa_required", "token_invalid"}) {
		t.Fatalf("client implies %v, want %v", got, want)
	}
	if got := accessImpliedErrors(spec0009AccessClass(permissions.ClassAccountMutation)); !slices.Equal(got, []string{"account_suspended", "api_key_not_allowed", "mfa_required", "sudo_required"}) {
		t.Fatalf("account_mutation implies %v", got)
	}
	if got := accessImpliedErrors(spec0009AccessClass(permissions.ClassAuthTrust)); !slices.Equal(got, []string{"account_suspended", "api_key_not_allowed", "mfa_required", "root_session_required", "sudo_required"}) {
		t.Fatalf("auth_trust implies %v", got)
	}
	// D51 (cross-review F10): every class that needs a session declares the
	// suspension refusal; logout and the session-optional classes do not.
	for _, class := range permissions.RouteClasses() {
		got := slices.Contains(accessImpliedErrors(spec0009AccessClass(class)), "account_suspended")
		cell, _ := permissions.ClassAccess(class, permissions.CredentialNoSession)
		if want := cell == permissions.AccessDeny; got != want {
			t.Errorf("%s implies account_suspended = %t", class, got)
		}
	}
	if got := accessImpliedErrors(spec0009AccessClass(permissions.ClassAuthTrust)); len(got) == 0 {
		t.Fatalf("auth_trust implies %v", got)
	}
}

// One broken fixture per x-halvo-access rule: the gate refuses each.
func TestAttackSPEC0009AccessValidator(t *testing.T) {
	base := contractText(t, "contracts/openapi/panel.yaml")
	access, err := parseAccess(strings.NewReader(contractText(t, accessSource)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"missing class", inOperation(t, base, "getNode", "      x-halvo-access: application\n", ""), "missing x-halvo-access"},
		{"unknown class", inOperation(t, base, "getNode", "x-halvo-access: application", "x-halvo-access: everyone"), "unknown access class"},
		{"session route declared public", inOperation(t, base, "getAccount", "x-halvo-access: account_read", "x-halvo-access: primary_login"), "requires authenticated=false"},
		{"public route declared a session class", inOperation(t, base, "getHealth", "x-halvo-access: public", "x-halvo-access: client"), "requires authenticated=true"},
		{"application route in a client class", inOperation(t, base, "getNode", "x-halvo-access: application", "x-halvo-access: client"), "cannot be client"},
		{"mfa route outside the challenge class", inOperation(t, base, "verifyMfaTotp", "x-halvo-access: mfa_challenge", "x-halvo-access: sudo"), "mfa_challenge is exactly"},
		{"setup route outside the setup class", inOperation(t, base, "beginSetupTotp", "x-halvo-access: first_factor_setup", "x-halvo-access: account_mutation"), "first_factor_setup is exactly"},
		{"server route as an account route", inOperation(t, base, "getServer", "x-halvo-access: client", "x-halvo-access: account_read"), "server routes are client routes"},
		{"account route with a grant", inOperation(t, base, "getAccount", "x-halvo-permission: none", "x-halvo-permission: server.details.read"), "carry no grant permission"},
		{"implied code missing", inOperation(t, base, "deleteSshKey", "sudo_required, ", ""), "implies sudo_required"},
		{"key code missing on a key route", inOperation(t, base, "getNode", "api_key_ip_denied, ", ""), "implies api_key_ip_denied"},
		{"non-string class", inOperation(t, base, "getNode", "x-halvo-access: application", "x-halvo-access: [application]"), "route class string"},
		// Cross-review F5 (D38): no key-allowing class under the key-denied prefixes.
		{"account route open to keys", inOperation(t, base, "listSshKeys", "x-halvo-access: account_read", "x-halvo-access: client"), "never accept an API key"},
		{"auth route open to keys", inOperation(t, base, "getAuthState", "x-halvo-access: auth_state", "x-halvo-access: client"), "never accept an API key"},
		{"api-key route open to keys", inOperation(t, base, "listApplicationApiKeys", "x-halvo-access: account_read", "x-halvo-access: application"), "never accept an API key"},
		// Cross-review F9 (D18): the bearer requirement follows the class.
		{"key class without bearer", inOperation(t, base, "getNode", "        - apiKeyBearer: []\n", ""), "apiKeyBearer requirement=true"},
		{"session class with bearer", inOperation(t, base, "getAccount", "        - session: []\n", "        - session: []\n        - apiKeyBearer: []\n"), "apiKeyBearer requirement=false"},
		{"bearer alone", inOperation(t, base, "getNode", "        - session: []\n        - apiKeyBearer: []\n", "        - apiKeyBearer: []\n"), "security must be"},
		// Cross-review F10 (D51).
		{"suspension code missing", inOperation(t, base, "getAccount", "account_suspended, ", ""), "implies account_suspended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operations, err := validateOpenAPIText(t, tc.text)
			if err == nil {
				err = checkOperationAccess(operations, access)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"missing credential", "application_key: deny}\n  - class: public_auth", "}\n  - class: public_auth", "one cell per credential"},
		{"sudo for a key", "account_key: deny, application_key: deny}\n  - class: account_settings", "account_key: sudo, application_key: deny}\n  - class: account_settings", "sudo applies to authenticated sessions only"},
		{"unknown cell", "authenticated: sudo, account_key: deny, application_key: deny}\n  - class: account_settings", "authenticated: maybe, account_key: deny, application_key: deny}\n  - class: account_settings", "invalid cell"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseAccess(strings.NewReader(replaceOnce(t, contractText(t, accessSource), tc.old, tc.new)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// readSchemaNames returns every component schema reachable from the
// success responses of the GET operations (the read models).
func readSchemaNames(t *testing.T, document *yaml.Node) map[string]bool {
	t.Helper()
	schemas := lookup(lookup(document, "components"), "schemas")
	seen := map[string]bool{}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n == nil {
			return
		}
		if n.Kind == yaml.MappingNode {
			if ref, ok := stringValue(lookup(n, "$ref")); ok {
				if name, found := strings.CutPrefix(ref, componentPrefix); found && !seen[name] {
					seen[name] = true
					walk(lookup(schemas, name))
				}
			}
		}
		for _, child := range n.Content {
			walk(child)
		}
	}
	paths := lookup(document, "paths")
	for i := 0; i < len(paths.Content); i += 2 {
		if get := lookup(paths.Content[i+1], "get"); get != nil {
			for code, response := range mappingPairs(lookup(get, "responses")) {
				if strings.HasPrefix(code, "2") {
					walk(response)
				}
			}
		}
	}
	return seen
}

func mappingPairs(n *yaml.Node) map[string]*yaml.Node {
	out := map[string]*yaml.Node{}
	if n == nil {
		return out
	}
	for i := 0; i < len(n.Content); i += 2 {
		out[n.Content[i].Value] = n.Content[i+1]
	}
	return out
}

// TASK-0080 AC-2, negative case S-13: secret fields are write-only or
// once-only, and no read model (any schema a GET answers) carries a stored
// secret.
func TestAttackSPEC0009SecretsNeverReadable(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas := lookup(lookup(document, "components"), "schemas")
	property := func(schema, name string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), name)
	}
	flag := func(n *yaml.Node, key string) bool {
		v, _ := stringValue(lookup(n, key))
		return lookup(n, key) != nil && (v == "true" || lookup(n, key).Value == "true")
	}
	for _, c := range []struct{ schema, field, flag string }{
		{"ApiKeyCreated", "key", "readOnly"}, {"RecoveryCodes", "codes", "readOnly"}, {"TotpSetup", "secret", "readOnly"},
		{"IdentityProviderCreate", "client_secret", "writeOnly"}, {"IdentityProviderUpdate", "client_secret", "writeOnly"},
		{"SudoRequest", "password", "writeOnly"}, {"SudoRequest", "code", "writeOnly"}, {"RecoveryTicketRedeem", "ticket", "writeOnly"},
		{"RecoveryTicketRedeem", "new_password", "writeOnly"}, {"AccountDelete", "password", "writeOnly"}, {"EmailChangeConfirm", "token", "writeOnly"},
	} {
		if !flag(property(c.schema, c.field), c.flag) {
			t.Errorf("%s.%s is not %s", c.schema, c.field, c.flag)
		}
	}
	values := lookup(lookup(lookup(lookup(schemas, "SettingsUpdate"), "properties"), "values"), "properties")
	if !flag(lookup(values, "auth.turnstile.secret_key"), "writeOnly") {
		t.Error("the Turnstile secret must be write-only")
	}
	if !slices.Contains(names(lookup(property("SecretSetting", "key"), "enum")), "auth.turnstile.secret_key") ||
		slices.Contains(names(lookup(property("PublicSetting", "key"), "enum")), "auth.turnstile.secret_key") {
		t.Error("the Turnstile secret is a secret setting (value always null)")
	}
	if d, _ := settings.Describe(settings.AuthTurnstileSecretKey); !d.Secret {
		t.Error("auth.turnstile.secret_key is not secret in the catalog")
	}
	// The key exists only in the once-only created model.
	if property("ApiKey", "key") != nil || property("IdentityProvider", "client_secret") == nil && property("IdentityProvider", "has_client_secret") == nil {
		t.Error("ApiKey must not carry the key; IdentityProvider must report has_client_secret")
	}
	if property("IdentityProvider", "client_secret") != nil {
		t.Error("IdentityProvider returns the client secret")
	}
	created, apiKey := mappingKeys(lookup(lookup(schemas, "ApiKeyCreated"), "properties")), mappingKeys(lookup(lookup(schemas, "ApiKey"), "properties"))
	// The export-only marker does not belong in the key creation response.
	wantCreated := append(slices.DeleteFunc(apiKey, func(field string) bool { return field == "allowed_ips_redacted" }), "key")
	if !slices.Equal(created, wantCreated) {
		t.Errorf("ApiKeyCreated fields = %v, want %v", created, wantCreated)
	}
	read := readSchemaNames(t, document)
	frozen := lookup(lookup(loadPanel(t, spec0008OpenAPIFile), "components"), "schemas")
	for _, once := range []string{"ApiKeyCreated", "RecoveryCodes", "TotpSetup", "FactorEnrolled", "SetupCompleted", "PasskeyRegistered"} {
		if read[once] {
			t.Errorf("once-only schema %s is reachable from a GET response", once)
		}
	}
	secretNames := []string{"password", "client_secret", "secret", "key", "token", "ticket", "codes", "secret_key", "otpauth_uri", "key_hash", "session_data"}
	for name := range read {
		if lookup(frozen, name) != nil {
			continue // SPEC-0008 and earlier read models have their own secret tests
		}
		properties := lookup(lookup(schemas, name), "properties")
		if properties == nil {
			continue
		}
		for _, field := range mappingKeys(properties) {
			if slices.Contains(secretNames, field) {
				t.Errorf("read model %s carries %s", name, field)
			}
		}
	}
}

// SPEC-0009 D29, D42, D74 (NodeLink v1.8): the RPC and the pinned field
// numbers, which take the next free numbers on integration/m5 (TASK-0174
// and SPEC-0008 numbers unchanged).
func TestSPEC0009NodeLinkNumbers(t *testing.T) {
	fd := daemonv1.File_halvo_daemon_v1_node_link_proto
	method := fd.Services().ByName("NodeLink").Methods().ByName("AuthenticateSftpKey")
	if method == nil || method.Input().Name() != "AuthenticateSftpKeyRequest" || method.Output().Name() != "AuthenticateSftpKeyResponse" || method.IsStreamingClient() || method.IsStreamingServer() {
		t.Fatal("NodeLink.AuthenticateSftpKey signature")
	}
	for message, fields := range map[string]map[string]protoreflect.FieldNumber{
		"AuthenticateSftpKeyRequest":  {"username": 1, "server_id": 2, "key_type": 3, "key_blob": 4, "client_ip": 5},
		"AuthenticateSftpKeyResponse": {"grant": 1},
		"AuthenticateSftpResponse":    {"user_id": 1, "perms": 2, "authenticated_at": 3, "lease_expires_at": 4, "auth_version": 5, "grant_generation": 6, "auth_method": 7, "ssh_key_id": 8, "key_fingerprint": 9},
		"SftpLease":                   {"session_id": 1, "user_id": 2, "server_id": 3, "authenticated_at": 4, "auth_version": 5, "grant_generation": 6, "auth_method": 7, "ssh_key_id": 8, "key_fingerprint": 9},
		// Unchanged by SPEC-0009: TASK-0174 and SPEC-0008 numbers.
		"NodeSettings":    {"settings_revision": 13},
		"ConnectRequest":  {"activity_batch": 7},
		"ConnectResponse": {"activity_ack": 4},
	} {
		m := fd.Messages().ByName(protoreflect.Name(message))
		if m == nil {
			t.Fatalf("missing %s", message)
		}
		for name, number := range fields {
			f := m.Fields().ByName(protoreflect.Name(name))
			if f == nil || f.Number() != number {
				t.Errorf("%s.%s is not field %d", message, name, number)
			}
		}
		if len(fields) > 1 && message != "NodeSettings" && message != "ConnectRequest" && message != "ConnectResponse" && m.Fields().Len() != len(fields) {
			t.Errorf("%s has %d fields, want %d", message, m.Fields().Len(), len(fields))
		}
	}
	// SPEC-0011 D41 (TASK-0103) continues Command at 40–43 and CommandResult
	// at 14–17, SPEC-0012 D41 (TASK-0111) at 44 and 18; SPEC-0013 D28
	// (TASK-0120) adds NodeSettings.macvlan = 14, SPEC-0014 D13 (TASK-0128)
	// pull_disabled = 15.
	for message, highest := range map[string]protoreflect.FieldNumber{"Command": task0415CommandHighest, "CommandResult": 18, "NodeSettings": spec0012D58NodeSettingsHighest} {
		m := fd.Messages().ByName(protoreflect.Name(message))
		top := protoreflect.FieldNumber(0)
		for i := range m.Fields().Len() {
			top = max(top, m.Fields().Get(i).Number())
		}
		// SPEC-0015 D35 (TASK-0350): a lower bound. Later fields are their
		// specs' to check; a removed or renumbered field fails buf breaking.
		if top < highest {
			t.Errorf("%s highest field %d, want at least %d", message, top, highest)
		}
	}
	grant := fd.Messages().ByName("AuthenticateSftpKeyResponse").Fields().ByName("grant")
	if grant.Message() == nil || grant.Message().Name() != "AuthenticateSftpResponse" {
		t.Fatal("the key grant is the AuthenticateSftp grant")
	}
	method7 := fd.Messages().ByName("SftpLease").Fields().ByName("auth_method")
	if method7.Enum() == nil || method7.Enum().Name() != "SftpAuthMethod" {
		t.Fatal("auth_method is SftpAuthMethod")
	}
	for value, number := range map[string]protoreflect.EnumNumber{"SFTP_AUTH_METHOD_UNSPECIFIED": 0, "SFTP_AUTH_METHOD_PASSWORD": 1, "SFTP_AUTH_METHOD_PUBLIC_KEY": 2} {
		if v := method7.Enum().Values().ByName(protoreflect.Name(value)); v == nil || v.Number() != number {
			t.Errorf("%s is not %d", value, number)
		}
	}
	if method7.Enum().Values().Len() != 3 {
		t.Error("SftpAuthMethod has exactly three values")
	}
	// S-04, S-07: the bounds are documented on the RPC and its request.
	proto := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, text := range []string{"VerifiedPublicKeyCallback", "a server of another\n  // node, S-04", "At most 32 bytes", "at most 16 KiB", "at most 64 bytes", "count against the same SFTP\n  // lockout (S-09)"} {
		if !strings.Contains(proto, text) {
			t.Errorf("node_link.proto does not document %q", text)
		}
	}
}

// SPEC-0009 D49, D71, D84: the settings keys, their bounds and root_only.
func TestSPEC0009SettingsRootOnly(t *testing.T) {
	rootOnly := map[settings.Key]bool{
		// D87: the SMTP connection keys carry the auth mail channel.
		settings.MailHost: true, settings.MailPort: true, settings.MailEncryption: true, settings.MailUsername: true,
		settings.MailPassword: true, settings.MailAllowPrivateNetwork: true, settings.MailFromAddress: true,
		settings.AuthMfaRequired: true, settings.AuthPasswordLogin: true, settings.AuthCaptcha: true, settings.AuthCaptchaPowDifficulty: true,
		settings.AuthTurnstileSiteKey: true, settings.AuthTurnstileSecretKey: true, settings.SecurityTrustedProxies: true, settings.SecurityEdge: true,
		// SPEC-0012 D45(6): the release source is auth trust (TASK-0111).
		settings.UpdateBaseUrl: true,
		// SPEC-0012 D56: the public origin controls WebAuthn and auth links.
		settings.AppPublicUrl: true,
		// TASK-0509: transport and provider settings control the auth mail channel.
		settings.MailTransport: true, settings.MailMailgunDomain: true, settings.MailMailgunRegion: true,
		settings.MailMailgunApiKey: true, settings.MailMandrillApiKey: true, settings.MailPostmarkToken: true,
		// SPEC-0010 D56 (TASK-0512): data leaves the instance only on a root
		// admin's decision.
		settings.IntegrationsPasteAllowPrivateNetwork: true, settings.IntegrationsPasteEnabled: true, settings.IntegrationsPastePreset: true,
		settings.IntegrationsPasteToken: true, settings.IntegrationsPasteUrl: true, settings.IntegrationsTelemetryAllowPrivateNetwork: true,
		settings.IntegrationsTelemetryEnabled: true, settings.IntegrationsTelemetryPreset: true, settings.IntegrationsTelemetryUrl: true,
		// SPEC-0009 D101, D102 (TASK-0514): the same for reCAPTCHA and avatars.
		settings.AppAvatarsProvider: true, settings.AppAvatarsUpload: true, settings.AuthRecaptchaSecretKey: true, settings.AuthRecaptchaSiteKey: true,
		// SPEC-0016 D37 (TASK-0614): the switch of a second API for the same keys.
		settings.CompatEnabled: true,
	}
	for _, key := range settings.All() {
		d, _ := settings.Describe(key)
		if d.RootOnly != rootOnly[key] {
			t.Errorf("%s root_only = %t", key, d.RootOnly)
		}
	}
	// The frozen SPEC-0008 keys are unchanged except root_only on the D87
	// keys (cross-review F1).
	frozen, err := parseSettings(strings.NewReader(contractText(t, spec0008Baseline+"/settings.yaml")))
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
		got := now[e.Key]
		if e.RootOnly || got.RootOnly != rootOnly[settings.Key(e.Key)] {
			t.Errorf("frozen key %s root_only = %t", e.Key, got.RootOnly)
		}
		got.RootOnly = false
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(got)
		if string(a) != string(b) {
			t.Errorf("frozen key %s changed beyond root_only: %s", e.Key, b)
		}
	}
	if len(current) != len(frozen)+spec0009SettingCount+spec0010SettingCount+spec0011SettingCount+spec0012SettingCount+spec0014SettingCount+spec0012D56SettingCount+task0509SettingCount+task0512SettingCount+task0514SettingCount+task0614SettingCount-len(removedSettings) {
		t.Errorf("%d settings, want %d + %d", len(current), len(frozen), spec0009SettingCount)
	}
	for key, want := range map[settings.Key]struct {
		typ      string
		def      any
		min, max int64
		values   []string
	}{
		settings.AuthMfaRequired:          {"enum", "none", 0, 0, []string{"none", "admins", "all"}},
		settings.AuthPasswordLogin:        {"enum", "enabled", 0, 0, []string{"enabled", "disabled"}},
		settings.AuthCaptcha:              {"enum", "off", 0, 0, []string{"off", "pow", "turnstile", "recaptcha"}},
		settings.AuthCaptchaPowDifficulty: {"int", 18, 16, 24, []string{}},
		settings.SecurityEdge:             {"enum", "none", 0, 0, []string{"none", "cloudflare"}},
		settings.ApiRateLimitClient:       {"int", 240, 1, 100000, []string{}},
		settings.ApiRateLimitApplication:  {"int", 600, 1, 100000, []string{}},
		settings.ApiRateLimitSession:      {"int", 600, 1, 100000, []string{}},
	} {
		d, ok := settings.Describe(key)
		if !ok || d.Type != want.typ || fmt.Sprint(d.Default) != fmt.Sprint(want.def) || d.Min != want.min || d.Max != want.max || !slices.Equal(d.Values, want.values) {
			t.Errorf("%s = %+v", key, d)
		}
	}
	if d, _ := settings.Describe(settings.SecurityTrustedProxies); d.Format != "cidr_list" || d.MaxItems != 64 || d.Default != "" || d.MaxLen < 64*44 {
		t.Errorf("security.trusted_proxies = %+v (≤ 64 CIDRs, D84)", d)
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	values := lookup(lookup(lookup(lookup(schemas, "SettingsUpdate"), "properties"), "values"), "properties")
	public := names(lookup(lookup(lookup(lookup(schemas, "PublicSetting"), "properties"), "key"), "enum"))
	secret := names(lookup(lookup(lookup(lookup(schemas, "SecretSetting"), "properties"), "key"), "enum"))
	for _, key := range settings.All() {
		d, _ := settings.Describe(key)
		if lookup(values, string(key)) == nil || slices.Contains(public, string(key)) == d.Secret || slices.Contains(secret, string(key)) != d.Secret {
			t.Errorf("%s is not in the settings schemas", key)
		}
	}
	for _, schema := range []string{"PublicSetting", "SecretSetting"} {
		if p := lookup(lookup(lookup(schemas, schema), "properties"), "root_only"); p == nil || lookup(p, "type").Value != "boolean" {
			t.Errorf("%s.root_only missing (D84)", schema)
		}
	}
	if lookup(lookup(lookup(schemas, "SettingsUpdate"), "properties"), "values") == nil || lookup(lookup(lookup(lookup(schemas, "SettingsUpdate"), "properties"), "values"), "maxProperties").Value != fmt.Sprint(len(settings.All())) {
		t.Error("SettingsUpdate.values maxProperties must equal the catalog size")
	}
}

// SPEC-0009 D28, D75: the new events, subject types, not_recorded entries
// (incl. the daemon's cancelOperation, SPEC-0008 D66), and the frozen
// SPEC-0008 events unchanged.
func TestSPEC0009ActivityDelta(t *testing.T) {
	baseline, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0008Baseline+"/activity.yaml")))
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
		b, _ := json.Marshal(withGermanDescription(withoutLaterEventChanges(now[e.Name]), e))
		if string(a) != string(b) {
			t.Errorf("frozen event %s changed", e.Name)
		}
	}
	for _, id := range baseline.NotRecorded {
		if !slices.Contains(current.NotRecorded, id) {
			t.Errorf("not_recorded lost %s", id)
		}
	}
	added := spec0009Events
	if len(added) != spec0009EventCount {
		t.Fatalf("%d SPEC-0009 events, want %d", len(added), spec0009EventCount)
	}
	for name, subjects := range added {
		e, ok := now[name]
		if !ok || !slices.Equal(e.Subjects, subjects) || e.EmittedBy != "panel/auth" || e.NodeAllowed || e.Mail != nil {
			t.Errorf("%s = %+v", name, e)
		}
	}
	if p := now["account:profile.update"].Properties["changed"]; p.Type != "string_list" {
		t.Error("account:profile.update carries changed: string_list (D75)")
	}
	for subject, prefix := range map[string]ids.Prefix{"passkey": ids.Passkey, "ssh_key": ids.SSHKey, "identity": ids.Identity, "identity_provider": ids.IdentityProvider, "session": ids.Session} {
		if got, ok := activity.SubjectPrefix(subject); !ok || got != string(prefix) {
			t.Errorf("subject %s prefix %q", subject, got)
		}
	}
	for _, id := range []string{"cancelOperation", "downloadBackup", "beginMfaPasskey", "beginPasskeyLogin", "beginPasskeyRegistration", "beginSetupEmail", "beginSetupPasskey", "beginSetupTotp", "beginSudoPasskey", "beginTotpSetup", "requestMfaEmailCode", "requestSudoEmailCode"} {
		if !slices.Contains(activity.NotRecorded(), id) {
			t.Errorf("%s is not in not_recorded", id)
		}
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	subjectTypes := names(lookup(lookup(schemas, "ActivitySubjectType"), "enum"))
	for _, subject := range activitySubjects {
		if !slices.Contains(subjectTypes, subject) {
			t.Errorf("ActivitySubjectType lacks %s", subject)
		}
	}
}

// SPEC-0009 D78, D85: ca_pem, key_ and ses_ IDs.
func TestSPEC0009IdentifiersAndProviderCA(t *testing.T) {
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	property := func(schema, name string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), name)
	}
	for _, schema := range []string{"IdentityProvider", "IdentityProviderCreate", "IdentityProviderUpdate"} {
		ca := property(schema, "ca_pem")
		if ca == nil || lookup(ca, "maxLength").Value != "65536" || !slices.Contains(names(lookup(ca, "type")), "null") {
			t.Errorf("%s.ca_pem must be a nullable PEM ≤ 64 KiB (D78)", schema)
		}
	}
	for schema, prefix := range map[string]ids.Prefix{"ApiKeyID": ids.Key, "SessionID": ids.Session, "PasskeyID": ids.Passkey,
		"IdentityProviderID": ids.IdentityProvider, "IdentityID": ids.Identity, "SshKeyID": ids.SSHKey, "WebAuthnChallengeID": ids.WebAuthnChallenge} {
		if got := lookup(lookup(schemas, schema), "pattern"); got == nil || got.Value != "^"+string(prefix)+"_[0-9a-z]{26}$" {
			t.Errorf("%s pattern %v", schema, got)
		}
	}
	for _, c := range []struct{ schema, field, ref string }{
		{"ApiKey", "id", "ApiKeyID"}, {"ApiKeyCreated", "id", "ApiKeyID"}, {"AccountSession", "id", "SessionID"}, {"Session", "id", "SessionID"},
		{"Passkey", "id", "PasskeyID"}, {"SshKey", "id", "SshKeyID"}, {"Identity", "id", "IdentityID"}, {"IdentityProvider", "id", "IdentityProviderID"},
	} {
		if r := lookup(property(c.schema, c.field), "$ref"); r == nil || r.Value != componentPrefix+c.ref {
			t.Errorf("%s.%s must reference %s", c.schema, c.field, c.ref)
		}
	}
	if property("ApiKey", "prefix") == nil || lookup(property("ApiKey", "prefix"), "pattern").Value != "^[A-Za-z0-9]{8}$" { // SPEC-0016 D5 (TASK-0614): the alphabet of every format
		t.Error("the 8-character prefix is a separate field (D85)")
	}
	// The Session gains its D85 and contract-delta fields as optional
	// properties (additive, D74).
	for _, field := range []string{"id", "state", "auth_method", "policy_version"} {
		if property("Session", field) == nil || slices.Contains(names(lookup(lookup(schemas, "Session"), "required")), field) {
			t.Errorf("Session.%s must be an optional new property", field)
		}
	}
	for _, value := range []string{"mfa_pending", "mfa_setup_required", "authenticated", "mfa_required"} {
		if !slices.Contains(names(lookup(property("LoginResult", "state"), "enum")), value) {
			t.Errorf("LoginResult.state lacks %s", value)
		}
	}
}

// The SPEC-0008 baseline copied for TASK-0080 is integration/m5's tree
// byte for byte (70af169).
func TestSPEC0008BaselineHashes(t *testing.T) {
	var hashes map[string]string
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0008-baseline-hashes.json")), &hashes); err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 7 {
		t.Fatalf("%d pinned baseline files, want 7", len(hashes))
	}
	for file, want := range hashes {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0008Baseline+"/"+file)))); got != want {
			t.Errorf("%s hash %s, want %s", file, got, want)
		}
	}
}

// D68: there is no mail-template catalog in contracts/.
func TestSPEC0009NoMailTemplateCatalog(t *testing.T) {
	if _, err := readRepositoryFile("contracts/mail-templates.yaml"); err == nil {
		t.Fatal("contracts/mail-templates.yaml must not exist (D68)")
	}
}

// spec0009Events are the SPEC-0009 events (D28, D75, D18) with their
// subject types.
var spec0009Events = map[string][]string{
	"auth:mfa.success": {"user"}, "auth:mfa.failure": {"user"}, "auth:recovery-code.use": {"user"}, "auth:sudo": {"user"},
	"auth:api-key.ip-denied": {"user", "api_key"}, "auth:recovery.redeem": {"user"},
	"account:mfa.enable": {"user"}, "account:mfa.disable": {"user"}, "account:recovery-codes.regenerate": {"user"},
	"account:passkey.add": {"user", "passkey"}, "account:passkey.remove": {"user", "passkey"}, "account:passkey.rename": {"user", "passkey"},
	"account:passkey.suspect": {"user", "passkey"}, "account:identity.link": {"user", "identity", "identity_provider"},
	"account:identity.unlink": {"user", "identity", "identity_provider"}, "account:api-key.create": {"user", "api_key"},
	"account:api-key.delete": {"user", "api_key"}, "account:ssh-key.create": {"user", "ssh_key"}, "account:ssh-key.delete": {"user", "ssh_key"},
	"account:email.change-request": {"user"}, "account:username.change": {"user"}, "account:session.revoke": {"user", "session"},
	"account:delete": {"user"}, "account:profile.update": {"user"}, "account:sftp.update": {"user"},
	"admin:api-key.create": {"user", "api_key"}, "admin:api-key.delete": {"user", "api_key"},
	"admin:identity-provider.create": {"identity_provider"}, "admin:identity-provider.update": {"identity_provider"},
	"admin:identity-provider.delete": {"identity_provider"}, "admin:user.mfa-disabled": {"user"}, "admin:user.recovered": {"user"},
}

// The SPEC-0009 additions to the SPEC-0008 catalogs, which the SPEC-0008
// tests count on top of their frozen sizes.
const (
	spec0009EventCount   = 32 // len(spec0009Events), checked in TestSPEC0009ActivityDelta
	spec0009SettingCount = 11
)

// firstBaselineOperation returns the index of the first current operation
// that the baseline already has, so a mutation fixture changes a frozen
// operation rather than a newer one that sorts first.
func firstBaselineOperation(t *testing.T, base, current *contractState) int {
	t.Helper()
	for i, op := range current.operations {
		for _, old := range base.operations {
			if old.ID == op.ID {
				return i
			}
		}
	}
	t.Fatal("no baseline operation in the current contract")
	return -1
}

// D88 (cross-review F2): dropping a top-level required entry is additive for
// a request-only schema (PasswordChangeRequest.current_password) and still
// refused for a schema a response reaches.
func TestAttackSPEC0009RequestOnlyRequiredRelaxation(t *testing.T) {
	base, err := loadBaseline(baselineInputs{strings.NewReader(contractText(t, spec0008OpenAPIFile)), strings.NewReader(contractText(t, spec0008ErrorsFile)), strings.NewReader(contractText(t, spec0008PermissionsFile))})
	if err != nil {
		t.Fatal(err)
	}
	load := func(text string) *contractState {
		t.Helper()
		state, err := loadBaseline(baselineInputs{strings.NewReader(text), strings.NewReader(contractText(t, "contracts/errors.yaml")), strings.NewReader(contractText(t, "contracts/permissions.yaml"))})
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	text := contractText(t, "contracts/openapi/panel.yaml")
	if err := checkAdditive(base, load(text)); err != nil {
		t.Fatalf("the current contract is not additive: %v", err)
	}
	if !requestOnlySchemas(load(text).document)["PasswordChangeRequest"] || requestOnlySchemas(load(text).document)["Session"] {
		t.Fatal("request-only detection")
	}
	response := replaceOnce(t, text, "      required: [user, expires_at, idle_expires_at]\n", "      required: [user, expires_at]\n")
	if err := checkAdditive(base, load(response)); err == nil || !strings.Contains(err.Error(), "required entry idle_expires_at was removed") {
		t.Fatalf("a response schema lost a required entry: %v", err)
	}
	// Re-check R1: the relaxation is exactly D88's pair. Any other required
	// request field (frozen since M1 or SPEC-0008) still fails.
	for _, c := range []struct{ name, old, new, want string }{
		{"LoginRequest.password", "      required: [identifier, password]\n      properties:\n        identifier:", "      required: [identifier]\n      properties:\n        identifier:", "LoginRequest: required entry password was removed"},
		{"PasswordChangeRequest.new_password", "      required: [new_password]\n      properties:\n        current_password:", "      required: []\n      properties:\n        current_password:", "PasswordChangeRequest: required entry new_password was removed"},
		{"PasswordResetConfirm.token", "    PasswordResetConfirm:\n      type: \"object\"\n      additionalProperties: false\n      required: [\"token\", \"password\"]\n", "    PasswordResetConfirm:\n      type: \"object\"\n      additionalProperties: false\n      required: [\"password\"]\n", "PasswordResetConfirm: required entry token was removed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := checkAdditive(base, load(replaceOnce(t, text, c.old, c.new))); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("dropping %s was accepted: %v", c.name, err)
			}
		})
	}
	// The pair also needs request-only-ness in the baseline: a baseline that
	// returns PasswordChangeRequest from a response keeps it required.
	exposed := replaceOnce(t, contractText(t, spec0008OpenAPIFile), "                $ref: '#/components/schemas/Session'\n", "                $ref: '#/components/schemas/PasswordChangeRequest'\n")
	if requestOnlySchemas(load(exposed).document)["PasswordChangeRequest"] {
		t.Fatal("a response-reached schema is not request-only")
	}
	exposedBase, err := loadBaseline(baselineInputs{strings.NewReader(exposed), strings.NewReader(contractText(t, spec0008ErrorsFile)), strings.NewReader(contractText(t, spec0008PermissionsFile))})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkAdditive(exposedBase, load(text)); err == nil || !strings.Contains(err.Error(), "PasswordChangeRequest: required entry current_password was removed") {
		t.Fatalf("relaxation applied although the baseline schema was not request-only: %v", err)
	}
	// SPEC-0014 D65 adds ServerCreateRequest.node_id (TestSPEC0014Schemas).
	if !maps.Equal(requiredRelaxations, map[string]string{"PasswordChangeRequest": "current_password", "ServerCreateRequest": "node_id"}) {
		t.Fatalf("requiredRelaxations = %v; a new pair needs a decision row", requiredRelaxations)
	}
	removed := replaceOnce(t, text, "          description: >-\n            Required when Account.has_password is true (SPEC-0009 D88);", "          description: >-\n            Required when Account.has_password is true (SPEC-0009 D88);")
	removed = strings.Replace(removed, "    PasswordChangeRequest:\n      type: object\n      additionalProperties: false\n      required: [new_password]\n      properties:\n        current_password:", "    PasswordChangeRequest:\n      type: object\n      additionalProperties: false\n      required: [new_password]\n      properties:\n        old_password:", 1)
	if err := checkAdditive(base, load(removed)); err == nil || !strings.Contains(err.Error(), "PasswordChangeRequest.properties.current_password was removed") {
		t.Fatalf("a request property removal must still be refused: %v", err)
	}
}

// D87-D90 annotations of the cross-review fix round.
func TestSPEC0009CrossReviewAnnotations(t *testing.T) {
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	if slices.Contains(names(lookup(lookup(schemas, "PasswordChangeRequest"), "required")), "current_password") {
		t.Error("current_password is optional (D88)")
	}
	for id, texts := range map[string][]string{
		"changePassword":         {"D88", "has_password"},
		"deleteAccount":          {"has_password is false", "D88"},
		"createIdentityProvider": {"auth_trust", "D89", "At most 64"},
		"updateIdentityProvider": {"enabled to true while create_users or link_by_email is set", "additions to allowed_algs", "azp_required to false", "D89"},
		"disableTotp":            {"409 mfa_last_factor", "D90"},
		"disableEmailMfa":        {"409 mfa_last_factor", "D90"},
		"deletePasskey":          {"409 mfa_last_factor", "D90"},
		"startIdentityLink":      {"Sec-Fetch-Site", "cross_origin_rejected"},
		"startSudoOAuth":         {"Sec-Fetch-Site", "cross_origin_rejected"},
	} {
		node := operationNode(t, paths, id)
		description := lookup(node, "description").Value
		for _, text := range texts {
			if !strings.Contains(description, text) {
				t.Errorf("%s description lacks %q", id, text)
			}
		}
	}
	for _, id := range []string{"disableTotp", "disableEmailMfa", "deletePasskey"} {
		if codes, _ := apierrors.OperationErrors(id); !slices.Contains(codes, "mfa_last_factor") {
			t.Errorf("%s lacks mfa_last_factor", id)
		}
	}
	for _, id := range []string{"startIdentityLink", "startSudoOAuth"} {
		if codes, _ := apierrors.OperationErrors(id); !slices.Contains(codes, "cross_origin_rejected") {
			t.Errorf("%s lacks cross_origin_rejected", id)
		}
	}
	if scheme := lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "securitySchemes"), "apiKeyBearer"); scheme == nil || lookup(scheme, "scheme").Value != "bearer" {
		t.Error("apiKeyBearer must be an HTTP bearer scheme (D18)")
	}
}
