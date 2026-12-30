package schedules_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/schedules"
)

// The runs of a schedule are read without the payloads of their steps.
//
// Task: TASK-0746 AC-02 (S-07)
func TestLargestRunsNeedLittleMemory(t *testing.T) {
	w := setup(t)
	v := w.save("0 0 * * *", []any{})
	for seq := range 10 {
		if res := w.request(w.cookie, http.MethodPost, "/"+v.ID+"/tasks", largestTask(t, seq+1)); res.Status != http.StatusCreated {
			t.Fatalf("task %d: %d %.300s", seq+1, res.Status, res.Body)
		}
	}
	w.run(v)
	w.exec(`UPDATE schedules.runs SET state='succeeded'`)
	w.exec(`INSERT INTO schedules.runs SELECT (jsonb_populate_record(r, jsonb_build_object('id', 'run_' || lpad(n::text, 26, '0')))).* FROM schedules.runs r, generate_series(1, 49) n`)
	w.exec(`INSERT INTO schedules.run_steps SELECT (jsonb_populate_record(s, jsonb_build_object('run_id', 'run_' || lpad(n::text, 26, '0'), 'effect_id', 'copy_' || n || '_' || s.sequence))).* FROM schedules.run_steps s, generate_series(1, 49) n`)
	if n := w.count(`SELECT sum(length(payload::text)) FROM schedules.run_steps`); n < 30<<20 {
		t.Fatalf("the steps have %d bytes", n)
	}
	path := "/api/client/servers/" + w.server + "/schedules/" + v.ID + "/runs"
	status, size, grown := w.p.HeapOf(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.cookie})
	t.Logf("%d KiB answered with %d KiB", size>>10, grown>>10)
	if status != http.StatusOK || size < 50*10*50 || grown > 8<<20 {
		t.Errorf("%d with %d bytes needed %d KiB", status, size, grown>>10)
	}
}

// The runs have the state of every step as it is stored, the newest first, and
// only a schedule of the server has runs.
//
// Task: TASK-0746 AC-03
func TestRunsAreWhole(t *testing.T) {
	w := setup(t)
	v := w.save("0 0 * * *", []any{power(1, "start", 0, false), command(2, "say <hi>", 5, true)})
	first := w.run(v)
	w.exec(`UPDATE schedules.runs SET state='failed', finished_at=created_at`)
	w.exec(`UPDATE schedules.run_steps SET state='failed', error_code='internal', started_at=ready_at, finished_at=ready_at WHERE sequence=1`)
	w.exec(`UPDATE schedules.runs SET created_at=created_at - interval '1 minute'`)
	second := w.run(v)
	res := w.request(w.cookie, http.MethodGet, "/"+v.ID+"/runs", nil)
	var list struct {
		Data []schedules.Run `json:"data"`
	}
	res.JSON(t, &list)
	if len(list.Data) != 2 || list.Data[0].ID != second.ID || list.Data[1].ID != first.ID || len(list.Data[0].Steps) != 2 || len(list.Data[1].Steps) != 2 {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	if s := list.Data[1].Steps[0]; s.Sequence != 1 || s.State != "failed" || s.ErrorType == nil || *s.ErrorType != "urn:halvo:problem:internal" || s.Started == nil || s.Finished == nil {
		t.Errorf("%+v", s)
	}
	if s := list.Data[0].Steps[1]; s.Sequence != 2 || s.State != "waiting" || s.ErrorType != nil || s.Started != nil || s.Finished != nil {
		t.Errorf("%+v", s)
	}
	var again bytes.Buffer
	if err := json.NewEncoder(&again).Encode(list); err != nil || again.String() != string(res.Body) {
		t.Errorf("%v\n%s\nis not\n%s", err, res.Body, again.String())
	}
	other, _ := w.p.CreateServer(w.p.Login(w.root), w.d.NodeID, w.owner.ID)
	w.exec(`UPDATE schedules.schedules SET server_id=$1 WHERE id=$2`, other, v.ID)
	if res := w.request(w.cookie, http.MethodGet, "/"+v.ID+"/runs", nil); res.Status != http.StatusNotFound {
		t.Errorf("a schedule of another server: %d %s", res.Status, res.Body)
	}
}
