package httpapi_test

import (
	"context"
	"net/http"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

func (w *world) scheduleFixture(task bool) (string, string) {
	ctx := context.Background()
	id, tid := ids.New(ids.Schedule), ids.New(ids.Task)
	for _, q := range []string{`DELETE FROM schedules.runs WHERE server_id=$1`, `DELETE FROM schedules.schedules WHERE server_id=$1`} {
		if _, err := w.p.Pool.Exec(ctx, q, w.serverID); err != nil {
			w.p.T.Fatal(err)
		}
	}
	w.resetRates()
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO schedules.schedules(id,server_id,name,cron,timezone,active,only_when_online,authority_user_id,next_run_at,created_at,updated_at) VALUES($1,$2,'matrix','* * * * *','UTC',false,false,$3,$4,$4,$4)`, id, w.serverID, w.owner.ID, w.p.Clock.Now()); err != nil {
		w.p.T.Fatal(err)
	}
	if task {
		if _, err := w.p.Pool.Exec(ctx, `INSERT INTO schedules.tasks(id,schedule_id,sequence,action,payload,offset_seconds,continue_on_failure) VALUES($1,$2,1,'power','{"power":"stop"}',0,false)`, tid, id); err != nil {
			w.p.T.Fatal(err)
		}
	}
	return id, tid
}
func (w *world) scheduleRequests() map[string]func(string, paneltest.User) paneltest.Request {
	out := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, op := range []string{"listSchedules", "createSchedule", "getSchedule", "updateSchedule", "deleteSchedule", "createScheduleTask", "updateScheduleTask", "deleteScheduleTask", "executeSchedule", "listScheduleRuns", "previewCron"} {
		out[op] = func(cookie string, _ paneltest.User) paneltest.Request {
			task := op == "updateScheduleTask" || op == "deleteScheduleTask"
			id, tid := w.scheduleFixture(task)
			base := "/api/client/servers/" + w.serverID + "/schedules"
			req := paneltest.Request{Method: http.MethodGet, Path: base + "/" + id, Cookie: cookie}
			switch op {
			case "listSchedules":
				req.Path = base
			case "createSchedule":
				req.Method = "POST"
				req.Path = base
				req.Body = map[string]any{"name": "matrix", "cron": "@daily"}
			case "updateSchedule":
				req.Method = "PATCH"
				req.Body = map[string]any{"name": "updated"}
			case "deleteSchedule":
				req.Method = "DELETE"
			case "createScheduleTask":
				req.Method = "POST"
				req.Path += "/tasks"
				req.Body = map[string]any{"sequence": 1, "action": "power", "payload": map[string]string{"power": "stop"}}
			case "updateScheduleTask":
				req.Method = "PATCH"
				req.Path += "/tasks/" + tid
				req.Body = map[string]any{"offset_seconds": 1}
			case "deleteScheduleTask":
				req.Method = "DELETE"
				req.Path += "/tasks/" + tid
			case "executeSchedule":
				req.Method = "POST"
				req.Path += "/execute"
			case "listScheduleRuns":
				req.Path += "/runs"
			case "previewCron":
				req.Method = "POST"
				req.Path = "/api/client/cron/preview"
				req.Body = map[string]string{"cron": "@daily", "timezone": "UTC"}
			}
			return req
		}
	}
	return out
}
