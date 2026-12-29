package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// The daemon File API contract (SPEC-0003 D22): contracts/openapi/daemon.yaml
// is validated with the YAML subset and catalog rules of the panel contract
// plus the data-path rules below, and rendered into gen/datapath.
const (
	daemonOpenAPI      = "contracts/openapi/daemon.yaml"
	backupDownloadPath = "/api/servers/{server_id}/backups/{backup_id}/download"
	// SPEC-0011 D4 (TASK-0103): the node-to-node transfer stream, the only
	// route of scope transfer and the only route outside a server's path.
	transferStreamPath      = "/api/transfers/{transfer_id}/stream"
	transferStreamOperation = "streamTransfer"
	transferScope           = "transfer"
	daemonPathRoot          = "/api/servers/{server_id}/fs/"
	datapathSources         = "contracts/openapi/daemon.yaml and contracts/errors.yaml"
	// SPEC-0014 D19, D60 (TASK-0128): the full install log, the only REST
	// route of scope install.read (the install output WebSocket is the
	// other route of that scope, outside daemon.yaml like the console).
	installLogPath      = "/api/servers/{server_id}/install/log"
	installLogOperation = "getInstallLog"
	installReadScope    = "install.read"
	consoleLogPath      = "/api/servers/{server_id}/console/log"
	consoleLogOperation = "getConsoleLog"
	consoleReadScope    = "console.read"
	// SPEC-0016 D27 (TASK-0615): the link endpoints, the only routes with a
	// token in the URL.
	linkPathRoot = "/api/links/servers/{server_id}/"
)

// dataScopes is the data-path scope enum with the permissions each scope may
// carry (SPEC-0003 D2, D25). The old M1 scopes file.upload and file.download
// are not in it and are therefore rejected as unknown, without an alias.
var dataScopes = []struct {
	Scope string
	Perms []string
}{
	{"console", []string{"console.command"}},
	{"files.read", []string{"files.read_content"}},
	{"files.write", []string{"files.create", "files.update", "files.delete", "files.archive", "files.read_content"}},
	{"backup.download", nil},
	{"transfer", nil},
	// SPEC-0014 D60: the full install log and the install output stream;
	// no permissions (the panel checks admin.servers.install_log).
	{"install.read", nil},
	{consoleReadScope, nil},
}

// dataPerms is every data-path permission in a stable order.
var dataPerms = []string{"console.command", "files.read_content", "files.create", "files.update", "files.delete", "files.archive"}

// sharedDaemonCodes are listed by every File API operation (§ Contract delta).
var sharedDaemonCodes = []string{
	"bad_request", "internal", "rate_limited", "token_invalid", "token_expired", "session_revoked",
	"authorization_unavailable", "cross_origin_rejected", "not_found", "server_not_ready",
}

var daemonExtensions = []string{
	"x-halvo-scope", "x-halvo-data-perms", "x-halvo-data-perms-by-param", "x-halvo-route-class",
	"x-halvo-token-in-body", "x-halvo-errors",
}

// File downloads (SPEC-0003), backup downloads (SPEC-0006), the
// download-session exchange and the archive download (SPEC-0014 D34, D47)
// carry tokens in the form body instead of the Authorization header (D8,
// D30): browser form POSTs. formTokenOperations is the closed list with each
// operation's exact POST path and scope.
const (
	formTokenOperation = "downloadFile"
	formTokenMethod    = "POST"
	formTokenPath      = daemonPathRoot + "download"
	formTokenField     = "token"
)

type formTokenRoute struct{ ID, Path, Scope string }

var formTokenOperations = []formTokenRoute{
	{formTokenOperation, formTokenPath, "files.read"},
	{"downloadBackup", backupDownloadPath, "backup.download"},
	{"createDownloadSession", daemonPathRoot + "download-sessions", "files.read"},
	{"downloadArchive", daemonPathRoot + "download-archive", "files.read"},
}

// SPEC-0014 D34, D61: the download-session reads are the only routes
// authorized by a cookie instead of a token. They answer every refusal with
// the one code download_session_invalid (no oracle), so they declare none of
// the token codes; gen/datapath lists them in SessionEndpoints.
const (
	sessionCookieScheme = "downloadSession"
	sessionCookieName   = "__Secure-halvo_dl"
	sessionPath         = daemonPathRoot + "download-sessions/{session_id}"
	// SPEC-0006 D124 (TASK-0511): the reads of a resumable backup download.
	backupSessionPath = "/api/servers/{server_id}/backups/{backup_id}/download-sessions/{session_id}"
)

type sessionCookieRoute struct{ ID, Method, Path, Scope string }

var sessionCookieOperations = []sessionCookieRoute{
	{"getDownloadSession", "GET", sessionPath, "files.read"},
	{"headDownloadSession", "HEAD", sessionPath, "files.read"},
	{"getBackupDownloadSession", "GET", backupSessionPath, "backup.download"},
	{"headBackupDownloadSession", "HEAD", backupSessionPath, "backup.download"},
}

// sessionDaemonCodes are listed by every cookie-session operation;
// sessionRefusedCodes never are (D61: one uniform 404 instead; the cookie is
// verified before any server state, so a deletion is not observable).
var (
	sessionDaemonCodes  = []string{"bad_request", "cross_origin_rejected", "download_session_invalid", "internal", "rate_limited", "server_not_ready"}
	sessionRefusedCodes = []string{"authorization_unavailable", "forbidden", "not_found", "server_deleting", "session_revoked", "token_expired", "token_invalid", "unauthorized"}
)

// SPEC-0016 D27 (TASK-0615): the link endpoints are the only routes with their
// credential in the query, a link token that opens one of them once and
// nothing else. linkTokenOperations is the closed list. They answer every
// refused token with the one code token_invalid (no oracle; session_revoked
// ends a request that already runs) and declare no
// permission: the panel checked it when it made the link, and the versions in
// the link's state stand for it (S-03). gen/datapath lists them in
// LinkEndpoints.
const (
	linkTokenScheme = "linkToken"
	linkTokenQuery  = "token"
)

type linkTokenRoute struct{ ID, Method, Path, Scope string }

var linkTokenOperations = []linkTokenRoute{
	{"linkDownloadFile", "GET", linkPathRoot + "files/download", "files.read"},
	{"linkUploadFiles", "POST", linkPathRoot + "files/upload", "files.write"},
	{"linkDownloadBackup", "GET", linkPathRoot + "backups/{backup_id}/download", "backup.download"},
}

var (
	linkDaemonCodes  = []string{"authorization_unavailable", "bad_request", "internal", "not_found", "rate_limited", "server_not_ready", "session_revoked", "token_invalid"}
	linkRefusedCodes = []string{"cross_origin_rejected", "download_session_invalid", "forbidden", "token_expired", "unauthorized"}
)

// multipartBody is the body of linkUploadFiles only.
const multipartBody = "multipart/form-data"

var daemonBodyTypes = []string{"application/json", "application/octet-stream", "application/x-www-form-urlencoded", multipartBody}

// dataOperation is one validated File API operation with its Halvo metadata.
type dataOperation struct {
	ID                  string
	Method              string // upper case
	Path                string
	Scope               string
	Perms               []string // all required; empty for by-param operations
	ByParam             *dataPermsByParam
	RouteClass          string // "transfer" or "rest"
	CredentialFormField string // the form field holding the token; empty for bearer operations
	CredentialCookie    string // the session cookie (SPEC-0014 D61); empty for token operations
	CredentialQuery     string // the query parameter of a link token (SPEC-0016 D27); empty otherwise
	Errors              []string
}

type dataPermsByParam struct {
	Param  string
	Values []paramPerms // in enum order
}

type paramPerms struct {
	Value string
	Perms []string
}

func allowedPerms(scope string) ([]string, bool) {
	for _, s := range dataScopes {
		if s.Scope == scope {
			return s.Perms, true
		}
	}
	return nil, false
}

// Frozen daemon routes keep their identity, credential placement, exact scope,
// permission mapping and stream class. Error declarations may only grow.
func checkDaemonAdditive(base, current []dataOperation) error {
	for _, old := range base {
		i := slices.IndexFunc(current, func(op dataOperation) bool { return op.ID == old.ID })
		if i < 0 {
			return fmt.Errorf("removed daemon operation %s", old.ID)
		}
		op := current[i]
		if op.Method != old.Method || op.Path != old.Path || op.Scope != old.Scope || op.RouteClass != old.RouteClass || op.CredentialFormField != old.CredentialFormField || op.CredentialCookie != old.CredentialCookie || op.CredentialQuery != old.CredentialQuery || !slices.Equal(op.Perms, old.Perms) || !reflect.DeepEqual(op.ByParam, old.ByParam) {
			return fmt.Errorf("changed security or route of %s", old.ID)
		}
		for _, code := range old.Errors {
			if !slices.Contains(op.Errors, code) {
				return fmt.Errorf("%s removed error %s", old.ID, code)
			}
		}
	}
	return nil
}

// validateDaemonOperations checks every File API operation and returns them
// sorted by operation ID. It is the gate that makes an endpoint without an
// explicit scope and permissions ungeneratable (S-02).
func validateDaemonOperations(document *yaml.Node, errorCodes map[string]bool) ([]dataOperation, error) {
	if lookup(document, "webhooks") != nil {
		return nil, fmt.Errorf("OpenAPI webhooks are not allowed")
	}
	if lookup(document, "security") != nil {
		return nil, fmt.Errorf("top-level security is not allowed; every operation declares its own")
	}
	paths := lookup(document, "paths")
	if paths == nil || paths.Kind != yaml.MappingNode || len(paths.Content) == 0 {
		return nil, fmt.Errorf("OpenAPI paths are missing")
	}
	components := lookup(document, "components")
	var operations []dataOperation
	seenIDs := map[string]bool{}
	for i := 0; i < len(paths.Content); i += 2 {
		path, item := paths.Content[i].Value, paths.Content[i+1]
		if path != backupDownloadPath && path != backupSessionPath && path != transferStreamPath && path != installLogPath && path != consoleLogPath && !isLinkPath(path) && (!strings.HasPrefix(path, daemonPathRoot) || len(path) == len(daemonPathRoot)) {
			return nil, fmt.Errorf("path %q is outside %s", path, daemonPathRoot)
		}
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("path %q is not a mapping", path)
		}
		for _, key := range mappingKeys(item) {
			if key == "parameters" {
				return nil, fmt.Errorf("path %q: path-level parameters are not allowed; every operation declares its own", path)
			}
			if !slices.Contains(httpMethods, key) && !slices.Contains(pathItemKeys, key) {
				return nil, fmt.Errorf("path %q: key %q is not allowed", path, key)
			}
		}
		for j := 0; j < len(item.Content); j += 2 {
			method := item.Content[j].Value
			if !slices.Contains(httpMethods, method) {
				continue
			}
			op, err := validateDaemonOperation(path, method, item.Content[j+1], components, errorCodes)
			if err != nil {
				return nil, err
			}
			if seenIDs[op.ID] {
				return nil, fmt.Errorf("duplicate operationId %q", op.ID)
			}
			seenIDs[op.ID] = true
			operations = append(operations, op)
		}
	}
	if len(operations) == 0 {
		return nil, fmt.Errorf("OpenAPI has no operations")
	}
	slices.SortFunc(operations, func(a, b dataOperation) int { return strings.Compare(a.ID, b.ID) })
	return operations, nil
}

func validateDaemonOperation(path, method string, node, components *yaml.Node, errorCodes map[string]bool) (dataOperation, error) {
	where := strings.ToUpper(method) + " " + path
	if node.Kind != yaml.MappingNode {
		return dataOperation{}, fmt.Errorf("%s: operation is not a mapping", where)
	}
	if lookup(node, "callbacks") != nil {
		return dataOperation{}, fmt.Errorf("%s: callbacks are not allowed", where)
	}
	id, ok := stringValue(lookup(node, "operationId"))
	if !ok || !operationIDPattern.MatchString(id) {
		return dataOperation{}, fmt.Errorf("%s: missing or invalid operationId", where)
	}
	where = id + " (" + where + ")"
	op := dataOperation{ID: id, Method: strings.ToUpper(method), Path: path}
	for _, key := range mappingKeys(node) {
		if strings.HasPrefix(key, "x-halvo-") && !slices.Contains(daemonExtensions, key) {
			return dataOperation{}, fmt.Errorf("%s: unknown extension %q", where, key)
		}
	}
	fail := func(err error) (dataOperation, error) { return dataOperation{}, fmt.Errorf("%s: %w", where, err) }

	scope, ok := stringValue(lookup(node, "x-halvo-scope"))
	if !ok {
		return fail(fmt.Errorf("missing x-halvo-scope"))
	}
	allowed, known := allowedPerms(scope)
	if !known {
		return fail(fmt.Errorf("x-halvo-scope %q is not a data-path scope", scope))
	}
	op.Scope = scope
	all, byParam := lookup(node, "x-halvo-data-perms"), lookup(node, "x-halvo-data-perms-by-param")
	switch {
	case all != nil && byParam != nil:
		return fail(fmt.Errorf("x-halvo-data-perms and x-halvo-data-perms-by-param are mutually exclusive"))
	case all != nil:
		perms, err := permList(all, allowed, scope, true)
		if err != nil {
			return fail(fmt.Errorf("x-halvo-data-perms: %w", err))
		}
		op.Perms = perms
	case byParam != nil:
		rule, err := validateByParam(byParam, node, components, allowed, scope)
		if err != nil {
			return fail(fmt.Errorf("x-halvo-data-perms-by-param: %w", err))
		}
		op.ByParam = rule
	default:
		return fail(fmt.Errorf("missing x-halvo-data-perms or x-halvo-data-perms-by-param"))
	}

	// SPEC-0011 D4, D11: scope transfer exists only for the transfer stream,
	// and the stream accepts no other scope.
	isStream := id == transferStreamOperation && method == "post" && path == transferStreamPath
	if (scope == transferScope) != isStream || (path == transferStreamPath) != isStream {
		return fail(fmt.Errorf("scope transfer is exactly POST %s (%s)", transferStreamPath, transferStreamOperation))
	}

	// SPEC-0014 D60: scope install.read exists only for the install log, and
	// the install log accepts no other scope.
	isInstallLog := id == installLogOperation && method == "get" && path == installLogPath
	if (scope == installReadScope) != isInstallLog || (path == installLogPath) != isInstallLog {
		return fail(fmt.Errorf("scope install.read is exactly GET %s (%s)", installLogPath, installLogOperation))
	}
	isConsoleLog := id == consoleLogOperation && method == "get" && path == consoleLogPath
	if (scope == consoleReadScope) != isConsoleLog || (path == consoleLogPath) != isConsoleLog {
		return fail(fmt.Errorf("scope console.read is exactly GET %s (%s)", consoleLogPath, consoleLogOperation))
	}

	tokenInBody, cookie, query, err := daemonSecurity(node, components)
	if err != nil {
		return fail(err)
	}
	if err := checkFormTokenException(op, tokenInBody); err != nil {
		return fail(err)
	}
	if err := checkSessionCookieException(op, cookie); err != nil {
		return fail(err)
	}
	if err := checkLinkTokenException(op, query); err != nil {
		return fail(err)
	}
	op.CredentialFormField = tokenInBody
	op.CredentialCookie = cookie
	op.CredentialQuery = query

	bodyType, err := daemonBodyType(node)
	if err != nil {
		return fail(err)
	}
	if (bodyType == multipartBody) != (query != "" && op.Method == "POST") {
		return fail(fmt.Errorf("a %s body is exactly the body of a link upload", multipartBody))
	}
	class, ok := stringValue(lookup(node, "x-halvo-route-class"))
	if !ok || (class != "transfer" && class != "rest") {
		return fail(fmt.Errorf("x-halvo-route-class must be transfer or rest"))
	}
	streamResponse, err := respondsWithStream(node, components)
	if err != nil {
		return fail(err)
	}
	streams := bodyType == "application/octet-stream" || bodyType == multipartBody || streamResponse
	if streams != (class == "transfer") {
		return fail(fmt.Errorf("x-halvo-route-class %s does not match: octet-stream bodies use transfer, every other operation rest (D40)", class))
	}
	op.RouteClass = class

	codes, err := errorList(lookup(node, "x-halvo-errors"), errorCodes)
	if err != nil {
		return fail(err)
	}
	op.Errors = codes
	parameters := lookup(node, "parameters")
	required := append([]string(nil), sharedDaemonCodes...)
	if len(op.Perms) > 0 || op.ByParam != nil {
		required = append(required, "forbidden")
	}
	if cookie != "" {
		// D61: the session's grant was checked at the exchange; a session
		// route has no perms and refuses everything with one code.
		if len(op.Perms) > 0 || op.ByParam != nil {
			return fail(fmt.Errorf("a download-session route declares no data-path permissions (the exchange checked them)"))
		}
		for _, code := range sessionRefusedCodes {
			if slices.Contains(op.Errors, code) {
				return fail(fmt.Errorf("a download-session route answers download_session_invalid, never %s (D61)", code))
			}
		}
		required = slices.Clone(sessionDaemonCodes)
	}
	if query != "" {
		if len(op.Perms) > 0 || op.ByParam != nil {
			return fail(fmt.Errorf("a link route declares no data-path permissions (the panel checked them)"))
		}
		for _, code := range linkRefusedCodes {
			if slices.Contains(op.Errors, code) {
				return fail(fmt.Errorf("a link route answers token_invalid, never %s (SPEC-0016 D27)", code))
			}
		}
		required = slices.Clone(linkDaemonCodes)
	}
	if (parameters != nil && len(parameters.Content) > 0) || bodyType != "" {
		required = append(required, "validation_failed")
	}
	for _, code := range required {
		if !slices.Contains(op.Errors, code) {
			return fail(fmt.Errorf("x-halvo-errors lacks the shared code %q", code))
		}
	}
	if slices.Contains(op.Errors, "unauthorized") {
		return fail(fmt.Errorf("the data path answers token_invalid, never unauthorized"))
	}
	return op, nil
}

// permList reads a list of data-path permissions allowed for scope.
func permList(n *yaml.Node, allowed []string, scope string, allowEmpty bool) ([]string, error) {
	if n.Kind != yaml.SequenceNode || (!allowEmpty && len(n.Content) == 0) {
		return nil, fmt.Errorf("must be a list of permissions")
	}
	perms := []string{}
	for _, item := range n.Content {
		perm, ok := stringValue(item)
		switch {
		case !ok:
			return nil, fmt.Errorf("entries must be strings")
		case !slices.Contains(dataPerms, perm):
			return nil, fmt.Errorf("unknown permission %q", perm)
		case !slices.Contains(allowed, perm):
			return nil, fmt.Errorf("permission %q is not allowed for scope %s (D25)", perm, scope)
		case slices.Contains(perms, perm):
			return nil, fmt.Errorf("duplicate permission %q", perm)
		}
		perms = append(perms, perm)
	}
	return perms, nil
}

func validateByParam(rule, node, components *yaml.Node, allowed []string, scope string) (*dataPermsByParam, error) {
	if rule.Kind != yaml.MappingNode || len(rule.Content) != 4 {
		return nil, fmt.Errorf("must have exactly the keys param and values")
	}
	param, ok := stringValue(lookup(rule, "param"))
	if !ok || param == "" {
		return nil, fmt.Errorf("param must be a non-empty string")
	}
	values := lookup(rule, "values")
	if values == nil || values.Kind != yaml.MappingNode || len(values.Content) == 0 {
		return nil, fmt.Errorf("values must be a non-empty mapping")
	}
	enum, err := queryEnum(param, node, components)
	if err != nil {
		return nil, err
	}
	mapped := map[string][]string{}
	for i := 0; i < len(values.Content); i += 2 {
		value := values.Content[i].Value
		if _, twice := mapped[value]; twice {
			return nil, fmt.Errorf("value %q is mapped twice", value)
		}
		if !slices.Contains(enum, value) {
			return nil, fmt.Errorf("value %q is not in the enum of %s", value, param)
		}
		perms, err := permList(values.Content[i+1], allowed, scope, false)
		if err != nil {
			return nil, fmt.Errorf("value %q: %w", value, err)
		}
		mapped[value] = perms
	}
	result := &dataPermsByParam{Param: param}
	for _, value := range enum {
		perms, ok := mapped[value]
		if !ok {
			return nil, fmt.Errorf("enum value %q of %s is not mapped", value, param)
		}
		result.Values = append(result.Values, paramPerms{value, perms})
	}
	return result, nil
}

// resolveParameter follows at most one local parameter reference.
func resolveDaemonParameter(n, components *yaml.Node) (*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("parameter is not a mapping")
	}
	ref := lookup(n, "$ref")
	if ref == nil {
		return n, nil
	}
	target, ok := stringValue(ref)
	name, found := strings.CutPrefix(target, "#/components/parameters/")
	if !ok || !found {
		return nil, fmt.Errorf("unsupported parameter reference %q", target)
	}
	resolved := lookup(lookup(components, "parameters"), name)
	if resolved == nil || resolved.Kind != yaml.MappingNode || lookup(resolved, "$ref") != nil {
		return nil, fmt.Errorf("parameter reference %q does not resolve to a parameter", target)
	}
	return resolved, nil
}

// queryEnum returns the enum of a required string query parameter of the
// operation.
func queryEnum(param string, node, components *yaml.Node) ([]string, error) {
	parameters := lookup(node, "parameters")
	if parameters == nil || parameters.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("operation has no parameters")
	}
	for _, item := range parameters.Content {
		p, err := resolveDaemonParameter(item, components)
		if err != nil {
			return nil, err
		}
		if name, _ := stringValue(lookup(p, "name")); name != param {
			continue
		}
		if in, _ := stringValue(lookup(p, "in")); in != "query" {
			return nil, fmt.Errorf("parameter %s must be in the query", param)
		}
		if required := lookup(p, "required"); required == nil || required.Tag != "!!bool" || required.Value != "true" {
			return nil, fmt.Errorf("parameter %s must be required", param)
		}
		schema, err := resolveSchema(lookup(p, "schema"), components)
		if err != nil {
			return nil, fmt.Errorf("parameter %s: %w", param, err)
		}
		if kind, ok := stringValue(lookup(schema, "type")); !ok || kind != "string" {
			return nil, fmt.Errorf("parameter %s must be of type string", param)
		}
		enumNode := lookup(schema, "enum")
		if enumNode == nil || enumNode.Kind != yaml.SequenceNode || len(enumNode.Content) == 0 {
			return nil, fmt.Errorf("parameter %s must have an enum", param)
		}
		var enum []string
		for _, item := range enumNode.Content {
			value, ok := stringValue(item)
			if !ok || slices.Contains(enum, value) {
				return nil, fmt.Errorf("parameter %s enum values must be unique strings", param)
			}
			enum = append(enum, value)
		}
		return enum, nil
	}
	return nil, fmt.Errorf("parameter %s is not declared", param)
}

// daemonSecurity accepts exactly four forms: `security: [{dataPathToken: []}]`
// (bearer token), `security: []` together with x-halvo-token-in-body
// naming a required string field of the operation's form body,
// `security: [{downloadSession: []}]` (the SPEC-0014 D61 session cookie) and
// `security: [{linkToken: []}]` (the SPEC-0016 D27 link token). It returns the
// form field for the second form, the cookie name for the third and the query
// parameter for the fourth.
func daemonSecurity(node, components *yaml.Node) (field, cookie, query string, err error) {
	security := lookup(node, "security")
	if security == nil || security.Kind != yaml.SequenceNode {
		return "", "", "", fmt.Errorf("security must be declared explicitly as a list")
	}
	inBody := lookup(node, "x-halvo-token-in-body")
	if len(security.Content) == 0 {
		field, ok := stringValue(inBody)
		if !ok || field == "" {
			return "", "", "", fmt.Errorf("security: [] needs x-halvo-token-in-body naming the form field of the token")
		}
		if err := checkFormTokenField(field, node, components); err != nil {
			return "", "", "", fmt.Errorf("x-halvo-token-in-body: %w", err)
		}
		return field, "", "", nil
	}
	if inBody != nil {
		return "", "", "", fmt.Errorf("x-halvo-token-in-body is only allowed with security: []")
	}
	requirement := security.Content[0]
	const forms = "security must be [{dataPathToken: []}], [{downloadSession: []}], [{linkToken: []}] or [] with x-halvo-token-in-body"
	if len(security.Content) != 1 || requirement.Kind != yaml.MappingNode || len(requirement.Content) != 2 {
		return "", "", "", errors.New(forms)
	}
	schemeName := requirement.Content[0].Value
	scopes := requirement.Content[1]
	if !slices.Contains([]string{"dataPathToken", sessionCookieScheme, linkTokenScheme}, schemeName) || scopes.Kind != yaml.SequenceNode || len(scopes.Content) != 0 {
		return "", "", "", errors.New(forms)
	}
	scheme := lookup(lookup(components, "securitySchemes"), schemeName)
	kind, _ := stringValue(lookup(scheme, "type"))
	if schemeName == sessionCookieScheme {
		in, _ := stringValue(lookup(scheme, "in"))
		name, _ := stringValue(lookup(scheme, "name"))
		if kind != "apiKey" || in != "cookie" || name != sessionCookieName {
			return "", "", "", fmt.Errorf("security scheme %s must be the %s cookie", sessionCookieScheme, sessionCookieName)
		}
		return "", sessionCookieName, "", nil
	}
	if schemeName == linkTokenScheme {
		in, _ := stringValue(lookup(scheme, "in"))
		name, _ := stringValue(lookup(scheme, "name"))
		if kind != "apiKey" || in != "query" || name != linkTokenQuery {
			return "", "", "", fmt.Errorf("security scheme %s must be the query parameter %s", linkTokenScheme, linkTokenQuery)
		}
		return "", "", linkTokenQuery, nil
	}
	name, _ := stringValue(lookup(scheme, "scheme"))
	if kind != "http" || name != "bearer" {
		return "", "", "", fmt.Errorf("security scheme dataPathToken must be HTTP bearer")
	}
	return "", "", "", nil
}

// checkSessionCookieException limits the session cookie to exactly the
// operations of sessionCookieOperations with their method, path and scope,
// and requires each of them to use it (SPEC-0014 D34, D61; SPEC-0006 D124).
func checkSessionCookieException(op dataOperation, cookie string) error {
	listed := slices.ContainsFunc(sessionCookieOperations, func(s sessionCookieRoute) bool { return s.ID == op.ID })
	exact := slices.Contains(sessionCookieOperations, sessionCookieRoute{op.ID, op.Method, op.Path, op.Scope})
	switch {
	case cookie != "" && !exact:
		return fmt.Errorf("the %s cookie is allowed only for getDownloadSession and headDownloadSession at %s with scope files.read, and getBackupDownloadSession and headBackupDownloadSession at %s with scope backup.download", sessionCookieName, sessionPath, backupSessionPath)
	case cookie == "" && listed:
		return fmt.Errorf("%s must be authorized by the %s cookie (security: [{%s: []}]) at its exact path", op.ID, sessionCookieName, sessionCookieScheme)
	case cookie == "" && (op.Path == sessionPath || op.Path == backupSessionPath):
		return fmt.Errorf("%s is reserved for the download-session reads", op.Path)
	}
	return nil
}

func isLinkPath(path string) bool {
	return slices.ContainsFunc(linkTokenOperations, func(l linkTokenRoute) bool { return l.Path == path })
}

// checkLinkTokenException limits the link token to exactly the operations of
// linkTokenOperations with their method, path and scope, and requires each of
// them to use it (SPEC-0016 D27): a token in a URL opens nothing else.
func checkLinkTokenException(op dataOperation, query string) error {
	listed := slices.ContainsFunc(linkTokenOperations, func(l linkTokenRoute) bool { return l.ID == op.ID })
	exact := slices.Contains(linkTokenOperations, linkTokenRoute{op.ID, op.Method, op.Path, op.Scope})
	switch {
	case query != "" && !exact:
		return fmt.Errorf("a link token is allowed only for the link routes at their exact methods, paths and scopes")
	case query == "" && (listed || isLinkPath(op.Path)):
		return fmt.Errorf("%s must be authorized by a link token (security: [{%s: []}])", op.ID, linkTokenScheme)
	}
	return nil
}

// checkFormTokenException limits the form-token exception to exactly the
// operations of formTokenOperations at their exact POST paths and scopes
// with the field token, and requires each of them to use it; every other
// operation reads no body byte before verification (D30) and therefore
// uses bearer security (or, SPEC-0014 D61, the session cookie).
func checkFormTokenException(op dataOperation, tokenInBody string) error {
	listed := slices.ContainsFunc(formTokenOperations, func(f formTokenRoute) bool { return f.ID == op.ID })
	exact := slices.ContainsFunc(formTokenOperations, func(f formTokenRoute) bool {
		return f.ID == op.ID && op.Method == formTokenMethod && op.Path == f.Path && op.Scope == f.Scope
	})
	switch {
	case tokenInBody != "" && !exact:
		return fmt.Errorf("security: [] with x-halvo-token-in-body is allowed only for %s at their exact POST paths and scopes", formRouteIDs())
	case tokenInBody == "" && listed:
		return fmt.Errorf("%s must carry its token in the form body (security: [], x-halvo-token-in-body: %s) at its exact POST path", op.ID, formTokenField)
	case tokenInBody != "" && tokenInBody != formTokenField:
		return fmt.Errorf("x-halvo-token-in-body must be %s", formTokenField)
	}
	return nil
}

func formRouteIDs() string {
	names := make([]string, len(formTokenOperations))
	for i, f := range formTokenOperations {
		names[i] = f.ID
	}
	return strings.Join(names, ", ")
}

// checkFormTokenField requires field to be a required string property of the
// operation's only, required application/x-www-form-urlencoded body.
func checkFormTokenField(field string, node, components *yaml.Node) error {
	body := lookup(node, "requestBody")
	if body == nil {
		return fmt.Errorf("operation has no request body")
	}
	if required := lookup(body, "required"); required == nil || required.Tag != "!!bool" || required.Value != "true" {
		return fmt.Errorf("request body must be required")
	}
	content := lookup(body, "content")
	if content == nil || content.Kind != yaml.MappingNode || len(content.Content) != 2 || content.Content[0].Value != "application/x-www-form-urlencoded" {
		return fmt.Errorf("request body must have exactly one application/x-www-form-urlencoded content")
	}
	schema, err := resolveSchema(lookup(content.Content[1], "schema"), components)
	if err != nil {
		return err
	}
	if kind, _ := stringValue(lookup(schema, "type")); kind != "object" {
		return fmt.Errorf("form body schema must be an object")
	}
	names, err := yamlStrings(lookup(schema, "required"), "form body required")
	if err != nil || !slices.Contains(names, field) {
		return fmt.Errorf("field %s is not a required property of the form body", field)
	}
	property, err := resolveSchema(lookup(lookup(schema, "properties"), field), components)
	if err != nil {
		return fmt.Errorf("field %s: %w", field, err)
	}
	if kind, ok := stringValue(lookup(property, "type")); !ok || kind != "string" {
		return fmt.Errorf("field %s must be of type string", field)
	}
	return nil
}

// daemonBodyType returns the operation's only request content type, or "".
func daemonBodyType(node *yaml.Node) (string, error) {
	body := lookup(node, "requestBody")
	if body == nil {
		return "", nil
	}
	content := lookup(body, "content")
	if content == nil || content.Kind != yaml.MappingNode || len(content.Content) != 2 {
		return "", fmt.Errorf("request body must have exactly one content type")
	}
	if kind := content.Content[0].Value; slices.Contains(daemonBodyTypes, kind) {
		return kind, nil
	}
	return "", fmt.Errorf("request body content type %q is not allowed", content.Content[0].Value)
}

func respondsWithStream(node, components *yaml.Node) (bool, error) {
	responses := lookup(node, "responses")
	if responses == nil || responses.Kind != yaml.MappingNode {
		return false, nil
	}
	for i := 1; i < len(responses.Content); i += 2 {
		response, err := resolveResponse(responses.Content[i], components)
		if err != nil {
			return false, fmt.Errorf("response %s: %w", responses.Content[i-1].Value, err)
		}
		if lookup(lookup(response, "content"), "application/octet-stream") != nil || lookup(lookup(response, "content"), "application/gzip") != nil {
			return true, nil
		}
	}
	return false, nil
}

// resolveResponse follows at most one local #/components/responses/
// reference; any other or a nested reference is rejected, so a stream
// response can never hide behind a reference (D40).
func resolveResponse(n, components *yaml.Node) (*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("response is not a mapping")
	}
	ref := lookup(n, "$ref")
	if ref == nil {
		return n, nil
	}
	target, ok := stringValue(ref)
	name, found := strings.CutPrefix(target, "#/components/responses/")
	if !ok || !found {
		return nil, fmt.Errorf("unsupported response reference %q", target)
	}
	resolved := lookup(lookup(components, "responses"), name)
	if resolved == nil || resolved.Kind != yaml.MappingNode || lookup(resolved, "$ref") != nil {
		return nil, fmt.Errorf("response reference %q does not resolve to a response", target)
	}
	return resolved, nil
}

// errorList reads a non-empty, duplicate-free x-halvo-errors list of catalog
// codes and returns it sorted.
func errorList(n *yaml.Node, errorCodes map[string]bool) ([]string, error) {
	if n == nil {
		return nil, fmt.Errorf("missing x-halvo-errors")
	}
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return nil, fmt.Errorf("x-halvo-errors must be a non-empty list")
	}
	var codes []string
	for _, item := range n.Content {
		code, ok := stringValue(item)
		switch {
		case !ok:
			return nil, fmt.Errorf("x-halvo-errors entries must be strings")
		case !errorCodes[code]:
			return nil, fmt.Errorf("unknown error code %q", code)
		case slices.Contains(codes, code):
			return nil, fmt.Errorf("duplicate error code %q", code)
		}
		codes = append(codes, code)
	}
	slices.Sort(codes)
	return codes, nil
}

func goConstants(values []string, constant func(string) string) string {
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = constant(value)
	}
	return strings.Join(parts, ", ")
}

func scopeConstant(scope string) string { return "Scope" + identifier(scope) }
func permConstant(perm string) string   { return "Perm" + identifier(perm) }

// renderDatapath renders gen/datapath: the scope and permission enums with
// the D25 table and the endpoint → scope table that drives the S-02
// negative test.
func renderDatapath(operations []dataOperation) ([]byte, error) {
	var w sourceWriter
	w.line("// Code generated by go run ./tools/gen from %s; DO NOT EDIT.\n", datapathSources)
	w.line("// Package datapath is the endpoint → scope table of the daemon File API\n// (SPEC-0003 D22, S-02) and the data-path scope and permission enums (D2, D25).\npackage datapath\n")
	w.line(`import apierrors "github.com/halvo/halvo/gen/errors"` + "\n")
	w.line("// Scope is the required scope claim of a data-path token.\ntype Scope string\n\nconst (")
	for _, s := range dataScopes {
		w.line("%s Scope = %q", scopeConstant(s.Scope), s.Scope)
	}
	w.line(")\n\n// Perm is a fine-grained right in a data-path token's perms claim.\ntype Perm string\n\nconst (")
	for _, p := range dataPerms {
		w.line("%s Perm = %q", permConstant(p), p)
	}
	w.line(")\n")
	w.line("// Scopes returns every scope in stable order; any other scope is unknown.\nfunc Scopes() []Scope {\nreturn []Scope{%s}\n}\n", goConstants(scopeNames(), scopeConstant))
	w.line("// AllowedPerms returns a fresh list of the permissions a token of scope may\n// carry (D25), and whether the scope is known.\nfunc AllowedPerms(scope Scope) ([]Perm, bool) {\nswitch scope {")
	for _, s := range dataScopes {
		w.line("case %s:\nreturn []Perm{%s}, true", scopeConstant(s.Scope), goConstants(s.Perms, permConstant))
	}
	w.line("default:\nreturn nil, false\n}\n}\n")
	w.line(`// RouteClass is the HTTP route class of an endpoint (D40).
type RouteClass string

const (
	// RouteREST has a 64 KiB body limit and the server-wide timeouts.
	RouteREST RouteClass = "rest"
	// RouteTransfer has no body limit and rolling per-read and per-write deadlines.
	RouteTransfer RouteClass = "transfer"
)

// ParamPerms are the permissions required when the PermsParam query
// parameter has Value.
type ParamPerms struct {
	Value string
	Perms []Perm
}

// Endpoint is one File API operation.
type Endpoint struct {
	OperationID string
	Method      string
	// Path is relative to the daemon's origin, e.g. /api/servers/{server_id}/fs/entries.
	Path  string
	Scope Scope
	// Perms are all required; empty when PermsParam is set.
	Perms []Perm
	// PermsParam names the query parameter whose value selects ParamPerms.
	PermsParam string
	ParamPerms []ParamPerms
	RouteClass RouteClass
	// CredentialFormField names the form field that carries the data-path
	// token (x-halvo-token-in-body); empty for bearer endpoints.
	CredentialFormField string
	// CredentialCookie names the session cookie of a download-session read
	// (SPEC-0014 D61); empty for every token endpoint.
	CredentialCookie string
	// CredentialQuery names the query parameter of the link token of a link
	// endpoint (SPEC-0016 D27); empty for every other endpoint.
	CredentialQuery string
	// Errors is every code the endpoint can return (x-halvo-errors), sorted.
	Errors []apierrors.Code
}
`)
	endpoint := func(op dataOperation) {
		w.line("{OperationID: %q, Method: %q, Path: %q, Scope: %s,", op.ID, op.Method, op.Path, scopeConstant(op.Scope))
		if op.ByParam == nil {
			w.line("Perms: []Perm{%s},", goConstants(op.Perms, permConstant))
		} else {
			w.line("Perms: []Perm{}, PermsParam: %q, ParamPerms: []ParamPerms{", op.ByParam.Param)
			for _, v := range op.ByParam.Values {
				w.line("{Value: %q, Perms: []Perm{%s}},", v.Value, goConstants(v.Perms, permConstant))
			}
			w.line("},")
		}
		class := "RouteREST"
		if op.RouteClass == "transfer" {
			class = "RouteTransfer"
		}
		session := ""
		if op.CredentialCookie != "" {
			session = " CredentialCookie: " + strconv.Quote(op.CredentialCookie) + ","
		}
		if op.CredentialQuery != "" {
			session = " CredentialQuery: " + strconv.Quote(op.CredentialQuery) + ","
		}
		w.line("RouteClass: %s, CredentialFormField: %q,%s Errors: []apierrors.Code{%s}},", class, op.CredentialFormField, session, goConstants(op.Errors, func(code string) string { return "apierrors." + identifier(code) }))
	}
	w.line("// Endpoints returns a fresh copy of every File API endpoint (the browser\n// data path of a server), sorted by operation ID.\nfunc Endpoints() []Endpoint {\nreturn []Endpoint{")
	for _, op := range operations {
		if op.Scope != transferScope && op.CredentialCookie == "" && op.CredentialQuery == "" {
			endpoint(op)
		}
	}
	w.line("}\n}\n")
	w.line("// PeerEndpoints returns a fresh copy of the node-to-node endpoints (SPEC-0011\n// D4: the transfer stream, scope transfer, outside any server path); they\n// are not part of Endpoints because no browser calls them and the target\n// serves no root for the server yet. Their S-02 negative table is their\n// owner's (TASK-0107).\nfunc PeerEndpoints() []Endpoint {\nreturn []Endpoint{")
	for _, op := range operations {
		if op.Scope == transferScope {
			endpoint(op)
		}
	}
	w.line("}\n}\n")
	w.line("// SessionEndpoints returns a fresh copy of the download-session reads\n// (SPEC-0014 D34, D61; SPEC-0006 D124): authorized by the CredentialCookie, never by a\n// token, so they are not part of Endpoints and its token S-02 table; every\n// refusal is 404 download_session_invalid.\nfunc SessionEndpoints() []Endpoint {\nreturn []Endpoint{")
	for _, op := range operations {
		if op.CredentialCookie != "" {
			endpoint(op)
		}
	}
	w.line("}\n}\n")
	w.line("// LinkEndpoints returns a fresh copy of the link endpoints (SPEC-0016 D27):\n// authorized by a single-use link token in the query parameter CredentialQuery,\n// never by a data-path token, so they are not part of Endpoints and its token\n// S-02 table; every refused token is 401 token_invalid.\nfunc LinkEndpoints() []Endpoint {\nreturn []Endpoint{")
	for _, op := range operations {
		if op.CredentialQuery != "" {
			endpoint(op)
		}
	}
	w.line("}\n}\n")
	w.line(`// Lookup returns the endpoint of an operation ID.
func Lookup(operationID string) (Endpoint, bool) {
	for _, e := range Endpoints() {
		if e.OperationID == operationID {
			return e, true
		}
	}
	return Endpoint{}, false
}`)
	return format.Source(w.Bytes())
}

func scopeNames() []string {
	names := make([]string, len(dataScopes))
	for i, s := range dataScopes {
		names[i] = s.Scope
	}
	return names
}

// loadDaemonContract reads, bounds and validates the daemon File API
// contract with the same YAML subset and Problem rules as the panel's.
func loadDaemonContract(r io.Reader, entries []errorEntry, errorCodes map[string]bool) ([]dataOperation, error) {
	data, err := readBounded(r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", daemonOpenAPI, err)
	}
	document, err := loadOpenAPI(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", daemonOpenAPI, err)
	}
	if err := checkProblemEnums(bytes.NewReader(data), entries); err != nil {
		return nil, fmt.Errorf("%s: %w", daemonOpenAPI, err)
	}
	operations, err := validateDaemonOperations(document, errorCodes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", daemonOpenAPI, err)
	}
	return operations, nil
}
