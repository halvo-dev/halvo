package eggs_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// An egg from before the rule for ini keys can be read and edited, but no other
// edit can take such a key.
//
// Task: TASK-0566 AC-02
func TestStoredKeyStaysEditable(t *testing.T) {
	e := newEnv(t)
	var r record
	e.confirm(e.previewOf(e.importContent(sourceEgg("Old", "P"))).ID, nil).JSON(t, &r)
	d := e.definition(r.Definition)
	d.ConfigFiles = []format.ConfigFile{{Path: "a.ini", Parser: "ini", Create: true, Edits: []format.ConfigEdit{{Key: "a.b.c", Value: "1", Type: "auto"}}}}
	stored, err := format.Canonical(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.p.Pool.Exec(context.Background(), "UPDATE eggs.eggs SET definition = $2 WHERE id = $1", r.ID, stored); err != nil {
		t.Fatal(err)
	}
	path := "/api/application/eggs/" + r.ID
	res := e.do(http.MethodGet, path, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("read: %d %s", res.Status, res.Body)
	}
	update := func(version int, key string) int {
		t.Helper()
		d.Description, d.ConfigFiles[0].Edits[0].Key = "changed", key
		return e.do(http.MethodPut, path, map[string]any{"expected_version": version, "definition": eggBody(d)}).Status
	}
	if got := update(r.Version, "a.b.d"); got != http.StatusUnprocessableEntity {
		t.Errorf("another key: %d", got)
	}
	if got := update(r.Version+1, "a.b.c"); got != http.StatusUnprocessableEntity {
		t.Errorf("another version: %d", got)
	}
	if got := update(r.Version, "a.b.c"); got != http.StatusOK {
		t.Errorf("the stored key: %d", got)
	}
}

// An egg from before the limit of one pattern can be read and edited; a new
// pattern beyond the limit is refused.
//
// Task: TASK-0662 AC-02
func TestStoredPatternStaysEditable(t *testing.T) {
	e := newEnv(t)
	var r record
	e.confirm(e.previewOf(e.importContent(sourceEgg("Old", "P"))).ID, nil).JSON(t, &r)
	d := e.definition(r.Definition)
	large := strings.Repeat("x{0,1000}", 7)
	d.Started.Regexes, d.Variables[0].Rules.Patterns = []string{large}, []string{large}
	stored, err := format.Canonical(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.p.Pool.Exec(context.Background(), "UPDATE eggs.eggs SET definition = $2 WHERE id = $1", r.ID, stored); err != nil {
		t.Fatal(err)
	}
	path := "/api/application/eggs/" + r.ID
	if res := e.do(http.MethodGet, path, nil); res.Status != http.StatusOK {
		t.Fatalf("read: %d %s", res.Status, res.Body)
	}
	update := func(pattern string) int {
		t.Helper()
		d.Description, d.Started.Regexes = "changed", []string{pattern}
		return e.do(http.MethodPut, path, map[string]any{"expected_version": r.Version, "definition": eggBody(d)}).Status
	}
	if got := update(large + "y"); got != http.StatusUnprocessableEntity {
		t.Errorf("another pattern beyond the limit: %d", got)
	}
	if got := update(large); got != http.StatusOK {
		t.Errorf("the stored pattern: %d", got)
	}
}
