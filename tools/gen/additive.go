package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// The M1 contract baseline (TASK-0007's final files), copied into
// tools/gen/breaking/ next to the node_link.proto that buf breaking checks
// against. SPEC-0002 D30 makes every later change additive (AC-45).
const (
	baselineOpenAPI     = "tools/gen/breaking/openapi/panel.yaml"
	baselineErrors      = "tools/gen/breaking/errors.yaml"
	baselinePermissions = "tools/gen/breaking/permissions.yaml"
)

// SPEC-0002's frozen contract (TASK-0016's final files), copied into
// tools/gen/breaking-spec0002/ next to its node_link.proto for buf breaking.
// SPEC-0003 extends it additively (D36).
const (
	spec0002Baseline        = "tools/gen/breaking-spec0002"
	spec0002OpenAPIFile     = spec0002Baseline + "/openapi/panel.yaml"
	spec0002ErrorsFile      = spec0002Baseline + "/errors.yaml"
	spec0002PermissionsFile = spec0002Baseline + "/permissions.yaml"
)

// SPEC-0004's frozen contract (TASK-0030, as merged into integration/m1 at
// 5483756), copied into tools/gen/breaking-spec0004/ next to its
// node_link.proto for buf breaking. SPEC-0005 extends it additively.
const (
	spec0004Baseline        = "tools/gen/breaking-spec0004"
	spec0004OpenAPIFile     = spec0004Baseline + "/openapi/panel.yaml"
	spec0004ErrorsFile      = spec0004Baseline + "/errors.yaml"
	spec0004PermissionsFile = spec0004Baseline + "/permissions.yaml"
)

// SPEC-0005 staging contract at integration/spec0005, before TASK-0052.
const (
	spec0005Baseline        = "tools/gen/breaking-spec0005"
	spec0005OpenAPIFile     = spec0005Baseline + "/openapi/panel.yaml"
	spec0005ErrorsFile      = spec0005Baseline + "/errors.yaml"
	spec0005PermissionsFile = spec0005Baseline + "/permissions.yaml"
)

// SPEC-0006 staging contract, including the TASK-0172 D112 amendment.
const (
	spec0006Baseline        = "tools/gen/breaking-spec0006"
	spec0006OpenAPIFile     = spec0006Baseline + "/openapi/panel.yaml"
	spec0006ErrorsFile      = spec0006Baseline + "/errors.yaml"
	spec0006PermissionsFile = spec0006Baseline + "/permissions.yaml"
)

// SPEC-0007 frozen staging contract, including TASK-0174 and SPEC-0006 D112.
const (
	spec0007Baseline        = "tools/gen/breaking-spec0007"
	spec0007OpenAPIFile     = spec0007Baseline + "/openapi/panel.yaml"
	spec0007ErrorsFile      = spec0007Baseline + "/errors.yaml"
	spec0007PermissionsFile = spec0007Baseline + "/permissions.yaml"
)

// SPEC-0008 frozen staging contract (integration/m5 at 70af169: SPEC-0006 to
// SPEC-0008 merged plus the M5 readiness edits), which SPEC-0009 extends
// additively (TASK-0080). Its activity and settings catalogs are copied too,
// so the catalog additivity tests compare against the same tree.
const (
	spec0008Baseline        = "tools/gen/breaking-spec0008"
	spec0008OpenAPIFile     = spec0008Baseline + "/openapi/panel.yaml"
	spec0008ErrorsFile      = spec0008Baseline + "/errors.yaml"
	spec0008PermissionsFile = spec0008Baseline + "/permissions.yaml"
)

// SPEC-0009 frozen contract (TASK-0080, integration/m5 at cdab690, NodeLink
// v1.8), which SPEC-0010 extends additively (TASK-0090, D46). Its access
// matrix, activity and settings catalogs are copied too.
const (
	spec0009Baseline        = "tools/gen/breaking-spec0009"
	spec0009OpenAPIFile     = spec0009Baseline + "/openapi/panel.yaml"
	spec0009ErrorsFile      = spec0009Baseline + "/errors.yaml"
	spec0009PermissionsFile = spec0009Baseline + "/permissions.yaml"
)

// SPEC-0010 frozen contract (TASK-0090 at dce7622, merged into integration/m5
// as 5333be8; NodeLink v1.8), which SPEC-0011 extends additively with NodeLink
// v1.9 (TASK-0103, D39). Its access matrix, activity and settings catalogs
// are copied too.
const (
	spec0010Baseline        = "tools/gen/breaking-spec0010"
	spec0010OpenAPIFile     = spec0010Baseline + "/openapi/panel.yaml"
	spec0010ErrorsFile      = spec0010Baseline + "/errors.yaml"
	spec0010PermissionsFile = spec0010Baseline + "/permissions.yaml"
)

// SPEC-0011 frozen contract (TASK-0103 at 32f07e0, approved; NodeLink v1.9),
// which SPEC-0012 amends additively without a new contract version
// (TASK-0111, SPEC-0011 D39, SPEC-0012 D41). Its access matrix, activity and
// settings catalogs are copied too.
const (
	spec0011Baseline        = "tools/gen/breaking-spec0011"
	spec0011OpenAPIFile     = spec0011Baseline + "/openapi/panel.yaml"
	spec0011ErrorsFile      = spec0011Baseline + "/errors.yaml"
	spec0011PermissionsFile = spec0011Baseline + "/permissions.yaml"
)

// SPEC-0012 frozen contract (TASK-0111 at its freeze merge 3abae31, approved;
// NodeLink v1.9 with the SPEC-0012 amendment), which SPEC-0013 amends
// additively without a new contract version (TASK-0120, SPEC-0011 D39,
// SPEC-0013 D28). It also pins TASK-0179's getAccountAdminGrants, which
// reached integration/m5 after the SPEC-0011 baseline. Its access matrix,
// activity and settings catalogs are copied too.
const (
	spec0012Baseline        = "tools/gen/breaking-spec0012"
	spec0012OpenAPIFile     = spec0012Baseline + "/openapi/panel.yaml"
	spec0012ErrorsFile      = spec0012Baseline + "/errors.yaml"
	spec0012PermissionsFile = spec0012Baseline + "/permissions.yaml"
)

// SPEC-0013 frozen contract (TASK-0120 at its freeze merge 51bd0e9,
// approved; NodeLink v1.9 with the SPEC-0012 and SPEC-0013 amendments), which
// SPEC-0014's NodeLink v1.10 extends additively (TASK-0128, SPEC-0014 D55).
// Its access matrix, activity and settings catalogs are copied too.
const (
	spec0013Baseline        = "tools/gen/breaking-spec0013"
	spec0013OpenAPIFile     = spec0013Baseline + "/openapi/panel.yaml"
	spec0013ErrorsFile      = spec0013Baseline + "/errors.yaml"
	spec0013PermissionsFile = spec0013Baseline + "/permissions.yaml"
)

type baselineInputs struct {
	openAPI, errors, permissions io.Reader
}

type contractState struct {
	document    *yaml.Node
	operations  []operation
	errors      []errorEntry
	permissions []permissionEntry
}

func loadBaseline(in baselineInputs) (*contractState, error) {
	entries, err := parseErrors(in.errors)
	if err != nil {
		return nil, fmt.Errorf("baseline errors: %w", err)
	}
	permissionEntries, err := parsePermissions(in.permissions)
	if err != nil {
		return nil, fmt.Errorf("baseline permissions: %w", err)
	}
	data, err := readAtMost(in.openAPI, maxOpenAPIBytes)
	if err != nil {
		return nil, fmt.Errorf("baseline OpenAPI: %w", err)
	}
	document, err := loadOpenAPI(data)
	if err != nil {
		return nil, fmt.Errorf("baseline OpenAPI: %w", err)
	}
	operations, err := validateOperations(document,
		keySet(entries, func(e errorEntry) string { return e.Code }),
		keySet(permissionEntries, func(p permissionEntry) string { return p.Key }))
	if err != nil {
		return nil, fmt.Errorf("baseline OpenAPI: %w", err)
	}
	return &contractState{document: document, operations: operations, errors: entries, permissions: permissionEntries}, nil
}

// checkAdditive fails when the current contract removes or renames anything of
// the baseline: a path, an operation, a parameter, a component, a property, a
// required entry, an enum value, an error code (from the catalog or an
// operation's x-halvo-errors) or a permission; when an existing operation's
// permission changes; or when a property, parameter or request body becomes
// required.
func checkAdditive(base, current *contractState) error {
	var problems []error
	add := func(problem string) {
		if !settingRemovals[problem] {
			problems = append(problems, errors.New(problem))
		}
	}

	errorsNow := map[string]errorEntry{}
	for _, e := range current.errors {
		errorsNow[e.Code] = e
	}
	for _, e := range base.errors {
		if now, ok := errorsNow[e.Code]; !ok {
			add(fmt.Sprintf("error code %s was removed", e.Code))
		} else if now != e {
			add(fmt.Sprintf("error code %s changed", e.Code))
		}
	}
	permissionsNow := map[string]permissionEntry{}
	for _, p := range current.permissions {
		permissionsNow[p.Key] = p
	}
	for _, p := range base.permissions {
		if now, ok := permissionsNow[p.Key]; !ok {
			add(fmt.Sprintf("permission %s was removed", p.Key))
		} else if !permissionExtends(p, now) {
			add(fmt.Sprintf("permission %s changed", p.Key))
		}
	}

	operationsNow := map[string]operation{}
	for _, op := range current.operations {
		operationsNow[op.Method+" "+op.Path] = op
	}
	for _, op := range base.operations {
		now, ok := operationsNow[op.Method+" "+op.Path]
		switch {
		case !ok:
			add(fmt.Sprintf("operation %s (%s %s) was removed", op.ID, op.Method, op.Path))
			continue
		case now.ID != op.ID:
			add(fmt.Sprintf("operation %s (%s %s) was renamed to %s", op.ID, op.Method, op.Path, now.ID))
		case now.Authenticated != op.Authenticated || !permissionReannotated(op, now, permissionsNow) || !operationPermissionsExtend(base, op, now):
			add(fmt.Sprintf("operation %s changed its security or permission", op.ID))
		}
		for _, code := range op.Errors {
			if !slices.Contains(now.Errors, code) {
				add(fmt.Sprintf("operation %s no longer lists the error code %s", op.ID, code))
			}
		}
	}

	baseComponents, nowComponents := lookup(base.document, "components"), lookup(current.document, "components")
	comparison := schemaComparison{baseComponents, nowComponents, nestedUnionSchemas(current.document)}
	basePaths, nowPaths := lookup(base.document, "paths"), lookup(current.document, "paths")
	for _, path := range keysOf(basePaths) {
		item, nowItem := lookup(basePaths, path), lookup(nowPaths, path)
		if nowItem == nil {
			add(fmt.Sprintf("path %s was removed", path))
			continue
		}
		for _, method := range keysOf(item) {
			if !slices.Contains(httpMethods, method) {
				continue
			}
			if nowOperation := lookup(nowItem, method); nowOperation != nil {
				compareOperation(operationContext{item, lookup(item, method), lookup(base.document, "components")},
					operationContext{nowItem, nowOperation, nowComponents}, comparison, strings.ToUpper(method)+" "+path, add)
			}
		}
	}

	baseRequestOnly, nowRequestOnly := requestOnlySchemas(base.document), requestOnlySchemas(current.document)
	for _, section := range keysOf(baseComponents) {
		baseSection, nowSection := lookup(baseComponents, section), lookup(nowComponents, section)
		for _, name := range keysOf(baseSection) {
			nowEntry := lookup(nowSection, name)
			if nowEntry == nil {
				add(fmt.Sprintf("components.%s.%s was removed", section, name))
				continue
			}
			where := "components." + section + "." + name
			switch section {
			case "schemas":
				report := add
				if field, ok := requiredRelaxations[name]; ok && baseRequestOnly[name] && nowRequestOnly[name] {
					// Exactly the sanctioned pair may stop being required; every
					// other change of the schema is still checked.
					relaxed := where + ": required entry " + field + " was removed"
					report = func(problem string) {
						if problem != relaxed {
							add(problem)
						}
					}
				}
				compareSchema(lookup(baseSection, name), nowEntry, comparison, where, report)
			case "parameters":
				compareParameter(lookup(baseSection, name), nowEntry, comparison, where, add)
			case "responses":
				compareResponse(lookup(baseSection, name), nowEntry, comparison, where, add)
			case "requestBodies":
				compareContent(lookup(baseSection, name), nowEntry, comparison, where, add)
			case "headers":
				compareParameter(lookup(baseSection, name), nowEntry, comparison, where, add)
			}
		}
	}
	return errors.Join(problems...)
}

// keysOf returns the keys of a mapping; anything else has none.
func keysOf(n *yaml.Node) []string {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	return mappingKeys(n)
}

func required(n *yaml.Node) bool {
	r := lookup(n, "required")
	return r != nil && r.Tag == "!!bool" && r.Value == "true"
}

func parameterKey(n *yaml.Node) string {
	if ref, ok := stringValue(lookup(n, "$ref")); ok {
		return ref
	}
	name, _ := stringValue(lookup(n, "name"))
	in, _ := stringValue(lookup(n, "in"))
	return in + ":" + name
}

// operationContext is an operation with its path item and the document's
// components, which resolve parameter references.
type operationContext struct {
	item, operation, components *yaml.Node
}

// resolveParameter follows a #/components/parameters/ reference; anything
// else is returned as it is.
func resolveParameter(n, components *yaml.Node) *yaml.Node {
	ref, ok := stringValue(lookup(n, "$ref"))
	if !ok {
		return n
	}
	name, found := strings.CutPrefix(ref, "#/components/parameters/")
	if resolved := lookup(lookup(components, "parameters"), name); found && resolved != nil {
		return resolved
	}
	return n
}

// effectiveParameters returns the path item's and the operation's
// parameters by in:name (the operation's win, as in OpenAPI), each with its
// declaration (possibly a reference) and its resolved form.
func effectiveParameters(c operationContext) map[string][2]*yaml.Node {
	parameters := map[string][2]*yaml.Node{}
	for _, owner := range []*yaml.Node{c.item, c.operation} {
		if list := lookup(owner, "parameters"); list != nil {
			for _, declared := range list.Content {
				resolved := resolveParameter(declared, c.components)
				parameters[parameterKey(resolved)] = [2]*yaml.Node{declared, resolved}
			}
		}
	}
	return parameters
}

// compareOperation compares the inputs and outputs of an existing operation:
// parameters (removed, renamed, changed, or new and required), the request
// body and every response with their media types and schemas. Schemas are
// compared with compareSchema, which also rejects a changed $ref, so a
// referenced component cannot be swapped for another one.
func compareOperation(base, now operationContext, comparison schemaComparison, where string, add func(string)) {
	baseParameters, nowParameters := effectiveParameters(base), effectiveParameters(now)
	for _, key := range slices.Sorted(maps.Keys(baseParameters)) {
		baseParameter := baseParameters[key]
		nowParameter, ok := nowParameters[key]
		if !ok {
			add(fmt.Sprintf("%s: parameter %s was removed", where, parameterLabel(baseParameter)))
			continue
		}
		if ref, isRef := stringValue(lookup(baseParameter[0], "$ref")); isRef {
			if nowRef, _ := stringValue(lookup(nowParameter[0], "$ref")); nowRef != ref {
				add(fmt.Sprintf("%s: parameter %s no longer refers to %s", where, key, ref))
			}
		}
		compareParameter(baseParameter[1], nowParameter[1], comparison, where+" parameter "+parameterLabel(baseParameter), add)
	}
	for _, key := range slices.Sorted(maps.Keys(nowParameters)) {
		if _, existed := baseParameters[key]; !existed && required(nowParameters[key][1]) {
			add(fmt.Sprintf("%s: a required parameter %s was added", where, key))
		}
	}

	baseBody, nowBody := lookup(base.operation, "requestBody"), lookup(now.operation, "requestBody")
	switch {
	case baseBody == nil && nowBody != nil && required(nowBody):
		add(fmt.Sprintf("%s: a required request body was added", where))
	case baseBody != nil && nowBody == nil:
		add(fmt.Sprintf("%s: the request body was removed", where))
	case baseBody != nil:
		if !required(baseBody) && required(nowBody) {
			add(fmt.Sprintf("%s: the request body became required", where))
		}
		compareContent(baseBody, nowBody, comparison, where+" request body", add)
	}
	baseResponses, nowResponses := lookup(base.operation, "responses"), lookup(now.operation, "responses")
	for _, status := range keysOf(baseResponses) {
		nowResponse := lookup(nowResponses, status)
		if nowResponse == nil {
			add(fmt.Sprintf("%s: response %s was removed", where, status))
			continue
		}
		compareResponse(lookup(baseResponses, status), nowResponse, comparison, where+" response "+status, add)
	}
}

// parameterLabel names a parameter by its reference, or by in:name.
func parameterLabel(parameter [2]*yaml.Node) string {
	return parameterKey(parameter[0])
}

// compareResponse compares one response: a reference must stay the same
// reference; otherwise its headers and content are compared.
func compareResponse(base, now *yaml.Node, comparison schemaComparison, where string, add func(string)) {
	if ref, ok := stringValue(lookup(base, "$ref")); ok {
		if nowRef, _ := stringValue(lookup(now, "$ref")); nowRef != ref {
			add(fmt.Sprintf("%s: reference %s was changed", where, ref))
		}
		return
	}
	baseHeaders, nowHeaders := lookup(base, "headers"), lookup(now, "headers")
	for _, name := range keysOf(baseHeaders) {
		nowHeader := lookup(nowHeaders, name)
		if nowHeader == nil {
			add(fmt.Sprintf("%s: header %s was removed", where, name))
			continue
		}
		baseHeader := lookup(baseHeaders, name)
		if ref, ok := stringValue(lookup(baseHeader, "$ref")); ok {
			if nowRef, _ := stringValue(lookup(nowHeader, "$ref")); nowRef != ref {
				add(fmt.Sprintf("%s: header %s reference %s was changed", where, name, ref))
			}
			continue
		}
		compareSchema(lookup(baseHeader, "schema"), lookup(nowHeader, "schema"), comparison, where+" header "+name, add)
	}
	compareContent(base, now, comparison, where, add)
}

// compareContent compares the media types of a request body or response:
// none may be removed, a body without content may not gain one, and each
// schema is compared with compareSchema.
func compareContent(base, now *yaml.Node, comparison schemaComparison, where string, add func(string)) {
	if ref, ok := stringValue(lookup(base, "$ref")); ok {
		if nowRef, _ := stringValue(lookup(now, "$ref")); nowRef != ref {
			add(fmt.Sprintf("%s: reference %s was changed", where, ref))
		}
		return
	}
	baseContent, nowContent := lookup(base, "content"), lookup(now, "content")
	if baseContent == nil && nowContent != nil {
		add(fmt.Sprintf("%s: content was added to a response or body without content", where))
	}
	for _, mediaType := range keysOf(baseContent) {
		nowMedia := lookup(nowContent, mediaType)
		if nowMedia == nil {
			add(fmt.Sprintf("%s: media type %s was removed", where, mediaType))
			continue
		}
		baseSchema := lookup(lookup(baseContent, mediaType), "schema")
		if baseSchema == nil {
			continue
		}
		compareSchema(baseSchema, lookup(nowMedia, "schema"), comparison, where+" "+mediaType+" schema", add)
	}
}

func compareParameter(base, now *yaml.Node, comparison schemaComparison, where string, add func(string)) {
	if parameterKey(base) != parameterKey(now) {
		add(fmt.Sprintf("%s was renamed", where))
	}
	if !required(base) && required(now) {
		add(fmt.Sprintf("%s became required", where))
	}
	if baseSchema := lookup(base, "schema"); baseSchema != nil {
		if nowSchema := lookup(now, "schema"); nowSchema != nil {
			compareSchema(baseSchema, nowSchema, comparison, where+".schema", add)
		} else {
			add(fmt.Sprintf("%s lost its schema", where))
		}
	}
}

func scalarList(n *yaml.Node) []string {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.ScalarNode {
		return []string{n.Tag + ":" + n.Value}
	}
	values := make([]string, 0, len(n.Content))
	for _, item := range n.Content {
		values = append(values, item.Tag+":"+item.Value)
	}
	return values
}

type schemaComparison struct {
	base, current *yaml.Node
	nested        map[*yaml.Node]bool
}

// nestedUnionSchemas marks schemas reachable through oneOf, anyOf, not, if
// or contains. The restriction persists across properties, lists and refs.
// An append in such a schema could narrow the enclosing schema.
func nestedUnionSchemas(document *yaml.Node) map[*yaml.Node]bool {
	schemas := lookup(lookup(document, "components"), "schemas")
	nested := map[*yaml.Node]bool{}
	var walk func(*yaml.Node, bool)
	walk = func(node *yaml.Node, inBranch bool) {
		if node == nil {
			return
		}
		if inBranch {
			if nested[node] {
				return
			}
			nested[node] = true
			if ref, ok := stringValue(lookup(node, "$ref")); ok {
				if name, ok := strings.CutPrefix(ref, componentPrefix); ok {
					walk(lookup(schemas, name), true)
				}
			}
		}
		if node.Kind == yaml.MappingNode {
			for i := 0; i < len(node.Content); i += 2 {
				key := node.Content[i].Value
				walk(node.Content[i+1], inBranch || key == "oneOf" || key == "anyOf" || key == "not" || key == "if" || key == "contains")
			}
		} else {
			for _, child := range node.Content {
				walk(child, inBranch)
			}
		}
	}
	walk(document, false)
	return nested
}

// compareSchema walks a baseline schema and the current one together.
func compareSchema(base, now *yaml.Node, comparison schemaComparison, where string, add func(string)) {
	if base == nil || base.Kind != yaml.MappingNode {
		return
	}
	if now == nil || now.Kind != yaml.MappingNode {
		add(fmt.Sprintf("%s was removed", where))
		return
	}
	if ref, ok := stringValue(lookup(base, "$ref")); ok {
		if nowRef, _ := stringValue(lookup(now, "$ref")); nowRef != ref {
			add(fmt.Sprintf("%s: reference %s was changed", where, ref))
		}
	}
	if baseType := scalarList(lookup(base, "type")); baseType != nil && !slices.Equal(baseType, scalarList(lookup(now, "type"))) {
		add(fmt.Sprintf("%s: type was changed", where))
	}
	nowEnum := scalarList(lookup(now, "enum"))
	for _, value := range scalarList(lookup(base, "enum")) {
		if !slices.Contains(nowEnum, value) {
			add(fmt.Sprintf("%s: enum value %s was removed", where, strings.SplitN(value, ":", 2)[1]))
		}
	}
	baseRequired, nowRequired := scalarList(lookup(base, "required")), scalarList(lookup(now, "required"))
	for _, name := range baseRequired {
		if !slices.Contains(nowRequired, name) {
			add(fmt.Sprintf("%s: required entry %s was removed", where, strings.SplitN(name, ":", 2)[1]))
		}
	}
	for _, name := range nowRequired {
		if !slices.Contains(baseRequired, name) {
			add(fmt.Sprintf("%s: property %s became required", where, strings.SplitN(name, ":", 2)[1]))
		}
	}
	baseProperties, nowProperties := lookup(base, "properties"), lookup(now, "properties")
	for _, name := range keysOf(baseProperties) {
		compareSchema(lookup(baseProperties, name), lookup(nowProperties, name), comparison, where+".properties."+name, add)
	}
	if items := lookup(base, "items"); items != nil {
		compareSchema(items, lookup(now, "items"), comparison, where+".items", add)
	}
	for _, keyword := range []string{"oneOf", "anyOf", "allOf"} {
		baseList, nowList := lookup(base, keyword), lookup(now, keyword)
		if baseList == nil {
			continue
		}
		if nowList == nil || len(nowList.Content) < len(baseList.Content) ||
			(keyword == "allOf" && len(nowList.Content) != len(baseList.Content)) {
			add(fmt.Sprintf("%s: %s was changed", where, keyword))
			continue
		}
		for i := range baseList.Content {
			compareSchema(baseList.Content[i], nowList.Content[i], comparison, fmt.Sprintf("%s.%s[%d]", where, keyword, i), add)
		}
		if len(nowList.Content) > len(baseList.Content) && comparison.nested[now] {
			add(fmt.Sprintf("%s: %s cannot gain branches inside oneOf, anyOf, not, if or contains", where, keyword))
			continue
		}
		for i := len(baseList.Content); i < len(nowList.Content); i++ {
			for j, previous := range nowList.Content[:i] {
				candidate := nowList.Content[i]
				disjoint := disjointObjectBranches(now, candidate, previous, comparison.current, comparison.current, 0)
				if j < len(baseList.Content) {
					disjoint = disjoint && disjointObjectBranches(now, candidate, baseList.Content[j], comparison.current, comparison.base, 0)
				}
				if !disjoint {
					add(fmt.Sprintf("%s: %s[%d] is not provably disjoint from branch %d", where, keyword, i, j))
				}
			}
		}
	}
}

// disjointObjectBranches proves that a required key of candidate is
// forbidden by previous. It can also prove this inside a required object
// property, which covers tagged envelopes that share a payload field.
// Unresolved references, recursive graphs and open objects without a
// disjoint nested property cannot provide a proof.
func disjointObjectBranches(parent, candidate, previous, candidateComponents, previousComponents *yaml.Node, depth int) bool {
	if depth >= 32 {
		return false
	}
	candidate, candidateErr := resolveSchema(candidate, candidateComponents)
	previous, previousErr := resolveSchema(previous, previousComponents)
	if candidateErr != nil || previousErr != nil || (!objectSchema(candidate) && !objectSchema(parent)) {
		return false
	}
	closed := lookup(previous, "additionalProperties")
	closedToUnknown := closed != nil && closed.Tag == "!!bool" && closed.Value == "false" &&
		lookup(previous, "patternProperties") == nil
	candidateProperties, previousProperties := lookup(candidate, "properties"), lookup(previous, "properties")
	for _, schema := range []*yaml.Node{candidate, parent} {
		requiredKeys := lookup(schema, "required")
		if requiredKeys == nil || requiredKeys.Kind != yaml.SequenceNode {
			continue
		}
		for _, key := range requiredKeys.Content {
			if key.Tag != "!!str" {
				continue
			}
			previousProperty := lookup(previousProperties, key.Value)
			if previousProperty == nil && closedToUnknown {
				return true
			}
			candidateProperty := lookup(candidateProperties, key.Value)
			if candidateProperty != nil && previousProperty != nil &&
				disjointObjectBranches(nil, candidateProperty, previousProperty, candidateComponents, previousComponents, depth+1) {
				return true
			}
		}
	}
	return false
}

func objectSchema(schema *yaml.Node) bool {
	typ, ok := stringValue(lookup(schema, "type"))
	return ok && typ == "object"
}

// An additional presence permission is additive only for a newly added,
// optional property: no formerly valid request acquires a new requirement.
func operationPermissionsExtend(base *contractState, old, now operation) bool {
	if old.ByField == nil && now.ByField != nil && now.ByField.Present != "" {
		node := lookup(lookup(lookup(base.document, "paths"), old.Path), strings.ToLower(old.Method))
		content := lookup(lookup(node, "requestBody"), "content")
		schema, err := resolveSchema(lookup(lookup(content, "application/json"), "schema"), lookup(base.document, "components"))
		return err == nil && lookup(lookup(schema, "properties"), now.ByField.Field) == nil
	}
	return byFieldExtends(old.ByField, now.ByField)
}

// Enum rules may gain values; existing values and permissions stay unchanged.
func byFieldExtends(base, now *permissionByField) bool {
	if base == nil || now == nil {
		return base == nil && now == nil
	}
	if base.Field != now.Field || base.Present != now.Present {
		return false
	}
	permission := map[string]string{}
	for _, v := range now.Values {
		permission[v.Value] = v.Permission
	}
	for _, v := range base.Values {
		if p, ok := permission[v.Value]; !ok || p != v.Permission {
			return false
		}
	}
	return true
}

// permissionExtends reports whether a baseline permission entry is unchanged
// except for the SPEC-0010 fields (D3, D30, D4): an entry of a catalog that
// predates them (no implies, not node-scoped) may gain both; once set, they
// stay exactly as they are.
//
// The German description may change its words, but not go away (TASK-0608): it
// is text for a reader, like a string of the web catalog. The English one
// stays fixed like every other field.
func permissionExtends(base, now permissionEntry) bool {
	if strings.TrimSpace(now.DescriptionDE) == "" {
		return false
	}
	now.DescriptionDE = base.DescriptionDE
	if len(base.Implies) > 0 || base.NodeScoped {
		return reflect.DeepEqual(base, now)
	}
	stripped := now
	stripped.Implies, stripped.NodeScoped = nil, false
	return reflect.DeepEqual(base, stripped)
}

// permissionReannotations are the exact read operations whose permission a
// decision row moves from a manage key to the read key it implies: SPEC-0010
// D2 gives every admin resource a read/manage pair and D3, D30 make manage
// imply read, so every former holder keeps access once authz expands
// implications (TASK-0091); before that only root admins hold admin keys.
// Raised by the TASK-0080 cross-review (F8). Only GET operations qualify and
// the new key must be one the old key implies in the current catalog.
var permissionReannotations = map[string][2]string{
	"listNodes":                  {"admin.nodes.manage", "admin.nodes.read"},
	"getNode":                    {"admin.nodes.manage", "admin.nodes.read"},
	"listNodeAllocations":        {"admin.nodes.manage", "admin.nodes.read"},
	"listBackupTargets":          {"admin.backup_targets.manage", "admin.backup_targets.read"},
	"getBackupTarget":            {"admin.backup_targets.manage", "admin.backup_targets.read"},
	"listDatabaseHosts":          {"admin.database_hosts.manage", "admin.database_hosts.read"},
	"getDatabaseHost":            {"admin.database_hosts.manage", "admin.database_hosts.read"},
	"listOrphanedDatabases":      {"admin.database_hosts.manage", "admin.database_hosts.read"},
	"listAdminWebhooks":          {"admin.webhooks.manage", "admin.webhooks.read"},
	"getAdminWebhook":            {"admin.webhooks.manage", "admin.webhooks.read"},
	"listAdminWebhookDeliveries": {"admin.webhooks.manage", "admin.webhooks.read"},
	"listApplicationApiKeys":     {"admin.api_keys.manage", "admin.api_keys.read"},
	"getSettings":                {"admin.settings.manage", "admin.settings.read"},
	"listIdentityProviders":      {"admin.settings.manage", "admin.settings.read"},
	"getIdentityProvider":        {"admin.settings.manage", "admin.settings.read"},
}

// permissionReannotated reports whether an operation keeps its permission,
// or moves along its permissionReannotations entry (D2, D3): a GET, from the
// listed manage key to the listed read key, which the manage key implies.
func permissionReannotated(base, now operation, permissions map[string]permissionEntry) bool {
	if base.Permission == now.Permission {
		return true
	}
	move, ok := permissionReannotations[base.ID]
	return ok && base.Method == "GET" && now.Method == "GET" && base.Permission == move[0] && now.Permission == move[1] &&
		slices.Contains(permissions[move[0]].Implies, move[1])
}

// removedSettings are the only settings keys that the contract may lose, removed
// before v1.0 because nothing ever read them (TASK-0734).
var removedSettings = []string{"daemon.connect_timeout", "daemon.request_timeout"}

// settingRemovals are the exact differences that the removal of these keys
// makes. Every other change of the two schemas is still checked.
var settingRemovals = func() map[string]bool {
	out := map[string]bool{}
	for _, key := range removedSettings {
		out["components.schemas.SettingsUpdate.properties.values.properties."+key+" was removed"] = true
		out["components.schemas.PublicSetting.properties.key: enum value "+key+" was removed"] = true
	}
	return out
}()

// requiredRelaxations are the exact (component schema, property) pairs a
// decision row allows to stop being required. The schema must be request-only
// in the baseline and in the current contract, because a client that still
// sends the field stays valid. The first entry: SPEC-0009 D88,
// PasswordChangeRequest.current_password (an IdP-only account sets its first
// password with the sudo ticket alone). A new pair needs its own decision row:
// SPEC-0014 D65, ServerCreateRequest.node_id (exactly one of node_id and the
// new deploy is required; the panel checks it, 422 validation_failed).
var requiredRelaxations = map[string]string{
	"PasswordChangeRequest": "current_password",
	"ServerCreateRequest":   "node_id",
}

// requestOnlySchemas returns the component schemas that request bodies
// reference (directly or through other schemas) and that no response,
// parameter or header reaches.
func requestOnlySchemas(document *yaml.Node) map[string]bool {
	schemas := lookup(lookup(document, "components"), "schemas")
	reach := func(roots []*yaml.Node) map[string]bool {
		seen := map[string]bool{}
		var walk func(*yaml.Node)
		walk = func(n *yaml.Node) {
			if n == nil {
				return
			}
			if n.Kind == yaml.MappingNode {
				if ref, ok := stringValue(lookup(n, "$ref")); ok {
					if name, found := strings.CutPrefix(ref, "#/components/schemas/"); found && !seen[name] {
						seen[name] = true
						walk(lookup(schemas, name))
					}
				}
			}
			for _, child := range n.Content {
				walk(child)
			}
		}
		for _, root := range roots {
			walk(root)
		}
		return seen
	}
	var requests, others []*yaml.Node
	paths := lookup(document, "paths")
	for i := 0; paths != nil && i < len(paths.Content); i += 2 {
		item := paths.Content[i+1]
		for j := 0; j < len(item.Content); j += 2 {
			key, value := item.Content[j].Value, item.Content[j+1]
			if !slices.Contains(httpMethods, key) {
				others = append(others, value)
				continue
			}
			for k := 0; k < len(value.Content); k += 2 {
				if value.Content[k].Value == "requestBody" {
					requests = append(requests, value.Content[k+1])
				} else {
					others = append(others, value.Content[k+1])
				}
			}
		}
	}
	components := lookup(document, "components")
	for _, section := range []string{"responses", "parameters", "headers"} {
		others = append(others, lookup(components, section))
	}
	requested, elsewhere := reach(requests), reach(others)
	out := map[string]bool{}
	for name := range requested {
		if !elsewhere[name] {
			out[name] = true
		}
	}
	return out
}
