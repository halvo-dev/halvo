package export_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

const corpusDir = "../importer/testdata/corpus"

// schemaCheck validates a decoded document against a JSON Schema. It knows
// the keywords the fixtures and the contract's egg schemas use and fails on
// any other, so an unsupported rule is never skipped silently.
type schemaCheck struct {
	t    *testing.T
	root any // resolves $ref
	errs []string
}

var annotations = []string{"$schema", "title", "description", "x-enum-varnames", "format", "$id", "$defs", "x-go-type"}

func (c *schemaCheck) fail(at, f string, a ...any) {
	c.errs = append(c.errs, at+": "+fmt.Sprintf(f, a...))
}

func typeOf(v any) string {
	switch n := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if n == float64(int64(n)) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	}
	return "object"
}

func (c *schemaCheck) check(schema, v any, at string) {
	s, ok := schema.(map[string]any)
	if !ok {
		c.t.Fatalf("%s: the schema is not an object: %v", at, schema)
	}
	str, isStr := v.(string)
	arr, isArr := v.([]any)
	obj, isObj := v.(map[string]any)
	num, isNum := v.(float64)
	limit := func(key string) float64 { return s[key].(float64) } //nolint:forcetypeassert // a schema bound
	for key, rule := range s {
		switch key {
		case "$ref":
			target := c.root
			for _, part := range strings.Split(strings.TrimPrefix(rule.(string), "#/"), "/") { //nolint:forcetypeassert // a schema reference
				target = target.(map[string]any)[part] //nolint:forcetypeassert // a schema path
			}
			c.check(target, v, at)
		case "type":
			allowed, many := rule.([]any)
			if !many {
				allowed = []any{rule}
			}
			got := typeOf(v)
			if !slices.Contains(allowed, any(got)) && (got != "integer" || !slices.Contains(allowed, any("number"))) {
				c.fail(at, "is %s, want %v", got, rule)
			}
		case "enum":
			if !slices.Contains(rule.([]any), v) { //nolint:forcetypeassert // a schema enum
				c.fail(at, "%v is not in %v", v, rule)
			}
		case "oneOf":
			matches := 0
			for _, branch := range rule.([]any) { //nolint:forcetypeassert // schema branches
				sub := &schemaCheck{t: c.t, root: c.root}
				sub.check(branch, v, at)
				if len(sub.errs) == 0 {
					matches++
				}
			}
			if matches != 1 {
				c.fail(at, "matches %d branches of oneOf", matches)
			}
		case "required":
			for _, name := range rule.([]any) { //nolint:forcetypeassert // schema names
				if _, has := obj[name.(string)]; isObj && !has { //nolint:forcetypeassert // a schema name
					c.fail(at, "lacks %v", name)
				}
			}
		case "properties", "additionalProperties":
			// Checked with the object below.
		case "propertyNames":
			for name := range obj {
				c.check(rule, name, at+"/"+name+" (name)")
			}
		case "items":
			for i, e := range arr {
				c.check(rule, e, fmt.Sprintf("%s/%d", at, i))
			}
		case "uniqueItems":
			seen := map[string]bool{}
			for _, e := range arr {
				b, _ := json.Marshal(e)
				if seen[string(b)] {
					c.fail(at, "has a duplicate")
				}
				seen[string(b)] = true
			}
		case "pattern":
			if isStr && !regexp.MustCompile(rule.(string)).MatchString(str) { //nolint:forcetypeassert // a schema pattern
				c.fail(at, "%q does not match %v", str, rule)
			}
		case "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties", "minimum", "maximum":
			n, applies := 0.0, false
			switch {
			case strings.HasSuffix(key, "Length"):
				n, applies = float64(utf8.RuneCountInString(str)), isStr
			case strings.HasSuffix(key, "Items"):
				n, applies = float64(len(arr)), isArr
			case strings.HasSuffix(key, "Properties"):
				n, applies = float64(len(obj)), isObj
			default:
				n, applies = num, isNum
			}
			if applies && ((strings.HasPrefix(key, "min") && n < limit(key)) || (strings.HasPrefix(key, "max") && n > limit(key))) {
				c.fail(at, "%v breaks %s %v", n, key, rule)
			}
		default:
			if !slices.Contains(annotations, key) {
				c.t.Fatalf("%s: the test validator does not know %q", at, key)
			}
		}
	}
	if !isObj {
		return
	}
	props, _ := s["properties"].(map[string]any)
	for name, value := range obj {
		sub, known := props[name]
		if extra, has := s["additionalProperties"]; !known && has {
			if closed, isBool := extra.(bool); isBool {
				if !closed {
					c.fail(at, "has the unknown member %q", name)
				}
				continue
			}
			sub, known = extra, true
		}
		if known {
			c.check(sub, value, at+"/"+name)
		}
	}
}

func violations(t *testing.T, root, schema, doc any) []string {
	t.Helper()
	c := &schemaCheck{t: t, root: root}
	c.check(schema, doc, "")
	return c.errs
}

// decode reads JSON or YAML into the types of encoding/json.
func decode(t *testing.T, data []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err == nil {
		return v
	}
	if err := yaml.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	v = nil
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func read(t *testing.T, parts ...string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(parts...)) //nolint:gosec // repository fixtures
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func corpusFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(corpusDir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if ext := filepath.Ext(e.Name()); ext == ".json" || ext == ".yaml" {
			out = append(out, e.Name())
		}
	}
	return out
}

// The fixtures describe upstream, not Halvo: every PTDL_v2 and PLCN_v3 file
// of the community corpus is valid, and a file of the other format is not.
//
// Task: TASK-0569 AC-01
func TestUpstreamSchemas(t *testing.T) {
	schemas := map[string]any{
		importer.FormatPTDLv2: decode(t, read(t, "testdata", "ptdl_v2.schema.json")),
		importer.FormatPLCNv3: decode(t, read(t, "testdata", "plcn_v3.schema.json")),
	}
	seen := map[string]int{}
	for _, name := range corpusFiles(t) {
		doc, _ := decode(t, read(t, corpusDir, name)).(map[string]any)
		meta, _ := doc["meta"].(map[string]any)
		version, _ := meta["version"].(string)
		schema, ok := schemas[version]
		if !ok {
			continue
		}
		seen[version]++
		if errs := violations(t, schema, schema, doc); len(errs) > 0 {
			t.Errorf("%s: %v", name, errs)
		}
		for other, schema := range schemas {
			if other != version && len(violations(t, schema, schema, doc)) == 0 {
				t.Errorf("%s passes the schema of %s", name, other)
			}
		}
	}
	if seen[importer.FormatPTDLv2] < 25 || seen[importer.FormatPLCNv3] < 10 {
		t.Errorf("corpus coverage: %v", seen)
	}
}
