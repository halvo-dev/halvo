package activity

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/shared/ids"
)

// sampleProperties fills every catalog key of d with a valid value at the
// catalog bound, so a struct field narrower than the catalog would show.
func sampleProperties(d genactivity.Definition) map[string]any {
	out := map[string]any{}
	for key, p := range d.Properties {
		switch p.Type {
		case "string":
			if len(p.Values) > 0 {
				out[key] = p.Values[len(p.Values)-1]
			} else {
				out[key] = strings.Repeat("a", p.MaxLen)
			}
		case "int":
			out[key] = int64(7)
		case "bool":
			out[key] = true
		case "id":
			out[key] = ids.New(ids.Prefix(p.Prefix))
		case "string_list":
			list := make([]any, p.MaxItems)
			for i := range list {
				list[i] = strings.Repeat("b", p.MaxLen)
			}
			out[key] = list
		}
	}
	return out
}

func jsonValue(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TASK-0138 finding: every key of every catalog event survives the typed
// decode into openapi.ActivityProperties that all three reads use; before
// the fix server:crashed lost restart_decision and server:file.pull its host,
// path and directory.
func TestPropertiesKeepEveryCatalogKey(t *testing.T) {
	for _, name := range genactivity.All() {
		d, _ := genactivity.Describe(name)
		if d.TestOnly {
			continue
		}
		want := sampleProperties(d)
		if err := genactivity.ValidateProperties(name, want); err != nil {
			t.Fatalf("%s: sample is not a valid event: %v", name, err)
		}
		raw, err := genactivity.CanonicalJSON(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := row{Properties: raw}.properties()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if g, w := jsonValue(t, got), jsonValue(t, want); !reflect.DeepEqual(g, w) {
			t.Errorf("%s: read properties\n got %v\nwant %v", name, g, w)
		}
	}
}
