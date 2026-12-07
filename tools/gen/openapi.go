package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v4"
	"go.yaml.in/yaml/v4/plugin/loaderlimits"
)

// The OpenAPI document nests deeper than the catalogs; 16 levels hold the
// panel contract with room to spare while still bounding the parser (S-07).
const maxOpenAPIDepth = 16

const permissionNone = "none"

var (
	operationIDPattern = regexp.MustCompile(`^[a-z][A-Za-z0-9]{0,63}$`)
	httpMethods        = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}
	safeMethods        = []string{"get", "head", "options"}
	pathItemKeys       = []string{"parameters", "summary", "description"}
	halvoExtensions    = []string{"x-halvo-permission", "x-halvo-permission-by-field", "x-halvo-errors", "x-halvo-access", "x-halvo-dominance", "x-halvo-widgets", "x-halvo-transfer", "x-halvo-node-maintenance"}
	// publicRootPaths are the only paths outside /api/ (SPEC-0010 D11, D17,
	// SPEC-0009 § Access matrix): unauthenticated GET routes of the public
	// access class, served next to the SPA.
	publicRootPaths = []string{"/health", "/health/live", "/branding/logo.png", "/branding/favicon.png"}
)

// operation is one validated OpenAPI operation with its Halvo metadata.
type operation struct {
	ID            string
	Method        string // upper case
	Path          string
	Authenticated bool
	// Bearer is true when the operation also accepts an API key
	// (security [{session: []}, {apiKeyBearer: []}], SPEC-0009 D18).
	Bearer     bool
	Permission string // a catalog key or "none"; empty for by-field operations
	ByField    *permissionByField
	Errors     []string // sorted
	// Access is the x-halvo-access route class (SPEC-0009 § Access matrix);
	// frozen baselines before SPEC-0009 have none, the current contract
	// requires it (checkOperationAccess).
	Access string
	// Dominance is x-halvo-dominance: the handler compares the target user's
	// full effective grants with the actor's (SPEC-0010 D25, D40).
	Dominance bool
	// Widgets is x-halvo-widgets: the per-widget permissions of a dashboard
	// operation, in response property order (SPEC-0010 D31).
	Widgets []operationWidget
	// Transfer is x-halvo-transfer (SPEC-0011 D29): "conflict" when the
	// operation answers 409 server_transferring while the server it changes
	// has a non-terminal transfer, "allowed" otherwise; frozen baselines
	// before SPEC-0011 have none, the current contract requires it
	// (checkTransferAnnotations).
	Transfer string
	// NodeMaintenance is x-halvo-node-maintenance (SPEC-0014 D73): "refused"
	// when the client server mutation answers 409 node_maintenance while
	// the server's node is in maintenance mode, "allowed" otherwise; only
	// client server mutations carry it, the current contract requires it
	// there (checkNodeMaintenance).
	NodeMaintenance string
}

// operationWidget is one optional response property of a dashboard and the
// admin permission that makes it visible: NodeFilter counts it in SQL with
// the permission's node scope (D27); otherwise the permission is needed
// unrestricted (on every node, or node-independent).
type operationWidget struct {
	Property, Permission string
	NodeFilter           bool
}

type permissionByField struct {
	Field   string
	Values  []fieldPermission // in enum order
	Present string            // an additional permission when an optional property is supplied
}

type fieldPermission struct{ Value, Permission string }

func loadOpenAPI(data []byte) (*yaml.Node, error) {
	limits := loaderlimits.New(loaderlimits.DepthValue(maxOpenAPIDepth), loaderlimits.AliasFunc(func(aliases, _ int) error {
		if aliases > 0 {
			return fmt.Errorf("OpenAPI aliases are not allowed")
		}
		return nil
	}))
	var document yaml.Node
	if err := yaml.Load(data, &document, yaml.WithUniqueKeys(), yaml.WithPlugin(limits)); err != nil {
		return nil, fmt.Errorf("decode OpenAPI: %w", err)
	}
	if err := checkOpenAPINode(&document, 0); err != nil {
		return nil, err
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("OpenAPI document must be a single mapping")
	}
	return document.Content[0], nil
}

// checkOpenAPINode enforces the YAML subset the contract may use: no anchors,
// aliases or merge keys, unique string keys, bounded depth, and no control or
// formatting characters that could hide text in generated code.
func checkOpenAPINode(n *yaml.Node, depth int) error {
	if depth > maxOpenAPIDepth {
		return fmt.Errorf("OpenAPI nesting exceeds depth %d", maxOpenAPIDepth)
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return fmt.Errorf("OpenAPI anchors and aliases are not allowed")
	}
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range n.Content {
			if err := checkOpenAPINode(child, depth+1); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			if key.Value == "<<" || key.Tag == "!!merge" {
				return fmt.Errorf("OpenAPI merge keys are not allowed")
			}
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return fmt.Errorf("OpenAPI keys must be string scalars")
			}
			if err := checkOpenAPINode(key, depth+1); err != nil {
				return err
			}
			if seen[key.Value] {
				return fmt.Errorf("duplicate OpenAPI key %q", key.Value)
			}
			seen[key.Value] = true
			if err := checkOpenAPINode(value, depth+1); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		for _, r := range n.Value {
			if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r) {
				return fmt.Errorf("OpenAPI scalar contains a control or formatting character")
			}
		}
	default:
		return fmt.Errorf("invalid OpenAPI node")
	}
	return nil
}

func lookup(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func stringValue(n *yaml.Node) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", false
	}
	return n.Value, true
}

func mappingKeys(n *yaml.Node) []string {
	var keys []string
	for i := 0; i < len(n.Content); i += 2 {
		keys = append(keys, n.Content[i].Value)
	}
	return keys
}

// validateOperations checks every operation against the catalogs and returns
// the operations sorted by operation ID. It is the gate that makes an
// operation without an explicit permission ungeneratable (S-01).
func validateOperations(document *yaml.Node, errorCodes, permissionKeys map[string]bool) ([]operation, error) {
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
	var operations []operation
	seenIDs := map[string]bool{}
	for i := 0; i < len(paths.Content); i += 2 {
		path, item := paths.Content[i].Value, paths.Content[i+1]
		if !strings.HasPrefix(path, "/api/") && !slices.Contains(publicRootPaths, path) {
			return nil, fmt.Errorf("path %q is outside /api/", path)
		}
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("path %q is not a mapping", path)
		}
		pathParameters := false
		for _, key := range mappingKeys(item) {
			if !slices.Contains(httpMethods, key) && !slices.Contains(pathItemKeys, key) {
				return nil, fmt.Errorf("path %q: key %q is not allowed", path, key)
			}
			if key == "parameters" {
				pathParameters = len(lookup(item, key).Content) > 0
			}
		}
		for j := 0; j < len(item.Content); j += 2 {
			method := item.Content[j].Value
			if !slices.Contains(httpMethods, method) {
				continue
			}
			op, err := validateOperation(path, method, item.Content[j+1], pathParameters, components, errorCodes, permissionKeys)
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
	slices.SortFunc(operations, func(a, b operation) int { return strings.Compare(a.ID, b.ID) })
	return operations, nil
}

func validateOperation(path, method string, node *yaml.Node, pathParameters bool, components *yaml.Node, errorCodes, permissionKeys map[string]bool) (operation, error) {
	where := strings.ToUpper(method) + " " + path
	if node.Kind != yaml.MappingNode {
		return operation{}, fmt.Errorf("%s: operation is not a mapping", where)
	}
	if lookup(node, "callbacks") != nil {
		return operation{}, fmt.Errorf("%s: callbacks are not allowed", where)
	}
	id, ok := stringValue(lookup(node, "operationId"))
	if !ok || !operationIDPattern.MatchString(id) {
		return operation{}, fmt.Errorf("%s: missing or invalid operationId", where)
	}
	where = id + " (" + where + ")"
	op := operation{ID: id, Method: strings.ToUpper(method), Path: path}

	for _, key := range mappingKeys(node) {
		if strings.HasPrefix(key, "x-halvo-") && !slices.Contains(halvoExtensions, key) {
			return operation{}, fmt.Errorf("%s: unknown extension %q", where, key)
		}
	}
	authenticated, bearer, err := operationSecurity(node, components)
	if err != nil {
		return operation{}, fmt.Errorf("%s: %w", where, err)
	}
	op.Authenticated, op.Bearer = authenticated, bearer

	single, byField := lookup(node, "x-halvo-permission"), lookup(node, "x-halvo-permission-by-field")
	application := strings.HasPrefix(path, "/api/application/")
	widgets := lookup(node, "x-halvo-widgets")
	switch {
	case single != nil && byField != nil && lookup(byField, "present") == nil:
		return operation{}, fmt.Errorf("%s: x-halvo-permission and x-halvo-permission-by-field are mutually exclusive", where)
	case single != nil:
		permission, ok := stringValue(single)
		if !ok {
			return operation{}, fmt.Errorf("%s: x-halvo-permission must be a string", where)
		}
		// SPEC-0010 D31: a dashboard has no operation permission; each of
		// its widgets declares its own (x-halvo-widgets).
		if err := checkPermission(permission, true, application && widgets == nil, permissionKeys); err != nil {
			return operation{}, fmt.Errorf("%s: %w", where, err)
		}
		op.Permission = permission
		if byField != nil {
			rule, err := validatePresentPermission(byField, node, components, application, permissionKeys)
			if err != nil {
				return operation{}, fmt.Errorf("%s: x-halvo-permission-by-field: %w", where, err)
			}
			if permission == permissionNone {
				return operation{}, fmt.Errorf("%s: presence rule requires a base permission", where)
			}
			op.ByField = rule
		}
	case byField != nil:
		rule, err := validateByField(byField, node, components, application, permissionKeys)
		if err != nil {
			return operation{}, fmt.Errorf("%s: x-halvo-permission-by-field: %w", where, err)
		}
		op.ByField = rule
	default:
		return operation{}, fmt.Errorf("%s: missing x-halvo-permission or x-halvo-permission-by-field", where)
	}

	if !strings.HasPrefix(path, "/api/") && (method != "get" || op.Authenticated || op.Permission != permissionNone) {
		return operation{}, fmt.Errorf("%s: a route outside /api/ is an unauthenticated GET with permission none", where)
	}
	if accessNode := lookup(node, "x-halvo-access"); accessNode != nil {
		class, ok := stringValue(accessNode)
		if !ok || class == "" {
			return operation{}, fmt.Errorf("%s: x-halvo-access must be a route class string", where)
		}
		op.Access = class
	}

	if widgets != nil {
		list, err := validateWidgets(widgets, node, components, method, application, op.Permission, permissionKeys)
		if err != nil {
			return operation{}, fmt.Errorf("%s: x-halvo-widgets: %w", where, err)
		}
		op.Widgets = list
	}
	if dominance := lookup(node, "x-halvo-dominance"); dominance != nil {
		if dominance.Tag != "!!bool" || dominance.Value != "true" {
			return operation{}, fmt.Errorf("%s: x-halvo-dominance must be true", where)
		}
		if slices.Contains(safeMethods, method) || !strings.HasPrefix(path, dominancePathPrefix) {
			return operation{}, fmt.Errorf("%s: x-halvo-dominance marks only mutations of %s… (D25)", where, dominancePathPrefix)
		}
		op.Dominance = true
	}

	if transfer := lookup(node, "x-halvo-transfer"); transfer != nil {
		value, ok := stringValue(transfer)
		if !ok || !slices.Contains(transferAnnotations, value) {
			return operation{}, fmt.Errorf("%s: x-halvo-transfer must be conflict or allowed", where)
		}
		if value == transferConflict && slices.Contains(safeMethods, method) {
			return operation{}, fmt.Errorf("%s: a safe method is never in the transfer conflict state (D29: reads work)", where)
		}
		op.Transfer = value
	}
	if m := lookup(node, "x-halvo-node-maintenance"); m != nil {
		value, ok := stringValue(m)
		if !ok || !slices.Contains(nodeMaintenanceAnnotations, value) {
			return operation{}, fmt.Errorf("%s: x-halvo-node-maintenance must be refused or allowed", where)
		}
		op.NodeMaintenance = value
	}

	errorsNode := lookup(node, "x-halvo-errors")
	if errorsNode == nil {
		return operation{}, fmt.Errorf("%s: missing x-halvo-errors", where)
	}
	if errorsNode.Kind != yaml.SequenceNode || len(errorsNode.Content) == 0 {
		return operation{}, fmt.Errorf("%s: x-halvo-errors must be a non-empty list", where)
	}
	for _, item := range errorsNode.Content {
		code, ok := stringValue(item)
		if !ok {
			return operation{}, fmt.Errorf("%s: x-halvo-errors entries must be strings", where)
		}
		if !errorCodes[code] {
			return operation{}, fmt.Errorf("%s: unknown error code %q", where, code)
		}
		if slices.Contains(op.Errors, code) {
			return operation{}, fmt.Errorf("%s: duplicate error code %q", where, code)
		}
		if code == maintenanceCode {
			return operation{}, fmt.Errorf("%s: %s is implicit outside the public access class and never listed (SPEC-0012 D13)", where, maintenanceCode)
		}
		op.Errors = append(op.Errors, code)
	}
	// SPEC-0012 D13: while the update helper's maintenance marker exists the
	// panel answers 503 maintenance to every route outside the public access
	// class (health and branding), so the code is an implicit shared code of
	// all of them. Catalogs without the code (frozen baselines before
	// SPEC-0012) and operations without an access class are unchanged.
	if errorCodes[maintenanceCode] && op.Access != "" && op.Access != publicAccessClass {
		op.Errors = append(op.Errors, maintenanceCode)
	}
	slices.Sort(op.Errors)

	parameters := lookup(node, "parameters")
	hasParameters := pathParameters || (parameters != nil && len(parameters.Content) > 0)
	hasBody := lookup(node, "requestBody") != nil
	required := []string{"internal", "rate_limited"}
	if op.Authenticated {
		required = append(required, "unauthorized")
	} else if slices.Contains(op.Errors, "unauthorized") {
		return operation{}, fmt.Errorf("%s: unauthenticated operation lists unauthorized", where)
	}
	if hasParameters || hasBody {
		required = append(required, "validation_failed")
	}
	if hasBody {
		required = append(required, "bad_request")
	}
	if !slices.Contains(safeMethods, method) {
		required = append(required, "cross_origin_rejected")
	}
	if op.Dominance {
		required = append(required, "target_not_dominated")
	}
	if op.Widgets != nil {
		required = append(required, "forbidden")
	}
	if op.Transfer == transferConflict {
		required = append(required, "server_transferring")
	}
	for _, code := range required {
		if !slices.Contains(op.Errors, code) {
			return operation{}, fmt.Errorf("%s: x-halvo-errors lacks the shared code %q", where, code)
		}
	}
	return op, nil
}

// maintenanceCode is SPEC-0012 D13's implicit shared code.
const maintenanceCode = "maintenance"

// dominancePathPrefix is the target-user path of SPEC-0010 D25: every
// mutation below it is checked by the dominance rule.
const dominancePathPrefix = "/api/application/users/{user_id}"

// validateWidgets checks x-halvo-widgets (SPEC-0010 D31): a GET on
// /api/application/ with permission none, mapping every optional property of
// its 200 JSON response schema, and nothing else, to an admin permission and
// whether it is counted with that permission's node filter. Required
// properties are shown to every admin.
func validateWidgets(widgets, node, components *yaml.Node, method string, application bool, permission string, keys map[string]bool) ([]operationWidget, error) {
	if method != "get" || !application || permission != permissionNone {
		return nil, fmt.Errorf("only a GET on /api/application/ with x-halvo-permission none has widgets")
	}
	if widgets.Kind != yaml.MappingNode || len(widgets.Content) == 0 || len(widgets.Content) > 64 {
		return nil, fmt.Errorf("must be a mapping of 1 to 32 widgets")
	}
	response := lookup(lookup(lookup(lookup(lookup(node, "responses"), "200"), "content"), "application/json"), "schema")
	schema, err := resolveSchema(response, components)
	if err != nil {
		return nil, fmt.Errorf("200 response: %w", err)
	}
	properties := lookup(schema, "properties")
	required := scalarList(lookup(schema, "required"))
	var optional []string
	for _, name := range keysOf(properties) {
		if !slices.Contains(required, "!!str:"+name) {
			optional = append(optional, name)
		}
	}
	var out []operationWidget
	for i := 0; i < len(widgets.Content); i += 2 {
		name, rule := widgets.Content[i].Value, widgets.Content[i+1]
		if !slices.Contains(optional, name) {
			return nil, fmt.Errorf("widget %s is not an optional property of the response", name)
		}
		if rule.Kind != yaml.MappingNode || len(rule.Content) != 4 {
			return nil, fmt.Errorf("widget %s needs exactly permission and node_filter", name)
		}
		key, ok := stringValue(lookup(rule, "permission"))
		if !ok || !keys[key] || !strings.HasPrefix(key, "admin.") {
			return nil, fmt.Errorf("widget %s needs a catalog admin permission", name)
		}
		filter := lookup(rule, "node_filter")
		if filter == nil || filter.Tag != "!!bool" {
			return nil, fmt.Errorf("widget %s: node_filter must be a boolean", name)
		}
		out = append(out, operationWidget{Property: name, Permission: key, NodeFilter: filter.Value == "true"})
	}
	if len(out) != len(optional) {
		return nil, fmt.Errorf("every optional response property needs a widget permission")
	}
	return out, nil
}

// Presence rules add a permission to the operation's base permission. They
// apply whenever a top-level optional property is supplied, including null;
// request validation still rejects a null value for a non-nullable property.
func validatePresentPermission(rule, node, components *yaml.Node, application bool, keys map[string]bool) (*permissionByField, error) {
	if rule.Kind != yaml.MappingNode || len(rule.Content) != 4 || lookup(rule, "values") != nil {
		return nil, fmt.Errorf("presence rule must have exactly the keys field and present")
	}
	field, ok := stringValue(lookup(rule, "field"))
	if !ok || field == "" {
		return nil, fmt.Errorf("field must be a non-empty string")
	}
	permission, ok := stringValue(lookup(rule, "present"))
	if !ok {
		return nil, fmt.Errorf("present must be a permission string")
	}
	if err := checkPermission(permission, false, application, keys); err != nil {
		return nil, err
	}
	body := lookup(node, "requestBody")
	if body == nil || lookup(body, "required") == nil || lookup(body, "required").Value != "true" {
		return nil, fmt.Errorf("presence rule requires a required request body")
	}
	content := lookup(body, "content")
	if content == nil || content.Kind != yaml.MappingNode || len(content.Content) != 2 || content.Content[0].Value != "application/json" {
		return nil, fmt.Errorf("request body must have exactly one application/json content")
	}
	schema, err := resolveSchema(lookup(content.Content[1], "schema"), components)
	if err != nil {
		return nil, err
	}
	if lookup(schema, "type") == nil || lookup(schema, "type").Value != "object" || lookup(lookup(schema, "properties"), field) == nil {
		return nil, fmt.Errorf("presence field %s must be a request body property", field)
	}
	if required := lookup(schema, "required"); required != nil {
		for _, name := range required.Content {
			if name.Value == field {
				return nil, fmt.Errorf("presence field %s must be optional", field)
			}
		}
	}
	return &permissionByField{Field: field, Present: permission}, nil
}

// operationSecurity accepts exactly three explicit forms: `security: []`
// (unauthenticated), `security: [{session: []}]` (session cookie) and
// `security: [{session: []}, {apiKeyBearer: []}]` (session cookie or an API
// key as HTTP bearer, SPEC-0009 D18). It returns whether a session is
// required and whether a bearer key is accepted.
func operationSecurity(node, components *yaml.Node) (bool, bool, error) {
	security := lookup(node, "security")
	if security == nil {
		return false, false, fmt.Errorf("security must be declared explicitly")
	}
	if security.Kind != yaml.SequenceNode {
		return false, false, fmt.Errorf("security must be a list")
	}
	if len(security.Content) == 0 {
		return false, false, nil
	}
	if len(security.Content) > 2 {
		return false, false, fmt.Errorf("security must be [], [{session: []}] or [{session: []}, {apiKeyBearer: []}]")
	}
	for i, want := range []string{"session", "apiKeyBearer"}[:len(security.Content)] {
		requirement := security.Content[i]
		scopes := lookup(requirement, want)
		if requirement.Kind != yaml.MappingNode || len(requirement.Content) != 2 || scopes == nil || scopes.Kind != yaml.SequenceNode || len(scopes.Content) != 0 {
			return false, false, fmt.Errorf("security must be [], [{session: []}] or [{session: []}, {apiKeyBearer: []}]")
		}
	}
	schemes := lookup(components, "securitySchemes")
	session := lookup(schemes, "session")
	kind, _ := stringValue(lookup(session, "type"))
	in, _ := stringValue(lookup(session, "in"))
	name, _ := stringValue(lookup(session, "name"))
	if kind != "apiKey" || in != "cookie" || name != "__Host-halvo_session" {
		return false, false, fmt.Errorf("security scheme session must be the __Host-halvo_session cookie")
	}
	if len(security.Content) == 1 {
		return true, false, nil
	}
	bearer := lookup(schemes, "apiKeyBearer")
	kind, _ = stringValue(lookup(bearer, "type"))
	scheme, _ := stringValue(lookup(bearer, "scheme"))
	if kind != "http" || scheme != "bearer" {
		return false, false, fmt.Errorf("security scheme apiKeyBearer must be HTTP bearer")
	}
	return true, true, nil
}

func checkPermission(permission string, allowNone, application bool, permissionKeys map[string]bool) error {
	if permission == permissionNone {
		if !allowNone {
			return fmt.Errorf("none is not a permission here")
		}
		if application {
			return fmt.Errorf("/api/application/ operations require an admin permission, not none")
		}
		return nil
	}
	if !permissionKeys[permission] {
		return fmt.Errorf("unknown permission %q", permission)
	}
	if application && !strings.HasPrefix(permission, "admin.") {
		return fmt.Errorf("/api/application/ operations require an admin permission, not %q", permission)
	}
	return nil
}

func validateByField(rule, node, components *yaml.Node, application bool, permissionKeys map[string]bool) (*permissionByField, error) {
	if rule.Kind != yaml.MappingNode || len(rule.Content) != 4 {
		return nil, fmt.Errorf("must have exactly the keys field and values")
	}
	field, ok := stringValue(lookup(rule, "field"))
	if !ok || field == "" {
		return nil, fmt.Errorf("field must be a non-empty string")
	}
	values := lookup(rule, "values")
	if values == nil || values.Kind != yaml.MappingNode || len(values.Content) == 0 {
		return nil, fmt.Errorf("values must be a non-empty mapping")
	}
	enum, err := byFieldEnum(field, node, components)
	if err != nil {
		return nil, err
	}
	mapped := map[string]string{}
	for i := 0; i < len(values.Content); i += 2 {
		value := values.Content[i].Value
		if _, twice := mapped[value]; twice {
			return nil, fmt.Errorf("value %q is mapped twice", value)
		}
		if !slices.Contains(enum, value) {
			return nil, fmt.Errorf("value %q is not in the enum of %s", value, field)
		}
		permission, ok := stringValue(values.Content[i+1])
		if !ok {
			return nil, fmt.Errorf("value %q must map to a permission string", value)
		}
		if err := checkPermission(permission, false, application, permissionKeys); err != nil {
			return nil, fmt.Errorf("value %q: %w", value, err)
		}
		mapped[value] = permission
	}
	result := &permissionByField{Field: field}
	for _, value := range enum {
		permission, ok := mapped[value]
		if !ok {
			return nil, fmt.Errorf("enum value %q of %s is not mapped", value, field)
		}
		result.Values = append(result.Values, fieldPermission{value, permission})
	}
	return result, nil
}

// byFieldEnum returns the enum of a required, top-level string property of
// the operation's only (JSON) request body.
func byFieldEnum(field string, node, components *yaml.Node) ([]string, error) {
	body := lookup(node, "requestBody")
	if body == nil {
		return nil, fmt.Errorf("operation has no request body")
	}
	if required := lookup(body, "required"); required == nil || required.Tag != "!!bool" || required.Value != "true" {
		return nil, fmt.Errorf("request body must be required")
	}
	content := lookup(body, "content")
	if content == nil || content.Kind != yaml.MappingNode || len(content.Content) != 2 || content.Content[0].Value != "application/json" {
		return nil, fmt.Errorf("request body must have exactly one application/json content")
	}
	schema, err := resolveSchema(lookup(content.Content[1], "schema"), components)
	if err != nil {
		return nil, err
	}
	if kind, _ := stringValue(lookup(schema, "type")); kind != "object" {
		return nil, fmt.Errorf("request body schema must be an object")
	}
	required := lookup(schema, "required")
	isRequired := false
	if required != nil && required.Kind == yaml.SequenceNode {
		for _, item := range required.Content {
			if name, ok := stringValue(item); ok && name == field {
				isRequired = true
			}
		}
	}
	if !isRequired {
		return nil, fmt.Errorf("field %s is not a required property of the request body", field)
	}
	property, err := resolveSchema(lookup(lookup(schema, "properties"), field), components)
	if err != nil {
		return nil, fmt.Errorf("field %s: %w", field, err)
	}
	if kind, ok := stringValue(lookup(property, "type")); !ok || kind != "string" {
		return nil, fmt.Errorf("field %s must be of type string", field)
	}
	enumNode := lookup(property, "enum")
	if enumNode == nil || enumNode.Kind != yaml.SequenceNode || len(enumNode.Content) == 0 {
		return nil, fmt.Errorf("field %s must have an enum", field)
	}
	var enum []string
	for _, item := range enumNode.Content {
		value, ok := stringValue(item)
		if !ok || slices.Contains(enum, value) {
			return nil, fmt.Errorf("field %s enum values must be unique strings", field)
		}
		enum = append(enum, value)
	}
	return enum, nil
}

// resolveSchema follows at most one local component reference.
func resolveSchema(schema, components *yaml.Node) (*yaml.Node, error) {
	if schema == nil || schema.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("schema is missing")
	}
	ref := lookup(schema, "$ref")
	if ref == nil {
		return schema, nil
	}
	target, ok := stringValue(ref)
	name, found := strings.CutPrefix(target, "#/components/schemas/")
	if !ok || !found {
		return nil, fmt.Errorf("unsupported schema reference %q", target)
	}
	resolved := lookup(lookup(components, "schemas"), name)
	if resolved == nil || resolved.Kind != yaml.MappingNode || lookup(resolved, "$ref") != nil {
		return nil, fmt.Errorf("schema reference %q does not resolve to a schema", target)
	}
	return resolved, nil
}
