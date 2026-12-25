package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/panel/servers"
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

func TestScheduleDocumentRoundTripAndValidation(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	owner, other := p.CreateUser("owner", false), p.CreateUser("other", false)
	node := p.EnrollNode("schedules")
	node.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), node.NodeID, owner.ID)
	base := "/api/client/servers/" + server + "/schedules"
	cookie := p.Login(owner)
	create := p.Do(paneltest.Request{Method: "POST", Path: base, Cookie: cookie, Body: `{
		"name":"daily","cron":"@daily","timezone":"Europe/Berlin","active":false,"only_when_online":true,
		"tasks":[{"sequence":2,"action":"backup","payload":{"backup":{"ignored":["logs/"]}}},
		{"sequence":1,"action":"command","payload":{"command":"say hello"},"offset_seconds":17,"continue_on_failure":true}]
	}`})
	var original schedules.Schedule
	if create.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", create.Status, create.Body)
	}
	create.JSON(t, &original)
	exportPath := base + "/" + original.ID + "/export"
	exported := p.Do(paneltest.Request{Method: "GET", Path: exportPath, Cookie: cookie})
	if exported.Status != http.StatusOK {
		t.Fatalf("export: %d %s", exported.Status, exported.Body)
	}
	for _, private := range []string{original.ID, original.Tasks[0].ID, owner.ID, server, "next_run_at", "last_run_at"} {
		if strings.Contains(string(exported.Body), private) {
			t.Fatalf("export contains %q: %s", private, exported.Body)
		}
	}
	request := paneltest.Request{Method: "POST", Path: base + "/import", Cookie: cookie, Body: exported.Body}
	imported := p.Do(request)
	if imported.Status != http.StatusCreated {
		t.Fatalf("import: %d %s", imported.Status, imported.Body)
	}
	var copy schedules.Schedule
	imported.JSON(t, &copy)
	if copy.ID == original.ID || copy.Authority != owner.ID || len(copy.Tasks) != 2 || copy.Tasks[0].ID == original.Tasks[0].ID {
		t.Fatalf("unexpected imported schedule: %+v", copy)
	}
	reexport := p.Do(paneltest.Request{Method: "GET", Path: base + "/" + copy.ID + "/export", Cookie: cookie})
	if reexport.Status != http.StatusOK || string(reexport.Body) != string(exported.Body) {
		t.Fatalf("import changed the portable document: %d %s", reexport.Status, reexport.Body)
	}
	request.Cookie = p.Login(other)
	if res := p.Do(request); res.Status != http.StatusNotFound {
		t.Fatalf("another user's import: %d %s", res.Status, res.Body)
	}
	request.Cookie = cookie
	for name, tc := range map[string]struct {
		body string
		code apierrors.Code
	}{
		"unknown kind":             {strings.Replace(string(exported.Body), `"action":"command"`, `"action":"missing"`, 1), apierrors.ValidationFailed},
		"delete files unavailable": {`{"format":"halvo.schedule.v1","schedule":{"name":"x","cron":"@daily","tasks":[{"sequence":1,"action":"delete_files","payload":{"delete_files":["logs"]}}]}}`, apierrors.ValidationFailed},
		"wrong version":            {strings.Replace(string(exported.Body), "halvo.schedule.v1", "halvo.schedule.v2", 1), apierrors.ValidationFailed},
		"too deep":                 {`{"schedule":` + strings.Repeat("[", 9) + "0" + strings.Repeat("]", 9) + "}", apierrors.BadRequest},
		"too large":                {strings.Repeat(" ", 64<<10) + string(exported.Body), apierrors.BadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			request.Body = tc.body
			if res := p.Do(request); res.Code() != string(tc.code) {
				t.Fatalf("import: %d %s, want %s", res.Status, res.Body, tc.code)
			}
		})
	}
}

// With a node that negotiated v1.13 a delete_files task is created, exported
// and imported; the bounds of the contract are checked on every way in. The
// product versions do not contain v1.13 yet, so the test adds it.
//
// Task: TASK-0622 AC-01 AC-04
func TestScheduleDeleteFilesRoundTripWithV113(t *testing.T) {
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
	p := paneltest.New(t, paneltest.Options{})
	root, owner := p.CreateUser("root", true), p.CreateUser("owner", false)
	daemon := p.EnrollNode("delete-files")
	daemon.Contract = infra.DeleteFilesContractVersion
	daemon.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), daemon.NodeID, owner.ID)
	base, cookie := "/api/client/servers/"+server+"/schedules", p.Login(owner)
	document := func(paths ...string) map[string]any {
		return map[string]any{"name": "clean", "cron": "@daily", "tasks": []any{map[string]any{"sequence": 1, "action": "delete_files", "payload": map[string]any{"delete_files": paths}}}}
	}
	create := p.Do(paneltest.Request{Method: "POST", Path: base, Cookie: cookie, Body: document("logs", "world/session.lock")})
	if create.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", create.Status, create.Body)
	}
	var created, copied schedules.Schedule
	create.JSON(t, &created)
	exported := p.Do(paneltest.Request{Method: "GET", Path: base + "/" + created.ID + "/export", Cookie: cookie})
	imported := p.Do(paneltest.Request{Method: "POST", Path: base + "/import", Cookie: cookie, Body: exported.Body})
	if exported.Status != http.StatusOK || imported.Status != http.StatusCreated {
		t.Fatalf("export %d, import %d %s", exported.Status, imported.Status, imported.Body)
	}
	imported.JSON(t, &copied)
	if len(copied.Tasks) != 1 || !reflect.DeepEqual(copied.Tasks[0].Payload, created.Tasks[0].Payload) || copied.Tasks[0].Action != "delete_files" {
		t.Fatalf("imported %+v", copied.Tasks)
	}
	many := make([]string, servers.MaxDeletePaths+1)
	for i := range many {
		many[i] = "logs"
	}
	for name, paths := range map[string][]string{"no path": {}, "21 paths": many, "root": {"."}, "outside": {"../x"}, "absolute": {"/etc"}, "NUL": {"a\x00b"}, "over-long": {strings.Repeat("a", 2049)}} {
		if _, err := p.Pool.Exec(t.Context(), "DELETE FROM platform.rate_counters"); err != nil {
			t.Fatal(err)
		}
		for suffix, body := range map[string]any{"": document(paths...), "/import": map[string]any{"format": "halvo.schedule.v1", "schedule": document(paths...)}} {
			if res := p.Do(paneltest.Request{Method: "POST", Path: base + suffix, Cookie: cookie, Body: body}); res.Code() != string(apierrors.ValidationFailed) {
				t.Errorf("%s%s: %d %s", name, suffix, res.Status, res.Body)
			}
		}
	}
}

func TestScheduleTaskLimitCreateImportReplaceAndAppend(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root, owner := p.CreateUser("root", true), p.CreateUser("owner", false)
	node := p.EnrollNode("schedule-limit")
	node.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), node.NodeID, owner.ID)
	res := p.Do(paneltest.Request{
		Method: "PATCH", Path: "/api/application/settings", Cookie: p.SudoLogin(root),
		Body: map[string]any{"values": map[string]int{"schedules.task_limit": 1}},
	})
	if res.Status >= 300 {
		t.Fatalf("settings: %d %s", res.Status, res.Body)
	}
	base := "/api/client/servers/" + server + "/schedules"
	cookie := p.Login(owner)
	twoTasks := `{"name":"limit","cron":"@daily","tasks":[{"sequence":1,"action":"power","payload":{"power":"start"}},{"sequence":2,"action":"power","payload":{"power":"stop"}}]}`
	for _, req := range []paneltest.Request{
		{Method: "POST", Path: base, Cookie: cookie, Body: twoTasks},
		{Method: "POST", Path: base + "/import", Cookie: cookie, Body: `{"format":"halvo.schedule.v1","schedule":` + twoTasks + "}"},
	} {
		if res := p.Do(req); res.Code() != string(apierrors.ScheduleTaskLimitReached) {
			t.Fatalf("%s: %d %s", req.Path, res.Status, res.Body)
		}
	}
	var input struct {
		Tasks []json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(twoTasks), &input); err != nil {
		t.Fatal(err)
	}
	res = p.Do(paneltest.Request{Method: "POST", Path: base, Cookie: cookie, Body: map[string]any{"name": "limit", "cron": "@daily", "tasks": input.Tasks[:1]}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create at limit: %d %s", res.Status, res.Body)
	}
	var created schedules.Schedule
	res.JSON(t, &created)
	for _, req := range []paneltest.Request{
		{Method: "PATCH", Path: base + "/" + created.ID, Cookie: cookie, Body: twoTasks},
		{Method: "POST", Path: base + "/" + created.ID + "/tasks", Cookie: cookie, Body: []byte(input.Tasks[1])},
	} {
		if res := p.Do(req); res.Code() != string(apierrors.ScheduleTaskLimitReached) {
			t.Fatalf("%s: %d %s", req.Path, res.Status, res.Body)
		}
	}
	res = p.Do(paneltest.Request{Method: "GET", Path: base + "/" + created.ID, Cookie: cookie})
	var after schedules.Schedule
	res.JSON(t, &after)
	if res.Status != http.StatusOK || len(after.Tasks) != 1 || after.Tasks[0].ID != created.Tasks[0].ID {
		t.Fatalf("limit changed persisted tasks: %d %s", res.Status, res.Body)
	}
}
func (w *world) scheduleRequests() map[string]func(string, paneltest.User) paneltest.Request {
	out := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, op := range []string{"listSchedules", "createSchedule", "getSchedule", "updateSchedule", "deleteSchedule", "createScheduleTask", "updateScheduleTask", "deleteScheduleTask", "executeSchedule", "listScheduleRuns", "previewCron", "importSchedule", "exportSchedule"} {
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
			case "importSchedule":
				req.Method = "POST"
				req.Path = base + "/import"
				req.Body = map[string]any{"format": "halvo.schedule.v1", "schedule": map[string]string{"name": "imported", "cron": "@daily"}}
			case "exportSchedule":
				req.Path += "/export"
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
