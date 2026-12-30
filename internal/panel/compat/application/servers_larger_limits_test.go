package application_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Billing modules ask for servers above 64 GiB: up to 1 TiB of memory is taken,
// more is an error at the field, and more than a node has is refused as before.
// Any swap is taken and has no effect (SPEC-0016 D32).
//
// Task: TASK-0745 AC-01
func TestServerLimitsUpTo1TiB(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := withoutServersYet(t, d)
		const tib = 1 << 20
		w.memory(0, 2*tib)
		create := func(memory, swap int) map[string]any {
			return w.request("A30/create", map[string]any{"limits": map[string]any{"memory": memory, "swap": swap, "disk": 256, "io": 500, "cpu": 50}})
		}
		build := func(memory, swap int) map[string]any {
			return map[string]any{"allocation": 1, "limits": map[string]any{"memory": memory, "swap": swap}, "feature_limits": map[string]any{"databases": 2, "backups": 3}}
		}
		before := w.state()
		const invalid, exception = http.StatusUnprocessableEntity, "ValidationException"
		refused(t, w.call("A30", http.MethodPost, "/servers", create(tib+1, 0)), invalid, exception, "limits.memory")
		if w.state() != before {
			t.Error("a refused create left something behind")
		}

		answer(t, w.call("A30", http.MethodPost, "/servers", create(131072, tib)), http.StatusCreated)
		server := w.created("Alpha")
		has(t, w.serverRow(server), map[string]any{"memory_mib": 131072, "swap_mib": 0})
		w.exec(`UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', install_state = 'succeeded' WHERE id = $1`, w.servers[server])
		w.exec(`UPDATE servers.commands SET status = 'succeeded' WHERE server_id = $1`, w.servers[server])
		answer(t, w.call("A28", http.MethodPatch, "/servers/1/build", build(tib, 65537)), http.StatusOK)
		w.finish(server, "")
		has(t, w.serverRow(server), map[string]any{"memory_mib": "1.048576e+06", "swap_mib": 0})

		before = w.state()
		refused(t, w.call("A28", http.MethodPatch, "/servers/1/build", build(tib+1, 0)), invalid, exception, "limits.memory")
		// Less than half of the node is left.
		more := create(tib, 0)
		more["external_id"], more["allocation"] = nil, map[string]any{"default": 9}
		if res := w.call("A30", http.MethodPost, "/servers", more); res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"node_capacity_exceeded"`) {
			t.Errorf("more than the node has: %d %s", res.Code, res.Body)
		}
		if w.state() != before {
			t.Error("a refused request left something behind")
		}
	})
}

// The answer for a node that does not know the larger limits says so, and
// nothing is stored.
//
// Task: TASK-0745 AC-02
func TestLargerLimitsNeedACurrentNode(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		w.memory(0, 1<<20)
		w.exec(`UPDATE infra.nodes SET contract_version = 'v1.12'`)
		before := w.state()
		limits := map[string]any{"memory": 65537, "swap": 0, "disk": 256, "io": 500, "cpu": 50}
		for name, res := range map[string]*httptest.ResponseRecorder{
			"build":  w.call("A28", http.MethodPatch, "/servers/1/build", map[string]any{"allocation": 1, "limits": limits, "feature_limits": map[string]any{"databases": 2, "backups": 3}}),
			"create": w.call("A30", http.MethodPost, "/servers", w.request("A30/create", map[string]any{"external_id": nil, "allocation": map[string]any{"default": 9}, "limits": limits})),
		} {
			if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"feature_unavailable"`) || !strings.Contains(res.Body.String(), "Update the node") {
				t.Errorf("%s: %d %s", name, res.Code, res.Body)
			}
		}
		if w.state() != before {
			t.Error("a refused request left something behind")
		}
	})
}

// memory gives a node that much memory.
func (w *world) memory(node int, mib uint64) {
	w.t.Helper()
	w.daemons[node].SystemInfo = paneltest.System()
	w.daemons[node].SystemInfo.MemoryBytes = mib << 20
	w.daemons[node].MustHello(w.t)
}
