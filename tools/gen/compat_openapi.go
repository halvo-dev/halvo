package main

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// maxCompatSchemaDepth bounds arrays and maps inside one property.
const maxCompatSchemaDepth = 4

var (
	compatSchemaPattern   = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{1,63}$`)
	compatPropertyPattern = regexp.MustCompile(`^[a-z0-9_]+$`)
	compatGoNamePattern   = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
)

// compatSchema is a named object. The generated Go type has the same name.
type compatSchema struct {
	Name, Doc  string
	Properties []compatProperty
}

type compatProperty struct {
	Name, GoName, Doc string
	Type              compatType
	Required          bool     // in every dialect that has it
	RequiredIn        []string // only there
	Dialects          []string // nil: both
	EmptyList         []string
	UpstreamOnly      bool
	Addition          bool
	Relation          bool // null_resource without the permission or a value
	Permission        string
	Condition         string // of a relationship, in words
	Default           bool   // rendered without include
	Masked            string // always, or the permission that shows the value
	KeepMasked        bool   // the masked value of the answer means unchanged
}

// compatType is the closed subset of JSON Schema that the contract may use.
type compatType struct {
	// Kind is string, integer, number, boolean, null, array, map, any, ref,
	// const or oneOf (one type for each dialect).
	Kind                 string
	Nullable             bool
	Elem                 *compatType
	Ref, Const           string
	Micro, Atom, Secret  bool
	Enum                 []string
	Min, Max             *int64
	Default              string
	MinLength, MaxLength *int64
	MinItems             *int64
	Format, Pattern      string
	Branches             []compatBranch
}

type compatBranch struct {
	Dialect string
	Type    compatType
}

type compatParameter struct {
	compatProperty
	In     string
	Filter string // partial or exact
}

type compatOperation struct {
	Route, ID    string
	Method, Path string
	Status       int
	Request      string   // schema name
	RequestRaw   []string // media types without a schema
	Response     string   // schema name, or compatEmptyArray
	ResponseRaw  []string
	Parameters   []compatParameter
}

const (
	compatEmptyArray   = "EmptyArray"
	compatNullResource = "NullResource"
	compatSchemaRef    = "#/components/schemas/"
	compatParameterRef = "#/components/parameters/"
	compatErrorRef     = "#/components/responses/Error"
	compatErrorSchema  = "ErrorList"
	compatJSON         = "application/json"
	compatMaskedAlways = "always"
)

func parseCompatOpenAPI(r io.Reader, routes []compatRoute, permissions map[string]bool) (map[string]compatOperation, []compatSchema, error) {
	data, err := readBounded(r)
	if err != nil {
		return nil, nil, err
	}
	document, err := loadOpenAPI(data)
	if err != nil {
		return nil, nil, err
	}
	top, err := fields(document, "document", []string{"openapi", "info", "paths", "components"}, nil)
	if err != nil {
		return nil, nil, err
	}
	components, err := fields(top["components"], "components", []string{"parameters", "responses", "schemas"}, nil)
	if err != nil {
		return nil, nil, err
	}
	schemas, err := parseCompatSchemas(components["schemas"], permissions)
	if err != nil {
		return nil, nil, err
	}
	errorResponse := lookup(components["responses"], "Error")
	if name, err := compatContentSchema(lookup(errorResponse, "content"), "responses.Error"); err != nil || name != compatErrorSchema {
		return nil, nil, fmt.Errorf("the response Error must be %s: %w", compatErrorSchema, err)
	}
	operations := map[string]compatOperation{}
	ids := map[string]bool{}
	paths := top["paths"]
	if paths.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("paths must be a mapping")
	}
	for i := 0; i < len(paths.Content); i += 2 {
		path, item := paths.Content[i].Value, paths.Content[i+1]
		if item.Kind != yaml.MappingNode {
			return nil, nil, fmt.Errorf("path %s must be a mapping", path)
		}
		for j := 0; j < len(item.Content); j += 2 {
			method := strings.ToUpper(item.Content[j].Value)
			op, err := parseCompatOperation(method, path, item.Content[j+1], components["parameters"])
			if err != nil {
				return nil, nil, fmt.Errorf("%s %s: %w", method, path, err)
			}
			if _, ok := operations[op.Route]; ok || ids[op.ID] {
				return nil, nil, fmt.Errorf("%s %s: route or operationId is used twice", method, path)
			}
			operations[op.Route], ids[op.ID] = op, true
		}
	}
	if err := checkCompatOperations(operations, routes, schemas); err != nil {
		return nil, nil, err
	}
	return operations, schemas, nil
}

func parseCompatOperation(method, path string, node, parameters *yaml.Node) (compatOperation, error) {
	op := compatOperation{Method: method, Path: path}
	members, err := fields(node, "operation", []string{"operationId", "summary", "x-halvo-route", "responses"}, []string{"parameters", "requestBody"})
	if err != nil {
		return op, err
	}
	if op.Route, err = yamlString(members["x-halvo-route"], "x-halvo-route"); err != nil {
		return op, err
	}
	if op.ID, err = yamlString(members["operationId"], "operationId"); err != nil {
		return op, err
	}
	if !operationIDPattern.MatchString(op.ID) {
		return op, fmt.Errorf("invalid operationId %q", op.ID)
	}
	if list := members["parameters"]; list != nil {
		for _, item := range list.Content {
			parameter, err := parseCompatParameter(item, parameters)
			if err != nil {
				return op, err
			}
			op.Parameters = append(op.Parameters, parameter)
		}
	}
	if body := members["requestBody"]; body != nil {
		content := lookup(body, "content")
		if op.Request, op.RequestRaw, err = parseCompatContent(content, "requestBody"); err != nil {
			return op, err
		}
	}
	responses := members["responses"]
	if responses.Kind != yaml.MappingNode || len(responses.Content) != 4 || responses.Content[2].Value != "default" {
		return op, fmt.Errorf("an operation has one success response and default")
	}
	if ref, _ := stringValue(lookup(responses.Content[3], "$ref")); ref != compatErrorRef {
		return op, fmt.Errorf("the default response must be %s", compatErrorRef)
	}
	if op.Status, err = strconv.Atoi(responses.Content[0].Value); err != nil || op.Status < 200 || op.Status > 299 {
		return op, fmt.Errorf("invalid success status %q", responses.Content[0].Value)
	}
	if content := lookup(responses.Content[1], "content"); content != nil {
		if op.Response, op.ResponseRaw, err = parseCompatContent(content, "response"); err != nil {
			return op, err
		}
	}
	if (op.Response == "" && op.ResponseRaw == nil) != (op.Status == 204) {
		return op, fmt.Errorf("exactly a 204 has no content")
	}
	return op, nil
}

// parseCompatContent reads a JSON body with a named schema, or one or more
// media types that the panel passes through (schema type string).
func parseCompatContent(content *yaml.Node, where string) (schema string, raw []string, err error) {
	if content == nil || content.Kind != yaml.MappingNode || len(content.Content) == 0 {
		return "", nil, fmt.Errorf("%s has no content", where)
	}
	if lookup(lookup(lookup(content, compatJSON), "schema"), "$ref") != nil {
		schema, err = compatContentSchema(content, where)
		return schema, nil, err
	}
	for i := 0; i < len(content.Content); i += 2 {
		if kind, _ := stringValue(lookup(lookup(content.Content[i+1], "schema"), "type")); kind != "string" {
			return "", nil, fmt.Errorf("%s: a raw body has the schema type string", where)
		}
		raw = append(raw, content.Content[i].Value)
	}
	return "", raw, nil
}

func compatContentSchema(content *yaml.Node, where string) (string, error) {
	if content == nil || len(content.Content) != 2 {
		return "", fmt.Errorf("%s must have only %s", where, compatJSON)
	}
	return compatRef(lookup(lookup(content, compatJSON), "schema"), compatSchemaRef)
}

func compatRef(node *yaml.Node, prefix string) (string, error) {
	ref, ok := stringValue(lookup(node, "$ref"))
	name, found := strings.CutPrefix(ref, prefix)
	if !ok || !found || len(node.Content) != 2 {
		return "", fmt.Errorf("a reference to %s is expected", prefix)
	}
	return name, nil
}

func parseCompatParameter(node, components *yaml.Node) (compatParameter, error) {
	if lookup(node, "$ref") != nil {
		name, err := compatRef(node, compatParameterRef)
		if err != nil {
			return compatParameter{}, err
		}
		if node = lookup(components, name); node == nil {
			return compatParameter{}, fmt.Errorf("unknown parameter %q", name)
		}
	}
	var parameter compatParameter
	members, err := fields(node, "parameter", []string{"name", "in", "schema"}, []string{"description", "required", "x-halvo-filter", "x-halvo-dialects"})
	if err != nil {
		return parameter, err
	}
	if parameter.Name, err = yamlString(members["name"], "name"); err != nil {
		return parameter, err
	}
	if parameter.In, err = yamlString(members["in"], "in"); err != nil || parameter.In != "path" && parameter.In != "query" {
		return parameter, fmt.Errorf("parameter %s must be in path or query", parameter.Name)
	}
	if parameter.Required, err = compatFlag(members["required"]); err != nil {
		return parameter, err
	}
	if parameter.Dialects, err = compatDialectList(members["x-halvo-dialects"]); err != nil {
		return parameter, err
	}
	filtered := strings.HasPrefix(parameter.Name, "filter[") && strings.HasSuffix(parameter.Name, "]")
	parameter.Filter, _ = stringValue(members["x-halvo-filter"])
	if filtered != (parameter.Filter == "partial" || parameter.Filter == "exact") {
		return parameter, fmt.Errorf("parameter %s: x-halvo-filter must be partial or exact exactly on a filter", parameter.Name)
	}
	parameter.Type, err = parseCompatType(members["schema"], nil, 0)
	if err != nil {
		return parameter, fmt.Errorf("parameter %s: %w", parameter.Name, err)
	}
	return parameter, nil
}

func parseCompatSchemas(node *yaml.Node, permissions map[string]bool) ([]compatSchema, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("schemas must be a mapping")
	}
	var schemas []compatSchema
	names := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		name := node.Content[i].Value
		if !compatSchemaPattern.MatchString(name) || slices.Contains(compatRuntimeNames, name) {
			return nil, fmt.Errorf("invalid schema name %q", name)
		}
		names[name] = true
		if name == compatEmptyArray || name == compatNullResource {
			continue
		}
		schema, err := parseCompatSchema(name, node.Content[i+1], permissions)
		if err != nil {
			return nil, fmt.Errorf("schema %s: %w", name, err)
		}
		schemas = append(schemas, schema)
	}
	if !names[compatEmptyArray] || !names[compatNullResource] {
		return nil, fmt.Errorf("%s and %s are missing", compatEmptyArray, compatNullResource)
	}
	for _, schema := range schemas {
		for _, property := range schema.Properties {
			for _, ref := range property.Type.refs() {
				if !names[ref] || ref == compatEmptyArray {
					return nil, fmt.Errorf("schema %s.%s: unknown schema %q", schema.Name, property.Name, ref)
				}
			}
		}
	}
	return schemas, nil
}

func parseCompatSchema(name string, node *yaml.Node, permissions map[string]bool) (compatSchema, error) {
	schema := compatSchema{Name: name}
	members, err := fields(node, "object", []string{"type", "additionalProperties", "properties"}, []string{"description", "required"})
	if err != nil {
		return schema, err
	}
	schema.Doc, _ = stringValue(members["description"])
	if kind, _ := stringValue(members["type"]); kind != "object" || members["additionalProperties"].Value != "false" {
		return schema, fmt.Errorf("must be a closed object")
	}
	var required []string
	if members["required"] != nil {
		if required, err = yamlStrings(members["required"], "required"); err != nil {
			return schema, err
		}
	}
	properties := members["properties"]
	if properties.Kind != yaml.MappingNode || len(properties.Content) == 0 {
		return schema, fmt.Errorf("has no properties")
	}
	goNames := map[string]bool{}
	for i := 0; i < len(properties.Content); i += 2 {
		property, err := parseCompatProperty(properties.Content[i].Value, properties.Content[i+1], permissions)
		if err != nil {
			return schema, fmt.Errorf("property %s: %w", properties.Content[i].Value, err)
		}
		if goNames[property.GoName] {
			return schema, fmt.Errorf("property %s: the Go name %s is used twice", property.Name, property.GoName)
		}
		goNames[property.GoName] = true
		property.Required = slices.Contains(required, property.Name)
		if property.Required && (property.UpstreamOnly || property.RequiredIn != nil || property.Relation && !property.Default) {
			return schema, fmt.Errorf("property %s cannot be required", property.Name)
		}
		schema.Properties = append(schema.Properties, property)
	}
	for _, name := range required {
		if !slices.ContainsFunc(schema.Properties, func(p compatProperty) bool { return p.Name == name }) {
			return schema, fmt.Errorf("unknown required property %q", name)
		}
	}
	return schema, nil
}

// compatPropertyKeys are the keywords next to the type of a property.
var compatPropertyKeys = []string{
	"description", "x-go-name", "x-halvo-dialects", "x-halvo-required", "x-halvo-empty-list",
	"x-halvo-upstream-only", "x-halvo-addition", "x-halvo-permission", "x-halvo-condition", "x-halvo-default-include",
	"x-halvo-masked", "x-halvo-keep-masked",
}

func parseCompatProperty(name string, node *yaml.Node, permissions map[string]bool) (compatProperty, error) {
	property := compatProperty{Name: name, GoName: compatGoName(name)}
	if !compatPropertyPattern.MatchString(name) || node.Kind != yaml.MappingNode {
		return property, fmt.Errorf("invalid property")
	}
	var err error
	property.Doc, _ = stringValue(lookup(node, "description"))
	if given, ok := stringValue(lookup(node, "x-go-name")); ok {
		property.GoName = given
	}
	if !compatGoNamePattern.MatchString(property.GoName) {
		return property, fmt.Errorf("needs x-go-name")
	}
	for key, target := range map[string]*[]string{"x-halvo-dialects": &property.Dialects, "x-halvo-required": &property.RequiredIn, "x-halvo-empty-list": &property.EmptyList} {
		if *target, err = compatDialectList(lookup(node, key)); err != nil {
			return property, fmt.Errorf("%s: %w", key, err)
		}
	}
	for key, target := range map[string]*bool{"x-halvo-upstream-only": &property.UpstreamOnly, "x-halvo-addition": &property.Addition, "x-halvo-default-include": &property.Default, "x-halvo-keep-masked": &property.KeepMasked} {
		if *target, err = compatFlag(lookup(node, key)); err != nil {
			return property, fmt.Errorf("%s: %w", key, err)
		}
	}
	if property.Permission, _ = stringValue(lookup(node, "x-halvo-permission")); property.Permission != "" && !permissions[property.Permission] {
		return property, fmt.Errorf("unknown permission %q", property.Permission)
	}
	property.Condition, _ = stringValue(lookup(node, "x-halvo-condition"))
	if property.Masked, _ = stringValue(lookup(node, "x-halvo-masked")); property.Masked != "" && property.Masked != compatMaskedAlways && !permissions[property.Masked] {
		return property, fmt.Errorf("unknown permission %q", property.Masked)
	}
	// A relationship is anyOf [the object, null_resource]; one that is always
	// null_resource is only the reference.
	if anyOf := lookup(node, "anyOf"); anyOf != nil {
		if len(anyOf.Content) != 2 {
			return property, fmt.Errorf("anyOf must be an object or %s", compatNullResource)
		}
		target, err := compatRef(anyOf.Content[0], compatSchemaRef)
		if err != nil {
			return property, err
		}
		if null, err := compatRef(anyOf.Content[1], compatSchemaRef); err != nil || null != compatNullResource {
			return property, fmt.Errorf("anyOf must end with %s", compatNullResource)
		}
		property.Relation, property.Type = true, compatType{Kind: "ref", Ref: target}
		if (property.Permission == "") == (property.Condition == "") {
			return property, fmt.Errorf("a relationship that can be %s names its permission or its condition", compatNullResource)
		}
		return property, compatKeys(node, append([]string{"anyOf"}, compatPropertyKeys...))
	}
	// allOf with one reference carries keywords next to it.
	if allOf := lookup(node, "allOf"); allOf != nil {
		if len(allOf.Content) != 1 {
			return property, fmt.Errorf("allOf must have one reference")
		}
		target, err := compatRef(allOf.Content[0], compatSchemaRef)
		if err != nil {
			return property, err
		}
		property.Type = compatType{Kind: "ref", Ref: target}
		return property, compatKeys(node, append([]string{"allOf"}, compatPropertyKeys...))
	}
	if property.Type, err = parseCompatType(node, compatPropertyKeys, 0); err != nil {
		return property, err
	}
	if property.Type.Kind == "ref" && property.Type.Ref == compatNullResource {
		property.Relation = true
	}
	if property.Permission+property.Condition != "" || property.Default {
		return property, fmt.Errorf("only a relationship has a permission or is included by default")
	}
	if text := property.Type.text(); property.Masked != "" && text == nil || property.KeepMasked && (text == nil || !text.Secret) {
		return property, fmt.Errorf("a masked value is a text, and in a request a secret one")
	}
	if property.EmptyList != nil && property.Type.Kind != "map" {
		return property, fmt.Errorf("x-halvo-empty-list needs an object with free keys")
	}
	return property, nil
}

func compatKeys(node *yaml.Node, allowed []string) error {
	for _, key := range mappingKeys(node) {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("unknown keyword %q", key)
		}
	}
	return nil
}

func compatFlag(node *yaml.Node) (bool, error) {
	if node == nil {
		return false, nil
	}
	if node.Kind != yaml.ScalarNode || node.Value != "true" {
		return false, fmt.Errorf("must be true or absent")
	}
	return true, nil
}

func compatDialectList(node *yaml.Node) ([]string, error) {
	if node == nil {
		return nil, nil
	}
	dialects, err := yamlStrings(node, "dialects")
	if err != nil {
		return nil, err
	}
	return dialects, checkCompatDialects(dialects)
}

// parseCompatType reads one type; extra are the keywords of its property.
func parseCompatType(node *yaml.Node, extra []string, depth int) (compatType, error) {
	var t compatType
	if node == nil || node.Kind != yaml.MappingNode || depth > maxCompatSchemaDepth {
		return t, fmt.Errorf("invalid or too deep schema")
	}
	allowed := func(keys ...string) error { return compatKeys(node, append(keys, extra...)) }
	if ref, ok := stringValue(lookup(node, "$ref")); ok {
		name, found := strings.CutPrefix(ref, compatSchemaRef)
		if !found {
			return t, fmt.Errorf("invalid reference %q", ref)
		}
		t.Kind, t.Ref = "ref", name
		return t, allowed("$ref")
	}
	if value := lookup(node, "const"); value != nil {
		var err error
		t.Kind = "const"
		if t.Const, err = yamlString(value, "const"); err != nil {
			return t, err
		}
		return t, allowed("const")
	}
	if branches := lookup(node, "oneOf"); branches != nil {
		return parseCompatBranches(branches, allowed, depth)
	}
	kind := lookup(node, "type")
	switch {
	case kind == nil:
		return t, fmt.Errorf("a schema needs a type")
	case kind.Kind == yaml.SequenceNode:
		if len(kind.Content) != 2 || kind.Content[1].Value != "null" {
			return t, fmt.Errorf("a type list must be one type and null")
		}
		t.Kind, t.Nullable = kind.Content[0].Value, true
	default:
		t.Kind = kind.Value
	}
	switch t.Kind {
	case "string":
		return t, parseCompatString(&t, node, allowed)
	case "integer":
		if err := compatIntegers(node, map[string]**int64{"minimum": &t.Min, "maximum": &t.Max}); err != nil {
			return t, err
		}
		if fallback := lookup(node, "default"); fallback != nil {
			value, err := yamlInt(fallback, "default")
			if err != nil {
				return t, err
			}
			t.Default = strconv.FormatInt(value, 10)
		}
		return t, allowed("type", "minimum", "maximum", "default")
	case "number", "boolean":
		return t, allowed("type")
	case "array":
		elem, err := parseCompatType(lookup(node, "items"), nil, depth+1)
		if err != nil {
			return t, fmt.Errorf("items: %w", err)
		}
		t.Elem = &elem
		if err := compatIntegers(node, map[string]**int64{"minItems": &t.MinItems}); err != nil {
			return t, err
		}
		return t, allowed("type", "items", "minItems")
	case "object":
		t.Kind = "map"
		values := lookup(node, "additionalProperties")
		if values != nil && values.Kind == yaml.ScalarNode && values.Value == "true" {
			t.Elem = &compatType{Kind: "any"}
			return t, allowed("type", "additionalProperties")
		}
		elem, err := parseCompatType(values, nil, depth+1)
		if err != nil {
			return t, fmt.Errorf("additionalProperties: %w", err)
		}
		t.Elem = &elem
		return t, allowed("type", "additionalProperties")
	}
	return t, fmt.Errorf("unsupported type %q", t.Kind)
}

func parseCompatBranches(branches *yaml.Node, allowed func(...string) error, depth int) (compatType, error) {
	t := compatType{Kind: "oneOf"}
	if len(branches.Content) != len(compatDialects) {
		return t, fmt.Errorf("oneOf needs one type for each dialect")
	}
	for i, branch := range branches.Content {
		dialects, err := compatDialectList(lookup(branch, "x-halvo-dialects"))
		if err != nil || len(dialects) != 1 || dialects[0] != compatDialects[i] {
			return t, fmt.Errorf("oneOf needs one type for each dialect, in the order %v", compatDialects)
		}
		parsed, err := parseCompatType(branch, []string{"x-halvo-dialects"}, depth+1)
		if err != nil {
			return t, err
		}
		if parsed.Kind == "oneOf" || parsed.Nullable {
			return t, fmt.Errorf("a type of oneOf is plain")
		}
		t.Branches = append(t.Branches, compatBranch{dialects[0], parsed})
	}
	return t, allowed("oneOf")
}

func parseCompatString(t *compatType, node *yaml.Node, allowed func(...string) error) error {
	t.Format, _ = stringValue(lookup(node, "format"))
	t.Pattern, _ = stringValue(lookup(node, "pattern"))
	if t.Pattern != "" {
		if _, err := regexp.Compile(t.Pattern); err != nil {
			return fmt.Errorf("pattern: %w", err)
		}
	}
	if values := lookup(node, "enum"); values != nil {
		var err error
		if t.Enum, err = yamlStrings(values, "enum"); err != nil || len(t.Enum) == 0 {
			return fmt.Errorf("enum must be a list of strings")
		}
	}
	if fallback := lookup(node, "default"); fallback != nil {
		var err error
		if t.Default, err = yamlString(fallback, "default"); err != nil {
			return err
		}
	}
	time, given := stringValue(lookup(node, "x-halvo-time"))
	t.Atom, t.Micro = time == "atom", time == "micro"
	if given != (t.Atom || t.Micro) || given != (t.Format == "date-time") {
		return fmt.Errorf("a date needs format date-time and x-halvo-time atom or micro")
	}
	var err error
	if t.Secret, err = compatFlag(lookup(node, "x-halvo-secret")); err != nil {
		return err
	}
	if err := compatIntegers(node, map[string]**int64{"minLength": &t.MinLength, "maxLength": &t.MaxLength}); err != nil {
		return err
	}
	return allowed("type", "format", "pattern", "enum", "default", "minLength", "maxLength", "x-halvo-time", "x-halvo-secret")
}

func compatIntegers(node *yaml.Node, targets map[string]**int64) error {
	for key, target := range targets {
		value := lookup(node, key)
		if value == nil {
			continue
		}
		parsed, err := yamlInt(value, key)
		if err != nil {
			return err
		}
		*target = &parsed
	}
	return nil
}

// text returns the string that the type is or that its values are.
func (t compatType) text() *compatType {
	switch {
	case t.Kind == "string":
		return &t
	case t.Kind == "map" && t.Elem.Kind == "string":
		return t.Elem
	}
	return nil
}

func (t compatType) refs() []string {
	switch {
	case t.Kind == "ref":
		return []string{t.Ref}
	case t.Elem != nil:
		return t.Elem.refs()
	}
	var refs []string
	for _, branch := range t.Branches {
		refs = append(refs, branch.Type.refs()...)
	}
	return refs
}

// compatRuntimeNames are the exported names of the fixed part of gen/compat.
var compatRuntimeNames = []string{
	"Answer", "AnswerTo", "Array", "Boolean", "Both", "Condition", "ConditionalPermission", "Dialect", "Encode",
	"ErrorField", "ErrorRow", "ErrorRows", "ErrorValues", "Field", "Hidden", "Include", "Included", "Includes", "Integer", "Kind",
	"Map", "Mapped", "MappedWithDifference", "Mapping", "Masked", "MaskedFields", "NativeActivity", "NewSecret", "NotApplicable", "Number",
	"Object", "Optional", "Parameter", "Pelican", "Pterodactyl", "Relation", "Resource", "Resources", "RolePermission",
	"RolePermissions", "Route", "Routes", "Secret", "String", "SubuserGroup", "SubuserGroups", "SubuserPermission",
	"UpstreamActivity", "Withheld",
}

var compatInitialisms = []string{"api", "cors", "cpu", "fqdn", "id", "io", "ip", "oom", "sftp", "url", "uuid"}

func compatGoName(name string) string {
	var out strings.Builder
	for part := range strings.SplitSeq(name, "_") {
		switch {
		case part == "":
			return "" // needs x-go-name
		case slices.Contains(compatInitialisms, part):
			out.WriteString(strings.ToUpper(part))
		default:
			out.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return out.String()
}

// checkCompatOperations compares the document with the inventory: every
// mapped route has exactly one operation, and no other operation exists.
func checkCompatOperations(operations map[string]compatOperation, routes []compatRoute, schemas []compatSchema) error {
	mapped := 0
	for _, route := range routes {
		op, ok := operations[route.ID]
		if !route.mapped() {
			if ok {
				return fmt.Errorf("route %s is not applicable, but it has an operation", route.ID)
			}
			continue
		}
		mapped++
		if !ok {
			return fmt.Errorf("route %s is mapped, but it has no operation", route.ID)
		}
		if op.Method != route.Method || op.Path != route.Path {
			return fmt.Errorf("route %s is %s %s in the inventory, but %s %s in the contract", route.ID, route.Method, route.Path, op.Method, op.Path)
		}
		for _, name := range []string{op.Request, op.Response} {
			if name != "" && name != compatEmptyArray && compatFind(name, schemas) == nil {
				return fmt.Errorf("route %s: unknown schema %q", route.ID, name)
			}
		}
		if err := checkCompatParameters(op, schemas); err != nil {
			return fmt.Errorf("route %s: %w", route.ID, err)
		}
	}
	if mapped != len(operations) {
		return fmt.Errorf("%d operations have no mapped route in the inventory", len(operations)-mapped)
	}
	requests, responses := compatReachable(operations, schemas)
	for _, schema := range schemas {
		if requests[schema.Name] == responses[schema.Name] {
			return fmt.Errorf("schema %s must be used in requests or in responses, not in both or in none", schema.Name)
		}
		for _, property := range schema.Properties {
			if property.Masked != "" && requests[schema.Name] || property.KeepMasked && !requests[schema.Name] {
				return fmt.Errorf("schema %s.%s: an answer is masked, a request keeps", schema.Name, property.Name)
			}
		}
	}
	return checkCompatIncludePermissions(operations, routes, schemas)
}

// checkCompatIncludePermissions keeps the permission of a relationship in the
// API of the routes that show it (S-01), and names the ones of a client route
// in the inventory, where a caller finds them.
func checkCompatIncludePermissions(operations map[string]compatOperation, routes []compatRoute, schemas []compatSchema) error {
	for _, route := range routes {
		scope := "server."
		if route.ID[0] == 'A' {
			scope = "admin."
		}
		resource := compatResourceOf(operations[route.ID].Response, schemas)
		seen := map[string]bool{}
		var check func(string) error
		check = func(resource string) error {
			if resource == "" || seen[resource] {
				return nil
			}
			seen[resource] = true
			for _, property := range compatFind(resource, schemas).Properties {
				if property.Masked != "" && property.Masked != compatMaskedAlways && !strings.HasPrefix(property.Masked, scope) {
					return fmt.Errorf("route %s: %s.%s is masked by %s", route.ID, resource, property.Name, property.Masked)
				}
			}
			for _, include := range compatIncludes(resource, schemas) {
				if include.Permission != "" && !strings.HasPrefix(include.Permission, scope) {
					return fmt.Errorf("route %s: include %s of %s asks for %s", route.ID, include.Name, resource, include.Permission)
				}
				if err := check(compatResourceOf(include.Type.Ref, schemas)); err != nil {
					return err
				}
			}
			return nil
		}
		if err := check(resource); err != nil {
			return err
		}
		if scope != "server." {
			continue
		}
		var want, listed []string
		for _, include := range compatIncludes(resource, schemas) {
			if include.Permission != "" && !slices.Contains(*route.Permissions, include.Permission) {
				want = append(want, "include="+include.Name+" "+include.Permission)
			}
		}
		for _, conditional := range route.Conditional {
			if strings.HasPrefix(conditional.When, "include=") {
				listed = append(listed, conditional.When+" "+conditional.Permission)
			}
		}
		slices.Sort(want)
		slices.Sort(listed)
		if !slices.Equal(want, listed) {
			return fmt.Errorf("route %s: conditional_permissions has %q for the relationships, want %q", route.ID, listed, want)
		}
	}
	return nil
}

func checkCompatParameters(op compatOperation, schemas []compatSchema) error {
	var inPath, declared []string
	for _, match := range compatPathParameter.FindAllStringSubmatch(op.Path, -1) {
		inPath = append(inPath, match[1])
	}
	seen := map[string]bool{}
	for _, parameter := range op.Parameters {
		if seen[parameter.Name] {
			return fmt.Errorf("parameter %s is declared twice", parameter.Name)
		}
		seen[parameter.Name] = true
		if parameter.In == "path" {
			declared = append(declared, parameter.Name)
		}
	}
	if !slices.Equal(inPath, declared) {
		return fmt.Errorf("path parameters %v are declared as %v", inPath, declared)
	}
	if seen["page"] != seen["per_page"] {
		return fmt.Errorf("page and per_page belong together")
	}
	resource := compatResourceOf(op.Response, schemas)
	if seen["include"] != (len(compatIncludes(resource, schemas)) > 0) {
		return fmt.Errorf("include must be declared exactly when the answer has relationships")
	}
	return nil
}

func compatFind(name string, schemas []compatSchema) *compatSchema {
	if i := slices.IndexFunc(schemas, func(s compatSchema) bool { return s.Name == name }); i >= 0 {
		return &schemas[i]
	}
	return nil
}

func (s *compatSchema) property(name string) *compatProperty {
	if s == nil {
		return nil
	}
	if i := slices.IndexFunc(s.Properties, func(p compatProperty) bool { return p.Name == name }); i >= 0 {
		return &s.Properties[i]
	}
	return nil
}

// compatResourceOf unwraps list → item → attributes and returns the name of
// the schema with the attributes, or "".
func compatResourceOf(name string, schemas []compatSchema) string {
	schema := compatFind(name, schemas)
	if data := schema.property("data"); data != nil && data.Type.Kind == "array" {
		schema = compatFind(data.Type.Elem.Ref, schemas)
	}
	if attributes := schema.property("attributes"); attributes != nil {
		return attributes.Type.Ref
	}
	return ""
}

// compatIncludes returns the relationships of a resource.
func compatIncludes(resource string, schemas []compatSchema) []compatProperty {
	if relationships := compatFind(resource, schemas).property("relationships"); relationships != nil {
		return compatFind(relationships.Type.Ref, schemas).Properties
	}
	return nil
}

func compatReachable(operations map[string]compatOperation, schemas []compatSchema) (requests, responses map[string]bool) {
	requests, responses = map[string]bool{}, map[string]bool{}
	var visit func(string, map[string]bool)
	visit = func(name string, seen map[string]bool) {
		schema := compatFind(name, schemas)
		if schema == nil || seen[name] {
			return
		}
		seen[name] = true
		for _, property := range schema.Properties {
			for _, ref := range property.Type.refs() {
				visit(ref, seen)
			}
		}
	}
	visit(compatErrorSchema, responses)
	for _, op := range operations {
		visit(op.Request, requests)
		visit(op.Response, responses)
	}
	return requests, responses
}
