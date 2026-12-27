package schedules_test

import (
	"fmt"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

// A server that stays in starting after its start is done counts as online: a
// run "only when online" starts, and a scheduled console command is sent. While
// a start or restart is open, it does not.
//
// Task: TASK-0667 AC-02, SPEC-0007 D81
func TestStartingServerCountsAsOnline(t *testing.T) {
	w := setup(t)
	saved := map[bool]string{}
	for _, only := range []bool{true, false} {
		v := w.save("@daily", []any{command(1, "list", 0, false)})
		if res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"only_when_online": only, "active": false}); res.Status != 200 {
			t.Fatal(string(res.Body))
		}
		saved[only] = v.ID
	}
	for _, tc := range []struct {
		runtime, action, status string // the server and its last command
		online                  bool
	}{
		{"running", "start", "succeeded", true},
		{"starting", "start", "succeeded", true},
		{"starting", "restart", "failed", true},
		{"starting", "stop", "pending", true},
		{"starting", "start", "pending", false},
		{"starting", "start", "sent", false},
		{"starting", "start", "accepted", false},
		{"starting", "restart", "accepted", false},
		{"stopping", "stop", "accepted", false},
		{"offline", "stop", "succeeded", false},
		{"unknown", "start", "succeeded", false},
	} {
		t.Run(fmt.Sprintf("%s, %s %s", tc.runtime, tc.action, tc.status), func(t *testing.T) {
			w.exec(`UPDATE servers.servers SET runtime_state=$2 WHERE id=$1`, w.server, tc.runtime)
			var code *string
			if tc.status == "failed" {
				code = new("server_busy")
			}
			w.exec(`INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, error_code, expires_at, created_at) VALUES ($1,$2,$3,$4,1,$5,$6,$7,$8)`,
				ids.New(ids.Command), w.server, w.d.NodeID, tc.action, tc.status, code, w.p.Clock.Now().Add(time.Hour), w.p.Clock.Now())
			for only, id := range saved {
				r, err := w.s.Execute(t.Context(), w.sub, w.server, id)
				if err != nil {
					t.Fatal(err)
				}
				w.advance(r.ID)
				got := fmt.Sprint(w.state(r.ID), " ", w.step(r.ID, 1), " ", w.stepCode(r.ID, 1))
				want := "running running "
				if !tc.online {
					want = map[bool]string{true: "skipped_offline skipped ", false: "failed failed server_not_running"}[only]
				}
				if got != want {
					t.Errorf("only when online %v: %q, want %q", only, got, want)
				}
				if w.state(r.ID) == "running" {
					w.result(w.effect(r.ID, 1), "", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN)
					w.advance(r.ID)
				}
			}
			w.settle()
		})
	}
}

// A node of the previous release refuses the command; the step fails with its
// code.
//
// Task: TASK-0667 AC-02, SPEC-0007 D81
func TestStartingServerOnAnOlderNode(t *testing.T) {
	w := setup(t)
	w.exec(`UPDATE servers.servers SET runtime_state='starting' WHERE id=$1`, w.server)
	r := w.run(w.save("@daily", []any{command(1, "list", 0, false)}))
	w.advance(r.ID)
	// The panel sends the command; the refusal comes from the node.
	if got := fmt.Sprint(w.step(r.ID, 1), " ", w.stepCode(r.ID, 1)); got != "running " {
		t.Fatalf("step before the answer of the node: %q", got)
	}
	w.result(w.effect(r.ID, 1), "server_not_running", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN)
	w.advance(r.ID)
	if got := fmt.Sprint(w.state(r.ID), " ", w.stepCode(r.ID, 1)); got != "failed server_not_running" {
		t.Fatal(got)
	}
}
