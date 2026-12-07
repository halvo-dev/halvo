package schedules

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
)

// SPEC-0008 D6 (TASK-0072): the schedules module records its catalog
// events through the Recorder in the change's transaction. A nil Recorder
// records nothing.

func scheduleSubject(id string) genactivity.Subject {
	return genactivity.Subject{Type: "schedule", ID: id}
}

// record records a server-scope event of server by sub (a zero sub is the
// system: dispatch and run execution).
func (s *Service) record(ctx context.Context, tx pgx.Tx, sub authz.Subject, server string, name genactivity.Name, props map[string]any, subjects ...genactivity.Subject) error {
	if s.Recorder == nil {
		return nil
	}
	var owner string
	if sub.Authenticated() {
		if err := tx.QueryRow(ctx, `SELECT owner_id FROM servers.servers WHERE id=$1`, server).Scan(&owner); err != nil {
			return err
		}
	}
	base, err := activity.ServerOrigin(ctx, tx, sub, server, owner)
	if err != nil {
		return err
	}
	return s.Recorder.Record(ctx, tx, activity.With(base, name, props, subjects...))
}

// recordTask records a server:task.* event of task t of schedule.
func (s *Service) recordTask(ctx context.Context, tx pgx.Tx, sub authz.Subject, server, schedule string, name genactivity.Name, t Task, changed []string) error {
	p := map[string]any{"action": t.Action, "sequence": int64(t.Sequence)}
	if name == genactivity.ServerTaskUpdate {
		p["changed"] = changed
	}
	return s.record(ctx, tx, sub, server, name, p, scheduleSubject(schedule), genactivity.Subject{Type: "task", ID: t.ID})
}

// recordRun records server:schedule.run for a run that reached its
// terminal state (D5): the run, its kind and state and the number of
// failed steps.
func (s *Service) recordRun(ctx context.Context, tx pgx.Tx, server, schedule, run, kind, state string) error {
	if s.Recorder == nil {
		return nil
	}
	var failed int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM schedules.run_steps WHERE run_id=$1 AND state IN ('failed','uncertain','timed_out')`, run).Scan(&failed); err != nil {
		return err
	}
	return s.record(ctx, tx, authz.Subject{}, server, genactivity.ServerScheduleRun,
		map[string]any{"run_id": run, "kind": kind, "state": state, "failed_steps": failed}, scheduleSubject(schedule))
}

// scheduleChanged names the schedule fields next changes against cur (D3).
func scheduleChanged(cur, next Schedule) []string {
	return activity.Changed(activity.Field("name", cur.Name != next.Name), activity.Field("cron", cur.Cron != next.Cron),
		activity.Field("timezone", cur.Timezone != next.Timezone), activity.Field("active", cur.Active != next.Active),
		activity.Field("only_when_online", cur.OnlyOnline != next.OnlyOnline),
		activity.Field("tasks", !slices.EqualFunc(cur.Tasks, next.Tasks, sameTask)))
}

func sameTask(a, b Task) bool {
	return a.ID == b.ID && a.Sequence == b.Sequence && a.Action == b.Action && string(a.Payload) == string(b.Payload) &&
		a.Offset == b.Offset && a.Continue == b.Continue
}

// taskChanged names the task fields next changes against cur (D3).
func taskChanged(cur, next Task) []string {
	return activity.Changed(activity.Field("sequence", cur.Sequence != next.Sequence), activity.Field("action", cur.Action != next.Action),
		activity.Field("payload", string(cur.Payload) != string(next.Payload)), activity.Field("offset_seconds", cur.Offset != next.Offset),
		activity.Field("continue_on_failure", cur.Continue != next.Continue))
}
