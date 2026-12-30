package schedules_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
)

// All tasks of a schedule have at most 1 MiB. One that has more from before
// runs, can be changed as long as it does not grow, and can be deleted.
//
// Task: TASK-0733 AC-02 (S-07)
func TestAttackPayloadsOfAScheduleAreBounded(t *testing.T) {
	w := setup(t)
	patterns := func(n int) jsonbody.Object {
		var list []any
		for range n {
			list = append(list, strings.Repeat("<", 512))
		}
		return jsonbody.Object{"backup": jsonbody.Object{"ignored": list}}
	}
	parse := func(v any) jsonbody.Object {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out, err := jsonbody.Parse(body)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	refused := func(what, pointer string, err error) {
		t.Helper()
		var p *problem.Error
		if problem.CodeOf(err) != apierrors.ValidationFailed || !errors.As(err, &p) || len(p.Fields) != 1 || p.Fields[0].Pointer != pointer {
			t.Errorf("%s: %v", what, err)
		}
	}
	stored := func() int {
		return w.count(`SELECT coalesce(sum(octet_length(payload::text)), 0)::int FROM schedules.tasks`)
	}

	// Two tasks of the most patterns fit, a third does not.
	full := []any{task(1, "backup", patterns(1000), 0, false), task(2, "backup", patterns(1000), 0, false)}
	v, err := w.s.Save(t.Context(), w.sub, w.server, "", parse(map[string]any{"name": "Large", "cron": "0 0 * * *", "tasks": full}))
	if err != nil {
		t.Fatal(err)
	}
	before := stored()
	_, _, err = w.s.ChangeTask(t.Context(), w.sub, w.server, v.ID, "", parse(task(3, "backup", patterns(1000), 0, false)), false)
	refused("a third task", "/payload", err)
	_, err = w.s.Save(t.Context(), w.sub, w.server, v.ID, parse(map[string]any{"tasks": append(full, task(3, "backup", patterns(1000), 0, false))}))
	refused("all three", "/tasks", err)
	if after := stored(); after != before || w.count(`SELECT version FROM schedules.schedules`) != 1 {
		t.Errorf("a refused change stored something: %d bytes, before %d", after, before)
	}

	// From before the bound: three such tasks.
	third := ids.New(ids.Task)
	w.exec(`INSERT INTO schedules.tasks SELECT (jsonb_populate_record(t, jsonb_build_object('id', $1::text, 'sequence', 3))).* FROM schedules.tasks t WHERE sequence = 1`, third)
	if _, err := w.s.Save(t.Context(), w.sub, w.server, v.ID, parse(map[string]any{"name": "Renamed"})); err != nil {
		t.Errorf("a new name: %v", err)
	}
	if _, _, err := w.s.ChangeTask(t.Context(), w.sub, w.server, v.ID, third, parse(map[string]any{"continue_on_failure": true}), false); err != nil {
		t.Errorf("a change that adds nothing: %v", err)
	}
	_, _, err = w.s.ChangeTask(t.Context(), w.sub, w.server, v.ID, "", parse(command(4, "say more", 0, false)), false)
	refused("one more task", "/payload", err)
	if got, err := w.s.Get(t.Context(), w.sub, w.server, v.ID); err != nil || got.Name != "Renamed" || len(got.Tasks) != 3 {
		t.Errorf("%q with %d tasks: %v", got.Name, len(got.Tasks), err)
	}
	if run := w.run(v); len(run.Steps) != 3 {
		t.Errorf("a run of %d steps", len(run.Steps))
	}
	if _, _, err := w.s.ChangeTask(t.Context(), w.sub, w.server, v.ID, third, nil, true); err != nil {
		t.Errorf("a deleted task: %v", err)
	}
	if err := w.s.Delete(t.Context(), w.sub, w.server, v.ID); err != nil {
		t.Errorf("a deleted schedule: %v", err)
	}
}

// A schedule with the longest list of patterns in every task has fewer values
// than a request may have.
//
// Task: TASK-0756 AC-01
func TestLargestScheduleIsTaken(t *testing.T) {
	w := setup(t)
	patterns := make([]any, 1000)
	for i := range patterns {
		patterns[i] = "a"
	}
	var tasks []any
	for i := range 10 {
		tasks = append(tasks, task(i+1, "backup", jsonbody.Object{"backup": jsonbody.Object{"ignored": patterns}}, 0, false))
	}
	body, err := json.Marshal(map[string]any{"name": "Largest", "cron": "0 0 * * *", "tasks": tasks})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > httpserver.DefaultBodyLimit {
		t.Fatalf("%d bytes, more than a request may have", len(body))
	}
	in, err := jsonbody.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Save(t.Context(), w.sub, w.server, "", in); err != nil {
		t.Error(err)
	}
}
