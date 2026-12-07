package activity_test

import (
	"net/http"
	"reflect"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
)

// TASK-0138 finding: properties the catalog records come back unchanged from
// the server and admin activity APIs (server:crashed restart_decision,
// SPEC-0014 D63; server:file.pull host, path, directory). Before the fix the
// typed read dropped every key ActivityProperties did not list.
func TestActivityPropertiesRoundTrip(t *testing.T) {
	w := newVisWorld(t)
	node := genactivity.Actor{Kind: genactivity.NodeActor, ID: w.nodeID}
	crashed := props(t, genactivity.ServerCrashedProperties{ExitCode: 137, ExitReason: "oom_killed", BufferedLineCount: 3, RestartDecision: "crash_locked"})
	pull := props(t, genactivity.ServerFilePullProperties{Host: "downloads.example.org", Path: "/files/plugin.jar", Directory: "/plugins"})
	w.record(
		genactivity.Event{Name: genactivity.ServerCrashed, Actor: node, ServerID: w.srv, ReportedByNode: true, Properties: crashed},
		genactivity.Event{Name: genactivity.ServerFilePull, Actor: node, ServerID: w.srv, ReportedByNode: true, Properties: pull},
	)
	want := map[string]map[string]any{
		"server:crashed":   {"exit_code": float64(137), "exit_reason": "oom_killed", "buffered_line_count": float64(3), "restart_decision": "crash_locked"},
		"server:file.pull": {"host": "downloads.example.org", "path": "/files/plugin.jar", "directory": "/plugins"},
	}
	for _, read := range []struct{ cookie, path string }{
		{w.ownerCk, "/api/client/servers/" + w.srv + "/activity"},
		{w.rootCk, "/api/application/activity?server_id=" + w.srv},
	} {
		l, _ := w.get(read.cookie, read.path, http.StatusOK)
		seen := 0
		for _, e := range l.Data {
			if p, ok := want[e.Event]; ok {
				seen++
				if !reflect.DeepEqual(e.Properties, p) {
					t.Errorf("%s %s properties %v, want %v", read.path, e.Event, e.Properties, p)
				}
			}
		}
		if seen != len(want) {
			t.Fatalf("%s: saw %d of %d events: %s", read.path, seen, len(want), events(l))
		}
	}
}
