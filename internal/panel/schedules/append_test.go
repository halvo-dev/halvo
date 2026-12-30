package schedules_test

import (
	"encoding/json"
	"sync"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/schedules"
)

// A new task without a sequence becomes the last one: after a gap, behind the
// last place, and when several are added at the same time. The IDs of the
// others stay, and the limit counts the tasks.
//
// Task: TASK-0531 AC-01 (S-11)
func TestAppendTask(t *testing.T) {
	w := setup(t)
	v, err := w.s.Save(t.Context(), w.sub, w.server, "", jsonbody.Object{"name": "ordered", "cron": "0 4 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	task := func(command string) jsonbody.Object {
		return jsonbody.Object{"action": "command", "payload": jsonbody.Object{"command": command}}
	}
	order := func(want ...string) []schedules.Task {
		t.Helper()
		got, err := w.s.Get(t.Context(), w.sub, w.server, v.ID)
		if err != nil {
			t.Fatal(err)
		}
		var commands []string
		for _, task := range got.Tasks {
			var p struct{ Command string }
			if err := json.Unmarshal(task.Payload, &p); err != nil {
				t.Fatal(err)
			}
			commands = append(commands, p.Command)
		}
		if a, b := toJSON(t, commands), toJSON(t, want); a != b {
			t.Fatalf("order %s, want %s", a, b)
		}
		return got.Tasks
	}
	add := func(command string, sequence int) schedules.Task {
		t.Helper()
		in := task(command)
		_, added, err := w.s.AppendTask(t.Context(), w.sub, w.server, v.ID, in)
		if err != nil || added.Sequence != sequence {
			t.Fatalf("%s: %+v, %v, want sequence %d", command, added, err, sequence)
		}
		if _, ok := in["sequence"]; ok {
			t.Fatalf("%s: the request of the caller has a sequence now", command)
		}
		return added
	}
	first := add("a", 1)
	second := add("b", 2)
	if _, _, err := w.s.ChangeTask(t.Context(), w.sub, w.server, v.ID, first.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	add("c", 3) // behind the last one, not into the gap
	order("b", "c")
	last := task("z")
	last["sequence"] = json.Number("10")
	if _, _, err := w.s.ChangeTask(t.Context(), w.sub, w.server, v.ID, "", last, false); err != nil {
		t.Fatal(err)
	}
	add("d", 4) // the others moved up
	if list := order("b", "c", "z", "d"); list[0].ID != second.ID || list[0].Sequence != 1 || list[2].Sequence != 3 {
		t.Fatalf("%+v", list)
	}

	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { _, _, errs[i] = w.s.AppendTask(t.Context(), w.sub, w.server, v.ID, task("e")) })
	}
	wg.Wait()
	added := 0
	for _, err := range errs {
		if err == nil {
			added++
		} else if problem.CodeOf(err) != apierrors.ScheduleTaskLimitReached {
			t.Errorf("at the same time: %v", err)
		}
	}
	if added != 6 {
		t.Errorf("%d of 8 added to 4, want 6", added)
	}
}

// Processing names the schedules with a run that has not ended, for a subject
// who may read the schedules of the server.
//
// Task: TASK-0531 AC-01 (S-01)
func TestProcessing(t *testing.T) {
	w := setup(t)
	var ids []string
	for _, name := range []string{"busy", "idle"} {
		v, err := w.s.Save(t.Context(), w.sub, w.server, "", jsonbody.Object{"name": name, "cron": "0 4 * * *"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, v.ID)
	}
	if _, _, err := w.s.AppendTask(t.Context(), w.sub, w.server, ids[0], jsonbody.Object{"action": "command", "payload": jsonbody.Object{"command": "say"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Execute(t.Context(), w.sub, w.server, ids[0]); err != nil {
		t.Fatal(err)
	}
	if got, err := w.s.Processing(t.Context(), w.sub, w.server); err != nil || toJSON(t, got) != toJSON(t, ids[:1]) {
		t.Fatalf("%v, %v", got, err)
	}
	// Another server of the same owner has none that runs.
	other, _ := w.p.CreateServer(w.p.Login(w.root), w.d.NodeID, w.owner.ID)
	if got, err := w.s.Processing(t.Context(), w.sub, other); err != nil || len(got) != 0 {
		t.Fatalf("another server: %v, %v", got, err)
	}
	w.exec(`UPDATE schedules.runs SET state='succeeded',finished_at=created_at`)
	if got, err := w.s.Processing(t.Context(), w.sub, w.server); err != nil || len(got) != 0 {
		t.Fatalf("after the run: %v, %v", got, err)
	}
	stranger := paneltest.Subject(w.p.CreateUser("stranger", false))
	if _, err := w.s.Processing(t.Context(), stranger, w.server); problem.CodeOf(err) != apierrors.NotFound {
		t.Fatalf("a stranger: %v", err)
	}
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
