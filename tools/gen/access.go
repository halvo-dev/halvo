package main

import (
	"fmt"
	"go/format"
	"io"
	"slices"
	"strings"
)

// accessSource is the SPEC-0009 access matrix (§ Access matrix, D38, D63).
const accessSource = "contracts/access.yaml"

// accessCredentials are the matrix columns in spec order.
var accessCredentials = []string{"no_session", "mfa_pending", "mfa_setup_required", "authenticated", "account_key", "application_key"}

// accessValues are the cell values: allow, deny, sudo (a sudo ticket of the
// last 15 min), root_sudo (sudo and a human root admin) and none (not
// applicable, logout without a session).
var accessValues = []string{"allow", "deny", "sudo", "root_sudo", "none"}

// publicAccessClass is outside the session model: credentials are ignored.
const publicAccessClass = "public"

type accessClass struct {
	Class string            `yaml:"class"`
	Row   string            `yaml:"row"`
	Note  string            `yaml:"note"`
	Cells map[string]string `yaml:"cells"`
}

type accessCatalog struct {
	Credentials []string      `yaml:"credentials"`
	Classes     []accessClass `yaml:"classes"`
}

func (c accessCatalog) class(name string) (accessClass, bool) {
	for _, entry := range c.Classes {
		if entry.Class == name {
			return entry, true
		}
	}
	return accessClass{}, false
}

func parseAccess(r io.Reader) (accessCatalog, error) {
	var c accessCatalog
	if err := decodeTypedCatalog(r, &c); err != nil {
		return accessCatalog{}, err
	}
	if !slices.Equal(c.Credentials, accessCredentials) {
		return accessCatalog{}, fmt.Errorf("credentials must be exactly %v", accessCredentials)
	}
	if len(c.Classes) == 0 || len(c.Classes) > 32 {
		return accessCatalog{}, fmt.Errorf("access classes must be 1 to 32")
	}
	seen := map[string]bool{}
	for _, entry := range c.Classes {
		if !activityKeyPattern.MatchString(entry.Class) || seen[entry.Class] {
			return accessCatalog{}, fmt.Errorf("invalid or duplicate access class %q", entry.Class)
		}
		seen[entry.Class] = true
		if strings.TrimSpace(entry.Row) == "" || strings.TrimSpace(entry.Note) == "" || len(entry.Note) > 1024 {
			return accessCatalog{}, fmt.Errorf("access class %s needs a row label and a bounded note", entry.Class)
		}
		if len(entry.Cells) != len(accessCredentials) {
			return accessCatalog{}, fmt.Errorf("access class %s must have one cell per credential", entry.Class)
		}
		allowsAny := false
		for _, credential := range accessCredentials {
			value, ok := entry.Cells[credential]
			if !ok || !slices.Contains(accessValues, value) {
				return accessCatalog{}, fmt.Errorf("access class %s: invalid cell %s", entry.Class, credential)
			}
			if value == "none" && credential != "no_session" {
				return accessCatalog{}, fmt.Errorf("access class %s: only no_session can be not applicable", entry.Class)
			}
			if (value == "sudo" || value == "root_sudo") && credential != "authenticated" {
				return accessCatalog{}, fmt.Errorf("access class %s: sudo applies to authenticated sessions only", entry.Class)
			}
			allowsAny = allowsAny || value != "deny"
		}
		if !allowsAny {
			return accessCatalog{}, fmt.Errorf("access class %s allows nothing", entry.Class)
		}
	}
	if _, ok := c.class(publicAccessClass); !ok {
		return accessCatalog{}, fmt.Errorf("the public access class is missing")
	}
	return c, nil
}

// accessImpliedErrors returns the codes an operation of the class must list
// in x-halvo-errors (SPEC-0009 § Access matrix legend, D8, D18, D38, D49,
// D51): a refused session state answers 403 mfa_required, a refused API key
// 403 api_key_not_allowed; a route that accepts a key can refuse it by its
// IP allowlist, as expired or revoked, as suspended or non-compliant, and
// refuses cookie and bearer together (400); sudo cells answer
// sudo_required, root cells root_session_required.
func accessImpliedErrors(c accessClass) []string {
	if c.Class == publicAccessClass {
		return nil
	}
	var codes []string
	add := func(code ...string) {
		for _, one := range code {
			if !slices.Contains(codes, one) {
				codes = append(codes, one)
			}
		}
	}
	for _, credential := range []string{"mfa_pending", "mfa_setup_required", "authenticated"} {
		if c.Cells[credential] == "deny" {
			add("mfa_required")
		}
	}
	for _, credential := range []string{"account_key", "application_key"} {
		switch c.Cells[credential] {
		case "deny":
			add("api_key_not_allowed")
		case "allow":
			add("api_key_ip_denied", "token_invalid", "account_suspended", "mfa_required", "bad_request")
		}
	}
	// D51: session authentication refuses a suspended user; every class
	// that needs a session declares it (logout ends a session regardless).
	if c.Cells["no_session"] == "deny" {
		add("account_suspended")
	}
	switch c.Cells["authenticated"] {
	case "sudo":
		add("sudo_required")
	case "root_sudo":
		add("sudo_required", "root_session_required")
	}
	slices.Sort(codes)
	return codes
}

// checkOperationAccess validates x-halvo-access on every operation of the
// current contract: a known class, the security declaration it implies (an
// operation reachable without a session declares security: []), the paths
// reserved for the MFA challenge and first-factor enrollment, no permission
// on client routes outside the grant-based classes, and the implied codes.
func checkOperationAccess(operations []operation, access accessCatalog) error {
	var problems []string
	for _, op := range operations {
		where := op.ID + " (" + op.Method + " " + op.Path + ")"
		if op.Access == "" {
			problems = append(problems, where+": missing x-halvo-access")
			continue
		}
		class, ok := access.class(op.Access)
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: unknown access class %q", where, op.Access))
			continue
		}
		if wantAuthenticated := class.Cells["no_session"] != "allow"; op.Authenticated != wantAuthenticated {
			problems = append(problems, fmt.Sprintf("%s: access class %s requires authenticated=%t", where, class.Class, wantAuthenticated))
		}
		if wantBearer := accessAllowsKey(class); op.Bearer != wantBearer {
			problems = append(problems, fmt.Sprintf("%s: access class %s requires the apiKeyBearer requirement=%t", where, class.Class, wantBearer))
		}
		for _, prefix := range keyDeniedPrefixes {
			if strings.HasPrefix(op.Path, prefix) && (class.Cells["account_key"] == "allow" || class.Cells["application_key"] == "allow") {
				problems = append(problems, fmt.Sprintf("%s: %s routes never accept an API key (D38), not class %s", where, prefix, class.Class))
			}
		}
		application := strings.HasPrefix(op.Path, "/api/application/")
		switch {
		case !strings.HasPrefix(op.Path, "/api/") && class.Class != publicAccessClass:
			problems = append(problems, where+": routes outside /api/ are public (SPEC-0010 D11, D17)")
		case application && !slices.Contains([]string{"application", "account_read", "account_mutation", "auth_trust"}, class.Class):
			problems = append(problems, fmt.Sprintf("%s: /api/application/ routes cannot be %s", where, class.Class))
		case strings.HasPrefix(op.Path, "/api/client/auth/mfa/") != (class.Class == "mfa_challenge"):
			problems = append(problems, where+": mfa_challenge is exactly /api/client/auth/mfa/*")
		case strings.HasPrefix(op.Path, "/api/client/auth/setup/") != (class.Class == "first_factor_setup"):
			problems = append(problems, where+": first_factor_setup is exactly /api/client/auth/setup/*")
		case strings.HasPrefix(op.Path, setupPathPrefix) != (class.Class == setupAccessClass):
			problems = append(problems, where+": setup_session is exactly /api/setup/*")
		case strings.HasPrefix(op.Path, "/api/client/servers") && class.Class != "client":
			problems = append(problems, where+": server routes are client routes")
		case !application && class.Class != "client" && class.Class != "auth_trust" && op.Permission != permissionNone:
			problems = append(problems, fmt.Sprintf("%s: %s routes carry no grant permission", where, class.Class))
		}
		for _, code := range accessImpliedErrors(class) {
			if !slices.Contains(op.Errors, code) {
				problems = append(problems, fmt.Sprintf("%s: access class %s implies %s in x-halvo-errors", where, class.Class, code))
			}
		}
	}
	if len(problems) > 0 {
		if len(problems) > 20 {
			problems = append(problems[:20], fmt.Sprintf("… and %d more", len(problems)-20))
		}
		return fmt.Errorf("x-halvo-access: %s", strings.Join(problems, "; "))
	}
	return nil
}

// keyDeniedPrefixes are the route prefixes no API key may reach (D38: auth,
// enrollment, sudo, factor, session, API-key, SSH-key, identity, email and
// account-deletion routes; SPEC-0012 D45(9): the setup wizard).
var keyDeniedPrefixes = []string{"/api/client/auth/", "/api/client/account", "/api/application/api-keys", setupPathPrefix}

// setupAccessClass and setupPathPrefix are the setup wizard's route class
// (SPEC-0012 D45(9)): exactly the /api/setup/* routes, authorized by the
// setup session cookie in the handler, never by an API key.
const (
	setupAccessClass = "setup_session"
	setupPathPrefix  = "/api/setup/"
)

// accessAllowsKey reports whether a class accepts an API key as bearer; the
// public class ignores credentials and declares no security.
func accessAllowsKey(c accessClass) bool {
	return c.Class != publicAccessClass && (c.Cells["account_key"] == "allow" || c.Cells["application_key"] == "allow")
}

func accessIdentifier(prefix, value string) string { return prefix + identifier(value) }

func renderAccessGo(access accessCatalog, operations []operation) ([]byte, error) {
	var w sourceWriter
	w.line("// Code generated by go run ./tools/gen from %s and contracts/openapi/panel.yaml; DO NOT EDIT.\n", accessSource)
	w.line("package permissions\n")
	w.line("// Credential is one column of the SPEC-0009 access matrix.\ntype Credential string\n\nconst (")
	for _, c := range accessCredentials {
		w.line("%s Credential = %q", accessIdentifier("Credential", c), c)
	}
	w.line(")\n")
	w.line("// Access is one cell of the access matrix: Sudo needs a sudo ticket of the\n// last 15 min, RootSudo additionally a human root admin, AccessNone is not\n// applicable.\ntype Access string\n\nconst (")
	for _, v := range accessValues {
		w.line("%s Access = %q", accessIdentifier("Access", v), v)
	}
	w.line(")\n")
	w.line("// RouteClass is one row of the access matrix (x-halvo-access).\ntype RouteClass string\n\nconst (")
	for _, c := range access.Classes {
		w.line("%s RouteClass = %q", accessIdentifier("Class", c.Class), c.Class)
	}
	w.line(")\n")
	w.line("// Credentials returns every matrix column in spec order.\nfunc Credentials() []Credential {\nreturn []Credential{")
	for _, c := range accessCredentials {
		w.line("%s,", accessIdentifier("Credential", c))
	}
	w.line("}\n}\n")
	w.line("// RouteClasses returns every matrix row in spec order.\nfunc RouteClasses() []RouteClass {\nreturn []RouteClass{")
	for _, c := range access.Classes {
		w.line("%s,", accessIdentifier("Class", c.Class))
	}
	w.line("}\n}\n")
	w.line("// ClassAccess returns the cell of a route class and credential.\nfunc ClassAccess(class RouteClass, credential Credential) (Access, bool) {\nswitch class {")
	for _, c := range access.Classes {
		w.line("case %s:\nswitch credential {", accessIdentifier("Class", c.Class))
		for _, credential := range accessCredentials {
			w.line("case %s:\nreturn %s, true", accessIdentifier("Credential", credential), accessIdentifier("Access", c.Cells[credential]))
		}
		w.line("}")
	}
	w.line("}\nreturn \"\", false\n}\n")
	w.line("// OperationClass returns the x-halvo-access route class of an operation.\nfunc OperationClass(operationID string) (RouteClass, bool) {\nswitch operationID {")
	for _, op := range operations {
		w.line("case %q:\nreturn %s, true", op.ID, accessIdentifier("Class", op.Access))
	}
	w.line("default:\nreturn \"\", false\n}\n}")
	return format.Source(w.Bytes())
}

func renderAccessTS(access accessCatalog, operations []operation) []byte {
	var w sourceWriter
	w.line("\n/** SPEC-0009 § Access matrix (contracts/access.yaml); the panel decides. */")
	w.line("export type Credential = %s;", tsUnion(accessCredentials))
	w.line("export type Access = %s;", tsUnion(accessValues))
	classes := make([]string, len(access.Classes))
	for i, c := range access.Classes {
		classes[i] = c.Class
	}
	w.line("export type RouteClass = %s;\n", tsUnion(classes))
	w.line("export const accessMatrix: { readonly [K in RouteClass]: { readonly [C in Credential]: Access } } = {")
	for _, c := range access.Classes {
		var cells []string
		for _, credential := range accessCredentials {
			cells = append(cells, credential+": "+tsString(c.Cells[credential]))
		}
		w.line("  %s: { %s },", c.Class, strings.Join(cells, ", "))
	}
	w.line("};\n")
	w.line("/** The x-halvo-access route class of every operation. */")
	w.line("export const operationAccess: { readonly [operationId: string]: RouteClass } = {")
	for _, op := range operations {
		w.line("  %s: %s,", tsString(op.ID), tsString(op.Access))
	}
	w.line("};")
	return w.Bytes()
}
