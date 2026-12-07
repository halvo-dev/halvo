package recovery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/backup"
)

// walkSchema visits every schema node below root.
func walkSchema(node any, visit func(map[string]any)) {
	switch x := node.(type) {
	case map[string]any:
		visit(x)
		for _, child := range x {
			walkSchema(child, visit)
		}
	case []any:
		for _, child := range x {
			walkSchema(child, visit)
		}
	}
}

// SPEC-0006 D117: JSON Schema applies enum and const to null as well, so a
// nullable member with an enum must list null, or an independent reader
// rejects every native egg.
// AC: SPEC-0006 AC-63
// Task: TASK-0415 AC-01
func TestProfileSchemasListNullInNullableEnums(t *testing.T) {
	for _, source := range []string{backup.PanelProfileSchema, backup.PanelProfileContentSchema} {
		var root any
		if err := json.Unmarshal([]byte(source), &root); err != nil {
			t.Fatal(err)
		}
		walkSchema(root, func(n map[string]any) {
			e, ok := n["enum"].([]any)
			if !ok || !slices.Contains(schemaTypes(n), "null") {
				return
			}
			if !slices.Contains(e, any(nil)) {
				t.Errorf("nullable enum without null: %v", e)
			}
		})
	}
}

// The runtime validator applies const and enum before the null shortcut.
// AC: SPEC-0006 AC-63
// Task: TASK-0415 AC-01
func TestProfileValidatorNullableEnumConformance(t *testing.T) {
	var s fileSchema
	for _, c := range []struct {
		schema string
		value  any
		ok     bool
	}{
		{`{"type":["string","null"],"enum":["a"]}`, nil, false},
		{`{"type":["string","null"],"enum":["a",null]}`, nil, true},
		{`{"type":["string","null"],"enum":["a",null]}`, "a", true},
		{`{"type":["string","null"],"enum":["a",null]}`, "b", false},
		{`{"type":["string","null"],"const":"a"}`, nil, false},
		{`{"type":["integer","null"],"enum":[1,null]}`, json.Number("1"), true},
		{`{"type":["integer","null"],"enum":[1,null]}`, json.Number("2"), false},
		{`{"type":["boolean","null"],"enum":[true]}`, false, false},
		{`{"type":"string","enum":["a"]}`, nil, false},
	} {
		var schema map[string]any
		if err := json.Unmarshal([]byte(c.schema), &schema); err != nil {
			t.Fatal(err)
		}
		if err := s.value(schema, c.value); (err == nil) != c.ok {
			t.Errorf("%s with %v: %v", c.schema, c.value, err)
		}
	}
}

// Every panel-profile-content fixture, including the native egg (null
// source_format) and each supported import format, gets the verdict the
// fixture file declares from the runtime validator as well.
// AC: SPEC-0006 AC-63
// Task: TASK-0415 AC-01
func TestProfileContentFixturesAgreeWithRuntimeValidator(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "backup", "schema-fixtures.v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name   string          `json:"name"`
		Schema string          `json:"schema"`
		Valid  bool            `json:"valid"`
		Value  json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	formats := map[string]bool{}
	for _, f := range fixtures {
		if f.Schema != "panel-profile-content" {
			continue
		}
		if err := CheckProfileContent(f.Value); (err == nil) != f.Valid {
			t.Errorf("%s: valid=%v, got %v", f.Name, f.Valid, err)
		}
		var v struct {
			Eggs []struct {
				SourceFormat *string `json:"source_format"`
			} `json:"eggs"`
		}
		if f.Valid && json.Unmarshal(f.Value, &v) == nil {
			for _, e := range v.Eggs {
				key := "null"
				if e.SourceFormat != nil {
					key = *e.SourceFormat
				}
				formats[key] = true
			}
		}
	}
	for _, want := range []string{"null", "PTDL_v1", "PTDL_v2", "PLCN_v1", "PLCN_v2", "PLCN_v3", "halvo.egg/v1"} {
		if !formats[want] {
			t.Errorf("no accepting fixture with source_format %s", want)
		}
	}
}
