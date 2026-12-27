package main

import (
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

const wsHeader = `{"$schema": "https://json-schema.org/draft/2020-12/schema", "oneOf": [`

// wsProbe builds a schema with one client variant whose only field "value"
// has the given property schema.
func wsProbe(property string) string {
	return wsHeader + `{"title": "ClientProbe", "type": "object", "additionalProperties": false,
		"required": ["type", "value"], "properties": {"type": {"const": "probe"}, "value": ` + property + `}}]}`
}

// wsVariantFixture builds a schema from one complete variant object.
func wsVariantFixture(variant string) string { return wsHeader + variant + `]}` }

func wsErrorCodes(t *testing.T) map[string]bool {
	t.Helper()
	codes, _ := catalogSets(t)
	return codes
}

func generateWS(t *testing.T, input string) (*wsSchema, error) {
	t.Helper()
	schema, err := generateWSSchema(strings.NewReader(input), wsErrorCodes(t))
	if err != nil {
		return nil, err
	}
	source, err := renderWSGo(schema)
	if err != nil {
		t.Fatalf("accepted schema renders invalid Go: %v", err)
	}
	if err := typeCheckGo(source); err != nil {
		t.Fatalf("accepted schema renders Go that does not compile: %v", err)
	}
	if err := checkTS(renderWSTS(schema), schema); err != nil {
		t.Fatalf("accepted schema renders invalid TS: %v", err)
	}
	return schema, nil
}

// Every construct the console schema uses is accepted (TASK-0007 AC-6).
func TestWSSchemaSupportedConstructs(t *testing.T) {
	tests := []struct {
		name, input string
		check       func(wsField) bool
	}{
		{"string with length", wsProbe(`{"type": "string", "minLength": 1, "maxLength": 8}`), func(f wsField) bool {
			return !f.Array && f.Scalar.MinLength == 1 && f.Scalar.MaxLength == 8 && f.Scalar.Pattern == ""
		}},
		{"string with pattern", wsProbe(`{"type": "string", "maxLength": 8, "pattern": "^[a-z]+$"}`), func(f wsField) bool {
			return f.Scalar.Pattern == "^[a-z]+$" && f.Scalar.MinLength == 0
		}},
		{"string with escaped class pattern", wsProbe(`{"type": "string", "maxLength": 8, "pattern": "^[^\\x00-\\x1F\\x7F]+$"}`), func(f wsField) bool {
			return f.Scalar.Pattern == `^[^\x00-\x1F\x7F]+$`
		}},
		{"integer", wsProbe(`{"type": "integer", "minimum": -5, "maximum": 9007199254740991}`), func(f wsField) bool {
			return f.Scalar.Integer && f.Scalar.Minimum == -5 && f.Scalar.Maximum == maxSafeInteger
		}},
		{"enum", wsProbe(`{"type": "string", "enum": ["a", "console.command", "output_dropped"]}`), func(f wsField) bool {
			return len(f.Scalar.Enum) == 3 && f.Scalar.Enum[1] == "console.command"
		}},
		{"array with bounds", wsProbe(`{"type": "array", "minItems": 1, "maxItems": 3, "items": {"type": "string", "maxLength": 4}}`), func(f wsField) bool {
			return f.Array && f.MinItems == 1 && f.MaxItems == 3 && f.Scalar.MaxLength == 4
		}},
		{"array of enums", wsProbe(`{"type": "array", "maxItems": 1, "items": {"type": "string", "enum": ["x"]}}`), func(f wsField) bool {
			return f.Array && f.MinItems == 0 && len(f.Scalar.Enum) == 1
		}},
		{"array of integers", wsProbe(`{"type": "array", "maxItems": 2, "items": {"type": "integer", "minimum": 0, "maximum": 1}}`), func(f wsField) bool {
			return f.Array && f.Scalar.Integer
		}},
		{"annotations", wsProbe(`{"description": "A value.", "type": "string", "maxLength": 1}`), func(f wsField) bool {
			return f.Description == "A value."
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			schema, err := generateWS(t, tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if len(schema.Variants) != 1 || len(schema.Variants[0].Fields) != 1 || !tt.check(schema.Variants[0].Fields[0]) {
				t.Fatalf("unexpected model: %+v", schema.Variants)
			}
		})
	}
	t.Run("oneOf by type const with both directions", func(t *testing.T) {
		schema, err := generateWS(t, wsHeader+`
			{"title": "ClientPing", "type": "object", "additionalProperties": false, "required": ["type"], "properties": {"type": {"const": "ping"}}},
			{"title": "ServerPong", "description": "Reply.", "type": "object", "additionalProperties": false, "required": ["type"], "properties": {"type": {"const": "pong", "description": "Discriminator."}}}
		]}`)
		if err != nil {
			t.Fatal(err)
		}
		if len(schema.Variants) != 2 || !schema.Variants[0].Client || schema.Variants[1].Client || schema.Variants[1].Type != "pong" {
			t.Fatalf("unexpected variants: %+v", schema.Variants)
		}
	})
	// SPEC-0013 D35 (TASK-0510): the one optional property is an object of
	// required scalars (feature_detected.params).
	t.Run("optional object of scalars", func(t *testing.T) {
		schema, err := generateWS(t, wsVariantFixture(`{"title": "ServerProbe", "type": "object", "additionalProperties": false, "required": ["type", "value"], "properties": {"type": {"const": "probe"}, "value": {"type": "string", "maxLength": 1},
			"params": {"description": "Extra.", "type": "object", "additionalProperties": false, "required": ["code", "kind", "count"], "properties": {
				"code": {"type": "string", "minLength": 1, "maxLength": 4, "pattern": "^[a-z]+$"}, "kind": {"type": "string", "enum": ["a", "b"]}, "count": {"type": "integer", "minimum": 0, "maximum": 9}}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		fields := schema.Variants[0].Fields
		if len(fields) != 2 || fields[1].Name != "params" || len(fields[1].Object) != 3 || fields[1].Description != "Extra." ||
			fields[1].Object[0].Scalar.Pattern != "^[a-z]+$" || len(fields[1].Object[1].Scalar.Enum) != 2 || !fields[1].Object[2].Scalar.Integer {
			t.Fatalf("unexpected model: %+v", fields)
		}
	})
	// Regression: a direction without variants once generated an unused
	// variable, which only the go/types check catches.
	t.Run("server messages only", func(t *testing.T) {
		if _, err := generateWS(t, wsHeader+`{"title": "ServerPong", "type": "object", "additionalProperties": false, "required": ["type"], "properties": {"type": {"const": "pong"}}}]}`); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("console schema", func(t *testing.T) {
		schema, err := generateWS(t, contractText(t, wsSource))
		if err != nil {
			t.Fatal(err)
		}
		var types []string
		for _, variant := range schema.Variants {
			types = append(types, variant.Type)
		}
		// SPEC-0014 D2, D13, D57, D60 (TestSPEC0014WebSocket).
		if strings.Join(types, ",") != "auth,command,auth_ok,status,output,notice,feature_detected,stats,console_state,crash_report,pull_progress,install_state,install_output,error" {
			t.Fatalf("console variants = %v", types)
		}
	})
}

// wsOptionalObject builds a server variant with one optional object
// property "params" holding the given members and required list.
func wsOptionalObject(members, required string) string {
	return wsVariantFixture(`{"title": "ServerProbe", "type": "object", "additionalProperties": false, "required": ["type"], "properties": {"type": {"const": "probe"},
		"params": {"type": "object", "additionalProperties": false, "required": ` + required + `, "properties": {` + members + `}}}}`)
}

// Every other construct is rejected (TASK-0007 AC-6).
func TestWSSchemaRejectedConstructs(t *testing.T) {
	valid := `{"title": "ClientProbe", "type": "object", "additionalProperties": false, "required": ["type", "value"], "properties": {"type": {"const": "probe"}, "value": {"type": "string", "maxLength": 1}}}`
	variant := func(old, new string) string {
		if !strings.Contains(valid, old) {
			t.Fatalf("fixture anchor %q missing", old)
		}
		return wsVariantFixture(strings.Replace(valid, old, new, 1))
	}
	tests := []struct{ name, input, want string }{
		// Property constructs.
		{"format", wsProbe(`{"type": "string", "maxLength": 30, "format": "date-time"}`), `unsupported keyword "format"`},
		{"ref", wsProbe(`{"$ref": "#/$defs/x"}`), "type must be string, integer or array"},
		{"nullable type", wsProbe(`{"type": ["string", "null"], "maxLength": 1}`), "type must be string, integer or array"},
		{"number", wsProbe(`{"type": "number"}`), `unsupported type "number"`},
		{"boolean", wsProbe(`{"type": "boolean"}`), `unsupported type "boolean"`},
		{"null", wsProbe(`{"type": "null"}`), `unsupported type "null"`},
		{"nested object", wsProbe(`{"type": "object", "properties": {}}`), `unsupported type "object"`},
		{"required scalar object", wsProbe(`{"type": "object", "additionalProperties": false, "required": ["a"], "properties": {"a": {"type": "string", "maxLength": 1}}}`), `unsupported type "object"`},
		{"array of scalar objects", wsProbe(`{"type": "array", "maxItems": 1, "items": {"type": "object", "additionalProperties": false, "required": ["a"], "properties": {"a": {"type": "string", "maxLength": 1}}}}`), `unsupported type "object"`},
		// Optional objects (SPEC-0013 D35): only of required scalars.
		// Deeper nesting already fails the JSON depth bound; one level less
		// fails the scalar rule.
		{"optional object in optional object", wsOptionalObject(`"a": {"type": "object", "additionalProperties": false, "required": ["b"], "properties": {"b": {"type": "string", "maxLength": 1}}}`, `["a"]`), "depth"},
		{"object member in optional object", wsOptionalObject(`"a": {"type": "object"}`, `["a"]`), `unsupported type "object"`},
		{"optional object with array", wsOptionalObject(`"a": {"type": "array", "maxItems": 1, "items": {"type": "string", "maxLength": 1}}`, `["a"]`), `unsupported type "array"`},
		{"optional object with optional member", wsOptionalObject(`"a": {"type": "string", "maxLength": 1}, "b": {"type": "string", "maxLength": 1}`, `["a"]`), "required must list every property"},
		{"optional object without required", strings.Replace(wsOptionalObject(`"a": {"type": "string", "maxLength": 1}`, `["a"]`), `"required": ["a"], `, "", 1), "required must list every property"},
		{"optional object without members", wsOptionalObject(``, `[]`), "properties must hold"},
		{"optional object open", strings.Replace(wsOptionalObject(`"a": {"type": "string", "maxLength": 1}`, `["a"]`), `"additionalProperties": false, "required": ["a"]`, `"additionalProperties": true, "required": ["a"]`, 1), "additionalProperties must be false"},
		{"optional object without additionalProperties", strings.Replace(wsOptionalObject(`"a": {"type": "string", "maxLength": 1}`, `["a"]`), `"additionalProperties": false, "required": ["a"]`, `"required": ["a"]`, 1), "additionalProperties must be false"},
		{"optional object with patternProperties", strings.Replace(wsOptionalObject(`"a": {"type": "string", "maxLength": 1}`, `["a"]`), `"required": ["a"]`, `"required": ["a"], "patternProperties": {}`, 1), `unsupported keyword "patternProperties"`},
		{"optional object with unbounded string", wsOptionalObject(`"a": {"type": "string"}`, `["a"]`), "strings need maxLength"},
		{"optional object with bad member name", wsOptionalObject(`"aB": {"type": "string", "maxLength": 1}`, `["aB"]`), "invalid property name"},
		{"optional object with colliding members", wsOptionalObject(`"a_b": {"type": "string", "maxLength": 1}, "a__b": {"type": "string", "maxLength": 1}`, `["a_b", "a__b"]`), "duplicate Go name"},
		{"optional object colliding with a type", wsHeader + `{"title": "ServerProbeParams", "type": "object", "additionalProperties": false, "required": ["type"], "properties": {"type": {"const": "other"}}}, ` + strings.TrimPrefix(strings.TrimSuffix(wsOptionalObject(`"a": {"type": "string", "maxLength": 1}`, `["a"]`), `]}`), wsHeader) + `]}`, "not unique"},
		{"const field", wsProbe(`{"const": "x"}`), "type must be string, integer or array"},
		{"default", wsProbe(`{"type": "string", "maxLength": 1, "default": "a"}`), `unsupported keyword "default"`},
		{"examples", wsProbe(`{"type": "string", "maxLength": 1, "examples": ["a"]}`), `unsupported keyword "examples"`},
		{"string without maxLength", wsProbe(`{"type": "string", "minLength": 1}`), "strings need maxLength"},
		{"minLength above maxLength", wsProbe(`{"type": "string", "minLength": 3, "maxLength": 2}`), "strings need maxLength >= minLength"},
		{"negative minLength", wsProbe(`{"type": "string", "minLength": -1, "maxLength": 2}`), "minLength must be an integer"},
		{"fractional maxLength", wsProbe(`{"type": "string", "maxLength": 1.5}`), "maxLength must be an integer"},
		{"exponent maxLength", wsProbe(`{"type": "string", "maxLength": 1e3}`), "maxLength must be an integer"},
		{"string maxLength", wsProbe(`{"type": "string", "maxLength": "8"}`), "maxLength must be an integer"},
		{"huge maxLength", wsProbe(`{"type": "string", "maxLength": 1048577}`), "maxLength must be an integer"},
		{"enum with length", wsProbe(`{"type": "string", "enum": ["a"], "maxLength": 1}`), `unsupported keyword "maxLength"`},
		{"enum with pattern", wsProbe(`{"type": "string", "enum": ["a"], "pattern": "^a$"}`), `unsupported keyword "pattern"`},
		{"empty enum", wsProbe(`{"type": "string", "enum": []}`), "enum must list"},
		{"numeric enum", wsProbe(`{"type": "string", "enum": [1]}`), "enum values must be unique lower-case names"},
		{"duplicate enum", wsProbe(`{"type": "string", "enum": ["a", "a"]}`), "enum values must be unique"},
		{"upper-case enum", wsProbe(`{"type": "string", "enum": ["A"]}`), "enum values must be unique lower-case names"},
		{"integer enum", wsProbe(`{"type": "integer", "enum": [1], "minimum": 0, "maximum": 1}`), `unsupported keyword "enum"`},
		{"integer without bounds", wsProbe(`{"type": "integer"}`), "integers need minimum <= maximum"},
		{"integer without maximum", wsProbe(`{"type": "integer", "minimum": 0}`), "integers need minimum <= maximum"},
		{"integer inverted bounds", wsProbe(`{"type": "integer", "minimum": 2, "maximum": 1}`), "integers need minimum <= maximum"},
		{"integer beyond safe range", wsProbe(`{"type": "integer", "minimum": 0, "maximum": 9007199254740992}`), "maximum must be an integer"},
		{"exclusive bounds", wsProbe(`{"type": "integer", "exclusiveMinimum": 0, "maximum": 1}`), `unsupported keyword "exclusiveMinimum"`},
		{"multipleOf", wsProbe(`{"type": "integer", "minimum": 0, "maximum": 1, "multipleOf": 2}`), `unsupported keyword "multipleOf"`},
		{"array without maxItems", wsProbe(`{"type": "array", "items": {"type": "string", "maxLength": 1}}`), "arrays need maxItems"},
		{"array minItems above maxItems", wsProbe(`{"type": "array", "minItems": 2, "maxItems": 1, "items": {"type": "string", "maxLength": 1}}`), "arrays need maxItems >= minItems"},
		{"array without items", wsProbe(`{"type": "array", "maxItems": 1}`), "items must be a schema object"},
		{"tuple items", wsProbe(`{"type": "array", "maxItems": 1, "items": [{"type": "string", "maxLength": 1}]}`), "items must be a schema object"},
		{"prefixItems", wsProbe(`{"type": "array", "maxItems": 1, "prefixItems": [], "items": {"type": "string", "maxLength": 1}}`), `unsupported keyword "prefixItems"`},
		{"uniqueItems", wsProbe(`{"type": "array", "maxItems": 1, "uniqueItems": true, "items": {"type": "string", "maxLength": 1}}`), `unsupported keyword "uniqueItems"`},
		{"contains", wsProbe(`{"type": "array", "maxItems": 1, "contains": {}, "items": {"type": "string", "maxLength": 1}}`), `unsupported keyword "contains"`},
		{"nested array", wsProbe(`{"type": "array", "maxItems": 1, "items": {"type": "array", "maxItems": 1, "items": {"type": "string", "maxLength": 1}}}`), `unsupported type "array"`},
		{"array of objects", wsProbe(`{"type": "array", "maxItems": 1, "items": {"type": "object"}}`), `unsupported type "object"`},
		{"allOf", wsProbe(`{"allOf": [{"type": "string", "maxLength": 1}]}`), "type must be string, integer or array"},
		{"anyOf property", wsProbe(`{"type": "string", "maxLength": 1, "anyOf": []}`), `unsupported keyword "anyOf"`},
		{"not", wsProbe(`{"type": "string", "maxLength": 1, "not": {}}`), `unsupported keyword "not"`},
		// Patterns that are not portable, anchored and simple.
		{"unanchored pattern", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "[a-z]+"}`), "anchored"},
		{"half-anchored pattern", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^[a-z]+"}`), "anchored"},
		{"top-level alternation", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^a|b$"}`), "anchored"},
		{"inner anchor", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^a(^b)$"}`), "anchors are allowed only at the ends"},
		{"pattern flags", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^(?i)a$"}`), "unsupported group syntax"},
		{"lookahead", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^(?=a)a$"}`), "unsupported group syntax"},
		{"unicode class", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^\\p{L}$"}`), "non-portable escape"},
		{"whitespace class", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^\\s$"}`), "non-portable escape"},
		{"backreference", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^(a)\\1$"}`), "non-portable escape"},
		{"posix class", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^[[:alpha:]]$"}`), "unescaped [ inside"},
		{"any character", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^.$"}`), "unsupported construct"},
		{"word boundary", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^a\\b$"}`), "non-portable escape"},
		{"unterminated class", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^[a$"}`), "unterminated character class"},
		{"invalid pattern", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^(a$"}`), "invalid pattern"},
		{"long pattern", wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^` + strings.Repeat("a", maxWSPattern) + `$"}`), "pattern exceeds"},
		{"numeric pattern", wsProbe(`{"type": "string", "maxLength": 1, "pattern": 1}`), "pattern must be a string"},
		// Variant constructs.
		{"additionalProperties missing", variant(`"additionalProperties": false, `, ""), "additionalProperties must be false"},
		{"additionalProperties true", variant(`"additionalProperties": false`, `"additionalProperties": true`), "additionalProperties must be false"},
		{"additionalProperties schema", variant(`"additionalProperties": false`, `"additionalProperties": {}`), "additionalProperties must be false"},
		{"optional property", variant(`"required": ["type", "value"]`, `"required": ["type"]`), "required must list every property"},
		{"required unknown property", variant(`"required": ["type", "value"]`, `"required": ["type", "value", "other"]`), "required must list every property"},
		{"required duplicate", variant(`"required": ["type", "value"]`, `"required": ["type", "value", "value"]`), "unique property names"},
		{"required missing", variant(`"required": ["type", "value"], `, ""), "required must list every property"},
		{"variant not object", variant(`"type": "object"`, `"type": "array"`), "type must be object"},
		{"missing title", variant(`"title": "ClientProbe", `, ""), "title must name"},
		{"title without direction", variant(`"title": "ClientProbe"`, `"title": "Probe"`), "title must name"},
		{"patternProperties", variant(`"type": "object", `, `"type": "object", "patternProperties": {}, `), `unsupported keyword "patternProperties"`},
		{"minProperties", variant(`"type": "object", `, `"type": "object", "minProperties": 1, `), `unsupported keyword "minProperties"`},
		{"dependentRequired", variant(`"type": "object", `, `"type": "object", "dependentRequired": {}, `), `unsupported keyword "dependentRequired"`},
		{"if then", variant(`"type": "object", `, `"type": "object", "if": {}, `), `unsupported keyword "if"`},
		{"missing discriminator", variant(`"required": ["type", "value"], "properties": {"type": {"const": "probe"}, `, `"required": ["value"], "properties": {`), "missing type discriminator"},
		{"enum discriminator", variant(`{"const": "probe"}`, `{"enum": ["probe"]}`), `unsupported keyword "enum"`},
		{"typed discriminator", variant(`{"const": "probe"}`, `{"const": "probe", "type": "string"}`), `unsupported keyword "type"`},
		{"upper-case discriminator", variant(`{"const": "probe"}`, `{"const": "Probe"}`), "const lower-case name"},
		{"invalid property name", variant(`"value"]`, `"someValue"]`), "required must list every property"},
		{"camel-case property", strings.ReplaceAll(wsVariantFixture(valid), `"value"`, `"someValue"`), "invalid property name"},
		{"property named validate", strings.ReplaceAll(wsVariantFixture(valid), `"value"`, `"validate"`), "duplicate Go name"},
		{"property named message_type", strings.ReplaceAll(wsVariantFixture(valid), `"value"`, `"message_type"`), "duplicate Go name"},
		{"property shadowing MarshalJSON", strings.ReplaceAll(wsVariantFixture(valid), `"value"`, `"marshal_j_s_o_n"`), "duplicate Go name"},
		{"property shadowing UnmarshalJSON", strings.ReplaceAll(wsVariantFixture(valid), `"value"`, `"unmarshal_j_s_o_n"`), "duplicate Go name"},
		{"property shadowing Type", strings.Replace(strings.Replace(wsVariantFixture(valid), `"required": ["type", "value"]`, `"required": ["type", "value", "type_"]`, 1), `"value": {`, `"type_": {"type": "string", "maxLength": 1}, "value": {`, 1), "duplicate Go name"},
		{"colliding property names", wsVariantFixture(strings.Replace(strings.Replace(valid, `"required": ["type", "value"]`, `"required": ["type", "value", "va_lue", "va__lue"]`, 1), `"value": {`, `"va_lue": {"type": "string", "maxLength": 1}, "va__lue": {"type": "string", "maxLength": 1}, "value": {`, 1)), "duplicate Go name"},
		{"no properties", variant(`"properties": {"type": {"const": "probe"}, "value": {"type": "string", "maxLength": 1}}`, `"properties": {}`), "properties must hold"},
		// Root constructs.
		{"wrong schema dialect", strings.Replace(wsVariantFixture(valid), "2020-12", "2019-09", 1), "$schema must be"},
		{"missing schema dialect", strings.Replace(wsVariantFixture(valid), `"$schema": "https://json-schema.org/draft/2020-12/schema", `, "", 1), "$schema must be"},
		{"root type", strings.Replace(wsVariantFixture(valid), `"oneOf"`, `"type": "object", "oneOf"`, 1), `unsupported keyword "type"`},
		{"root defs", strings.Replace(wsVariantFixture(valid), `"oneOf"`, `"$defs": {}, "oneOf"`, 1), `unsupported keyword "$defs"`},
		{"root anyOf", strings.Replace(wsVariantFixture(valid), `"oneOf"`, `"anyOf"`, 1), `unsupported keyword "anyOf"`},
		{"empty oneOf", wsHeader + `]}`, "oneOf must list"},
		{"duplicate title", wsHeader + valid + `, ` + strings.Replace(valid, `"probe"`, `"probe2"`, 1) + `]}`, "duplicate variant title"},
		{"duplicate type const", wsHeader + valid + `, ` + strings.Replace(valid, "ClientProbe", "ServerProbe", 1) + `]}`, "duplicate type const"},
		{"generated identifier collision", wsHeader +
			strings.Replace(strings.ReplaceAll(valid, `"value"`, `"b_c"`), "ClientProbe", "ClientA", 1) + `, ` +
			strings.Replace(strings.Replace(strings.ReplaceAll(valid, `"value"`, `"c"`), "ClientProbe", "ClientAB", 1), `"probe"`, `"probe2"`, 1) + `]}`, "not unique"},
		{"fixed identifier collision", strings.Replace(wsVariantFixture(valid), "ClientProbe", "ClientMessage", 1), "not unique"},
		{"error variant with unknown code", wsVariantFixture(`{"title": "ServerError", "type": "object", "additionalProperties": false, "required": ["type", "code"], "properties": {"type": {"const": "error"}, "code": {"type": "string", "enum": ["no_such_code"]}}}`), "unknown error code"},
		{"error variant without code", wsVariantFixture(`{"title": "ServerError", "type": "object", "additionalProperties": false, "required": ["type"], "properties": {"type": {"const": "error"}}}`), "needs a code field"},
		{"error variant free-text code", wsVariantFixture(`{"title": "ServerError", "type": "object", "additionalProperties": false, "required": ["type", "code"], "properties": {"type": {"const": "error"}, "code": {"type": "string", "maxLength": 9}}}`), "enum of catalog codes"},
		// JSON input bounds (S-07).
		{"duplicate key", strings.Replace(wsVariantFixture(valid), `"type": "object", `, `"type": "object", "type": "object", `, 1), "duplicate JSON key"},
		{"trailing data", wsVariantFixture(valid) + " {}", "trailing data"},
		{"invalid UTF-8", strings.Replace(wsVariantFixture(valid), "ClientProbe", "Client\xffProbe", 1), "not valid UTF-8"},
		{"control character", strings.Replace(wsVariantFixture(valid), `"title"`, `"description": "a\u0007b", "title"`, 1), "control or formatting"},
		{"bidi override", strings.Replace(wsVariantFixture(valid), `"title"`, `"description": "a\u202eb", "title"`, 1), "control or formatting"},
		{"comment terminator", strings.Replace(wsVariantFixture(valid), `"title"`, `"description": "a */ b", "title"`, 1), "contains */"},
		{"long description", strings.Replace(wsVariantFixture(valid), `"title"`, `"description": "`+strings.Repeat("a", 1025)+`", "title"`, 1), "too long"},
		{"too deep", `{"a": [[[[[[[[[1]]]]]]]]]}`, "depth"},
		{"not an object", `[]`, "schema must be an object"},
		{"invalid JSON", `{"oneOf": [}`, "decode JSON"},
		{"oversized", `{"description": "` + strings.Repeat("a", maxCatalogBytes) + `"}`, "exceeds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := generateWS(t, tt.input)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

// The hostile corpus runs in `task attack` via -run Attack; FuzzWSSchema
// explores beyond it with the same bounds.
func TestAttackWSSchemaCorpus(t *testing.T) {
	corpus := []string{
		strings.Repeat("[", 100000),
		strings.Repeat(`{"a":`, 5000) + "1" + strings.Repeat("}", 5000),
		`{"oneOf": ` + strings.Repeat("[", 9) + strings.Repeat("]", 9) + `}`,
		"\xef\xbb\xbf" + wsProbe(`{"type": "string", "maxLength": 1}`),
		wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^(a+)+$` + strings.Repeat("|a", 200) + `"}`),
		wsProbe(`{"type": "string", "maxLength": 1, "pattern": "^a{1000}{1000}$"}`),
		wsProbe(`{"type": "array", "maxItems": 65537, "items": {"type": "string", "maxLength": 1}}`),
		wsProbe(`{"type": "integer", "minimum": -9223372036854775808, "maximum": 9223372036854775807}`),
		wsHeader + strings.Repeat(`{"title": "ClientX", "type": "object", "additionalProperties": false, "required": ["type"], "properties": {"type": {"const": "x"}}},`, 65) + `{}]}`,
		strings.Replace(contractText(t, wsSource), `"auth"`, `"auth", "const": "auth"`, 1),
		strings.Replace(contractText(t, wsSource), `"ServerError"`, `"Server\u200bError"`, 1),
		`{"$schema": "https://json-schema.org/draft/2020-12/schema", "oneOf": [{"title": "ClientA", "type": "object", "additionalProperties": false, "required": ["type", "a"], "properties": {"type": {"const": "a"}, "a": {"type": "string", "maxLength": 1, "description": "*/ export const pwned = 1; /*"}}}]}`,
	}
	for i, input := range corpus {
		if _, err := generateWS(t, input); err == nil {
			t.Fatalf("hostile WS schema %d was accepted", i)
		}
	}
}

func FuzzWSSchema(f *testing.F) {
	f.Add(mustRead(f, wsSource))
	f.Add(wsProbe(`{"type": "string", "maxLength": 8, "pattern": "^[a-z]+$"}`))
	f.Add(wsProbe(`{"type": "array", "maxItems": 3, "items": {"type": "integer", "minimum": 0, "maximum": 1}}`))
	f.Add(`{"a": [[[[[[[[[1]]]]]]]]]}`)
	entries, err := parseErrors(strings.NewReader(mustRead(f, "contracts/errors.yaml")))
	if err != nil {
		f.Fatal(err)
	}
	codes := keySet(entries, func(e errorEntry) string { return e.Code })
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > maxCatalogBytes+1 {
			return
		}
		schema, err := generateWSSchema(strings.NewReader(input), codes)
		if err != nil {
			return
		}
		source, err := renderWSGo(schema)
		if err != nil {
			t.Fatalf("accepted schema renders invalid Go: %v", err)
		}
		if err := typeCheckGo(source); err != nil {
			t.Fatalf("accepted schema renders Go that does not compile: %v", err)
		}
		if err := checkTS(renderWSTS(schema), schema); err != nil {
			t.Fatalf("accepted schema renders invalid TS: %v", err)
		}
	})
}

func mustRead(tb testing.TB, name string) string {
	tb.Helper()
	data, err := fs.ReadFile(os.DirFS("../.."), name)
	if err != nil {
		tb.Fatal(err)
	}
	return string(data)
}

// Cross-engine regression cases. The ECMA-262 results were recorded with
// Node 26 (`new RegExp(pattern, "u").test(input)`); every accepted pattern
// must match exactly the same inputs in Go.
func TestWSPatternCrossEngine(t *testing.T) {
	accepted := []struct {
		pattern string
		js      map[string]bool
	}{
		{`^[^\x00-\x1F\x7F]+$`, map[string]bool{"say hello": true, "a\nb": false, "\x7f": false, "é✓": true, "": false, "tab\tx": false}},
		{`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$`, map[string]bool{"2026-11-23T10:00:00Z": true, "2026-11-23T10:00:00.123456789Z": true, "2026-11-23T10:00:00.Z": false, "2026-11-23T10:00:00Z\n": false}},
		{`^(ab|cd){1,2}$`, map[string]bool{"ab": true, "abcd": true, "abcdab": false, "": false}},
		{`^[\-\]a]+$`, map[string]bool{"-]a": true, "b": false, "]": true}},
		{`^a\.b\{c\}$`, map[string]bool{"a.b{c}": true, "axb{c}": false}},
		{`^\d{2,}\w*$`, map[string]bool{"12": true, "1": false, "12_ab": true, "12-": false}},
		{`^[^\d]$`, map[string]bool{"a": true, "1": false}},
		{`^\x41\t[\x30-\x39]$`, map[string]bool{"A\t5": true, "A\tx": false}},
		{`^a+?b*?$`, map[string]bool{"aab": true, "b": false}},
	}
	for _, tt := range accepted {
		if err := checkWSPattern(tt.pattern); err != nil {
			t.Errorf("portable pattern %q rejected: %v", tt.pattern, err)
			continue
		}
		re := regexp.MustCompile(tt.pattern)
		for input, want := range tt.js {
			if got := re.MatchString(input); got != want {
				t.Errorf("%q on %q: Go %v, ECMA-262 %v", tt.pattern, input, got, want)
			}
		}
	}
	// Valid RE2 that ECMA-262 rejects with the u flag or reads differently
	// without it (\a is "a", \x{61} is 61 x's, [^]a] is "any character, then
	// a]", a{,2} is a literal).
	for _, pattern := range []string{
		`^\a$`, `^\x{61}$`, `^\x6$`, `^[]a]$`, `^[^]a]$`, `^a{,2}$`, `^a{$`, `^]$`, `^}$`, `^\-$`,
		`^\z$`, `^\Q.\E$`, `^\C$`, `^\pL$`, `^\0$`, `^(a)\1$`, `^[\b]$`, `^\cA$`, `^\u` + `0061$`, `^\e$`, `^[[:alpha:]]$`, `^a\`,
	} {
		if err := checkWSPattern(pattern); err == nil {
			t.Errorf("non-portable pattern %q accepted", pattern)
		}
	}
}
