package servers_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// A server whose stored value is beyond the bound of the check keeps it and
// its generation, whatever is refused around it: new values, a new pattern of
// its egg. Changes that have nothing to do with the value still pass.
//
// Task: TASK-0702 AC-01, AC-03
func TestStoredValueSurvivesTheBound(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	costly := "^" + strings.Repeat("x{0,1000}", 6)
	def := startupEgg()
	def.Variables = append(def.Variables, format.Variable{EnvName: "LONG", Name: "Long", Default: "x", UserAccess: "write",
		Rules: format.Rules{Type: "string", Patterns: []string{costly}, Values: []string{}}})
	egg := w.p.CreateEgg(w.root, def).ID
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg, "skip_install": true})
	long := strings.Repeat("x", format.MaxValueBytes)
	w.exec("UPDATE servers.server_variables SET value = $2 WHERE server_id = $1 AND env_name = 'LONG'", srv, long)
	w.exec("UPDATE servers.servers SET runtime_state = 'running', observed_generation = generation WHERE id = $1", srv)

	client := func(vars map[string]string) (int, string) {
		res := w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, "/startup"), map[string]any{"variables": vars})
		return res.Status, string(res.Body)
	}
	putEgg := func(version int, def format.Definition) (int, string) {
		res := w.do(w.admin, http.MethodPut, "/api/application/eggs/"+egg, map[string]any{"expected_version": version, "definition": def})
		return res.Status, string(res.Body)
	}
	check := func(what string, status int, body string, want int, text string, generations int64, gen int64) {
		t.Helper()
		if status != want || !strings.Contains(body, text) {
			t.Fatalf("%s: %d %s, want %d with %q", what, status, body, want, text)
		}
		if got := w.gen(srv); got != gen+generations {
			t.Fatalf("%s: generation %d, want %d", what, got, gen+generations)
		}
		if v := w.text("SELECT value FROM servers.server_variables WHERE server_id = $1 AND env_name = 'LONG'", srv); v == nil || *v != long {
			t.Fatalf("%s: the stored value changed", what)
		}
	}

	gen := w.gen(srv)
	status, body := client(map[string]string{"LONG": long[1:]})
	check("a new value beyond the bound", status, body, http.StatusUnprocessableEntity, `"/variables/LONG"`, 0, gen)
	res := w.create(map[string]any{"egg": "egg_id", "egg_id": egg, "skip_install": true, "limits": limits(1024, 100, 1024), "variables": []map[string]any{{"env_name": "LONG", "value": long}}})
	check("a new server", res.Status, string(res.Body), http.StatusUnprocessableEntity, "variable LONG is too long", 0, gen)
	withPatterns := func(patterns ...string) format.Definition {
		d := def.Clone()
		d.Variables[len(d.Variables)-1].Rules.Patterns = patterns
		return d
	}
	status, body = putEgg(1, withPatterns(costly+"a?", costly+"b?", costly+"c?"))
	check("new patterns beyond the bound of the egg's servers", status, body, http.StatusUnprocessableEntity, "egg_update_incompatible", 0, gen)
	status, body = putEgg(1, withPatterns(costly+"a?"))
	check("a new pattern within it", status, body, http.StatusOK, "", 1, gen)

	gen = w.gen(srv)
	status, body = client(map[string]string{"LONG": long, "MOTD": "changed"})
	check("another variable", status, body, http.StatusOK, "", 1, gen)
	full := map[string]any{"expected_generation": w.gen(srv), "variables": map[string]string{"MOTD": "again"}}
	res = w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"), full)
	check("another variable by an admin", res.Status, string(res.Body), http.StatusOK, "", 2, gen)
}
