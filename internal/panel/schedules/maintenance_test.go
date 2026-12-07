package schedules_test

import (
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// SPEC-0014 D70, AC-03 (TASK-0183): while the server's node is in
// maintenance mode a manual run is refused with 409 node_maintenance (no run
// row), and a step of a run that is already queued fails with
// node_maintenance without creating its command; turned off, the next run
// starts its step.
func TestScheduleRunsInNodeMaintenance(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{power(1, "restart", 0, false)})
	queued := w.run(v)
	w.exec(`UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1`, w.d.NodeID)
	res := w.request(w.cookie, "POST", "/"+v.ID+"/execute", nil)
	if res.Status != 409 || res.Code() != string(apierrors.NodeMaintenance) {
		t.Fatalf("execute in maintenance: %d %s", res.Status, res.Body)
	}
	w.advance(queued.ID)
	if w.step(queued.ID, 1) != "failed" || w.state(queued.ID) != "failed" {
		t.Fatalf("queued step in maintenance: step %s, run %s", w.step(queued.ID, 1), w.state(queued.ID))
	}
	if code := w.text(`SELECT coalesce(error_code, '') FROM schedules.run_steps WHERE run_id = $1 AND sequence = 1`, queued.ID); code != string(apierrors.NodeMaintenance) {
		t.Fatalf("step error %q, want node_maintenance", code)
	}
	if n := w.count(`SELECT count(*) FROM servers.commands WHERE id = $1`, w.effect(queued.ID, 1)); n != 0 {
		t.Fatal("a step in maintenance created its command")
	}
	w.exec(`UPDATE infra.nodes SET maintenance_mode = false WHERE id = $1`, w.d.NodeID)
	_, err := w.s.Execute(w.t.Context(), w.sub, w.server, v.ID)
	if problem.CodeOf(err) == apierrors.NodeMaintenance {
		t.Fatalf("execute after maintenance: %v", err)
	}
}
