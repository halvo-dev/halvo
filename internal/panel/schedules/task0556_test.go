package schedules_test

import (
	"fmt"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

// eggTimeouts sets the stop and the start timeout of the server's egg.
func (w *world) eggTimeouts(stop, start int) {
	w.t.Helper()
	w.exec(`UPDATE eggs.eggs SET definition=definition||jsonb_build_object('stop_timeout_seconds',$2::int,'startup_timeout_seconds',$3::int) WHERE id=(SELECT egg_id FROM servers.servers WHERE id=$1)`, w.server, stop, start)
}

// settle ends every command and backup of the server that is still open.
func (w *world) settle() {
	w.t.Helper()
	w.exec(`UPDATE servers.commands SET status='succeeded' WHERE server_id=$1 AND status IN ('pending','sent','accepted')`, w.server)
	w.exec(`UPDATE backups.backups SET state='failed',error_code='backup_failed' WHERE server_id=$1 AND state IN ('pending','running')`, w.server)
}

// A power step has the timeouts of the egg that apply to it plus 5 minutes, at
// least 10 minutes; the other steps have 10 minutes. That is the same for the
// first step of a run and for a later one.
//
// Task: TASK-0556 AC-01, SPEC-0007 D81
func TestStepBound(t *testing.T) {
	w := setup(t)
	w.exec(`INSERT INTO backups.targets(id,name,kind,is_default,created_at) VALUES($1,'local','node_local',true,$2)`, ids.New(ids.BackupTarget), w.p.Clock.Now())
	of := func(action string) func(int) any {
		return func(seq int) any { return power(seq, action, 0, true) }
	}
	for _, tc := range []struct {
		name        string
		stop, start int
		step        func(seq int) any
		want        time.Duration
	}{
		{"restart", 600, 420, of("restart"), 22 * time.Minute},
		{"stop", 600, 420, of("stop"), 15 * time.Minute},
		{"start", 600, 420, of("start"), 12 * time.Minute},
		{"kill", 600, 420, of("kill"), 10 * time.Minute},
		{"short restart", 60, 60, of("restart"), 10 * time.Minute},
		{"command", 600, 420, func(seq int) any { return command(seq, "say hi", 0, true) }, 10 * time.Minute},
		{"backup", 600, 420, func(seq int) any { return backup(seq, true) }, 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := w.save("@daily", []any{tc.step(1), tc.step(2)})
			w.eggTimeouts(tc.stop, tc.start)
			w.exec(`UPDATE infra.nodes SET last_seen_at=$2 WHERE id=$1`, w.d.NodeID, w.p.Clock.Now()) // still online
			r := w.run(v)
			wantBound := func(seq int) {
				t.Helper()
				var bound time.Duration
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT deadline-ready_at FROM schedules.run_steps WHERE run_id=$1 AND sequence=$2`, r.ID, seq).Scan(&bound); err != nil {
					t.Fatal(err)
				}
				if bound != tc.want {
					t.Errorf("step %d has %s, want %s", seq, bound, tc.want)
				}
			}
			wantBound(1)
			w.advance(r.ID) // sent; nobody answers
			w.p.Clock.Advance(tc.want - time.Second)
			w.advance(r.ID)
			if got := w.step(r.ID, 1); got != "running" {
				t.Fatalf("a second before the deadline: %s %s", got, w.stepCode(r.ID, 1))
			}
			w.p.Clock.Advance(time.Second)
			w.advance(r.ID)
			if got := w.step(r.ID, 1); got != "timed_out" {
				t.Fatalf("at the deadline: %s %s", got, w.stepCode(r.ID, 1))
			}
			wantBound(2)
			w.settle()
		})
	}
}

// A restart that uses the whole stop timeout of an imported egg succeeds, and
// the run goes on with the next step.
//
// Task: TASK-0556 AC-01, SPEC-0007 D81
func TestSlowRestartStepSucceeds(t *testing.T) {
	w := setup(t)
	w.eggTimeouts(600, 300)
	v := w.save("@daily", []any{power(1, "restart", 0, false), power(2, "stop", 0, false)})
	r := w.run(v)
	w.advance(r.ID)
	effect := w.effect(r.ID, 1)
	w.p.Clock.Advance(601 * time.Second)
	w.advance(r.ID)
	w.result(effect, "", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNSPECIFIED)
	w.advance(r.ID)
	if got := fmt.Sprint(w.step(r.ID, 1), " ", w.step(r.ID, 2), " ", w.state(r.ID)); got != "succeeded waiting waiting" {
		t.Fatal(got)
	}
}
