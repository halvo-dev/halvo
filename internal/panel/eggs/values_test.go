package eggs_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/format/formattest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
)

// valuesOf is the smallest limit that takes a body with d.
func valuesOf(t *testing.T, d format.Definition) int {
	t.Helper()
	body, err := json.Marshal(map[string]any{"definition": d})
	if err != nil {
		t.Fatal(err)
	}
	least, most := 0, 4*format.MaxValues
	for least+1 < most {
		half := (least + most) / 2
		if _, err := jsonbody.ParseUpTo(body, half); err == nil {
			most = half
		} else {
			least = half
		}
	}
	return most
}

// The largest egg has less than three quarters of the values that a request
// may have.
//
// Task: TASK-0756 AC-01
func TestLargestDefinitionIsFarBelowTheLimit(t *testing.T) {
	d := formattest.Largest()
	if errs := format.Validate(d); len(errs) > 0 {
		t.Fatalf("not valid: %v", errs)
	}
	if n := valuesOf(t, d); n > format.MaxValues*3/4 {
		t.Errorf("the largest egg has %d values, the limit is %d", n, format.MaxValues)
	}
	text, err := format.Canonical(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, errs, err := format.DecodeJSON(text); err != nil || len(errs) > 0 {
		t.Errorf("decoded: %v, %v", err, errs)
	}
}

// Every way of an egg into the panel takes the largest one.
//
// Task: TASK-0756 AC-01
func TestLargestDefinitionIsTaken(t *testing.T) {
	d := formattest.Largest()
	if n := valuesOf(t, d); n <= jsonbody.MaxValues {
		t.Fatalf("%d values, which every other route takes too", n)
	}
	e := newEnv(t)
	res := e.do(http.MethodPost, "/api/application/eggs", map[string]any{"definition": d})
	var r record
	res.JSON(t, &r)
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	if res := e.do(http.MethodPut, "/api/application/eggs/"+r.ID, map[string]any{"definition": d, "expected_version": r.Version}); res.Status != http.StatusOK {
		t.Errorf("update: %d %s", res.Status, res.Body)
	}
	text, err := format.Canonical(d)
	if err != nil {
		t.Fatal(err)
	}
	p := e.previewOf(e.importContent(string(text)))
	if p.ErrorCount != 0 {
		t.Errorf("import: %+v", p.Issues)
	}
	if res := e.confirm(p.ID, map[string]any{"definition": d}); res.Status != http.StatusCreated {
		t.Errorf("confirm: %d %s", res.Status, res.Body)
	}
}
