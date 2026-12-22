package servers_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0533 AC-01
func TestRESTConsoleCommand(t *testing.T) {
	f := newFixture(t)
	f.send(paneltest.Event(f.d.Epoch, 1, f.srv, daemonv1.ServerState_SERVER_STATE_RUNNING))
	req := paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + f.srv + "/command",
		Cookie: f.owner, Headers: map[string]string{"Idempotency-Key": "once"}, Body: map[string]string{"line": "say hello-from-rest"}}
	ctx := t.Context()
	run := func(line, code string, state daemonv1.ConsoleWriteState, n uint32) paneltest.Response {
		t.Helper()
		result := make(chan paneltest.Response, 1)
		go func() { result <- f.p.Do(req) }()
		var id string
		paneltest.Eventually(t, 5*time.Second, "committed console outbox", func() bool {
			return f.p.Pool.QueryRow(ctx, `SELECT c.id FROM servers.commands c
				JOIN river_job j ON j.args->>'command_id' = c.id
				WHERE c.server_id=$1 AND c.console_line=$2`, f.srv, line).Scan(&id) == nil
		})
		f.deliver(id)
		cmd := f.expectCommand(id).GetSendConsoleCommand()
		if cmd.GetServerId() != f.srv || cmd.GetCommand() != line || cmd.GetIdempotencyKey() != id {
			t.Fatalf("unexpected console command: %v", cmd)
		}
		select {
		case res := <-result:
			t.Fatalf("HTTP replied before confirmation: %d %s", res.Status, res.Body)
		default:
		}
		outcome := paneltest.ResultMsg(id, code)
		outcome.Console = &daemonv1.ConsoleCommandOutcome{State: state, BytesWritten: n}
		f.send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: outcome}})
		return <-result
	}

	line := "say hello-from-rest"
	res := run(line, "", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN, 20)
	wantStatus(t, "confirmed write", res, http.StatusNoContent, "")
	wantStatus(t, "confirmed retry", f.p.Do(req), http.StatusNoContent, "")
	event := activitytest.AssertOne(t, f.p.Pool, genactivity.ServerConsoleCommand, activitytest.Server(f.srv))
	if event.Properties["source"] != "api" || event.Properties["length"] != json.Number(strconv.Itoa(len(line))) || strings.Contains(event.Raw, line) ||
		strings.Contains(f.p.Logs.String(), line) {
		t.Fatalf("unexpected audit properties or logs: %s", event.Raw)
	}
	req.Body = map[string]string{"line": "list"}
	wantStatus(t, "same key with new line", f.p.Do(req), http.StatusUnprocessableEntity, "idempotency_key_reused")

	req.Headers["Idempotency-Key"] = "uncertain"
	res = run("list", "console_write_uncertain", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN, 1)
	wantStatus(t, "uncertain write", res, http.StatusBadGateway, "console_write_uncertain")
	wantStatus(t, "uncertain retry", f.p.Do(req), http.StatusBadGateway, "console_write_uncertain")
	var count int
	if err := f.p.Pool.QueryRow(ctx, `SELECT count(*) FROM servers.commands WHERE server_id=$1 AND action='console'`, f.srv).Scan(&count); err != nil || count != 2 {
		t.Fatalf("console commands = %d, want 2: %v", count, err)
	}

	f.send(paneltest.Event(f.d.Epoch, 2, f.srv, daemonv1.ServerState_SERVER_STATE_OFFLINE))
	req.Headers = nil
	wantStatus(t, "stopped server", f.p.Do(req), http.StatusConflict, "server_not_running")
	if _, err := f.p.Pool.Exec(ctx, "UPDATE servers.servers SET suspended_at=now() WHERE id=$1", f.srv); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "suspended server", f.p.Do(req), http.StatusConflict, "server_suspended")
}

// Task: TASK-0533 AC-02
func TestCurrentServerResources(t *testing.T) {
	w := newRW(t, nil, paneltest.Options{})
	owner := w.p.CreateUser("owner", false)
	id := w.mustCreate(map[string]any{"owner_id": owner.ID, "limits": limits(1024, 100, 2048)})
	req := paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + id + "/resources", Cookie: w.p.Login(owner)}
	wantStatus(t, "missing sample", w.p.Do(req), http.StatusNotFound, "not_found")
	now := w.p.Clock.Now()
	sr := sample(id, 1712)
	sr.NetworkRxBytes = 5000
	if err := w.process(report(w.d.Epoch, now, sr)); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(time.Hour)
	res := w.p.Do(req)
	wantStatus(t, "last sample on an offline node", res, http.StatusOK, "")
	var out struct {
		SampledAt time.Time `json:"sampled_at"`
		CPU       float64   `json:"cpu_usage_percent"`
		Memory    uint64    `json:"memory_bytes"`
		Disk      uint64    `json:"disk_used_bytes"`
	}
	res.JSON(t, &out)
	if !out.SampledAt.Equal(now) || out.CPU != 171.2 || out.Memory != sr.GetMemoryCurrentBytes() ||
		out.Disk != sr.GetDiskUsedBytes() || bytes.Contains(res.Body, []byte("network_rx_bytes")) {
		t.Fatalf("resource sample: %s", res.Body)
	}
}

// Task: TASK-0533 AC-04 AC-05
func TestSingleSubuserAndDescriptionGrants(t *testing.T) {
	w := newRW(t, nil, paneltest.Options{})
	owner := w.p.CreateUser("owner", false)
	editor := w.p.CreateUser("editor", false)
	renamer := w.p.CreateUser("renamer", false)
	server := w.mustCreate(map[string]any{"owner_id": owner.ID, "limits": limits(1024, 100, 2048)})
	other := w.mustCreate(map[string]any{"owner_id": owner.ID, "limits": limits(1024, 100, 2048)})
	ownerCookie := w.p.Login(owner)
	path := "/api/client/servers/" + server
	add := func(user paneltest.User, grant permissions.Permission) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path + "/subusers", Cookie: ownerCookie,
			Body: map[string]any{"email": user.Email, "permissions": []permissions.Permission{grant}}})
		wantStatus(t, "create membership", res, http.StatusCreated, "")
	}
	add(editor, permissions.ServerSettingsDescription)
	add(renamer, permissions.ServerSettingsRename)
	get := func(path, cookie string) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
	}
	res := get(path+"/subusers", ownerCookie)
	wantStatus(t, "list subusers", res, http.StatusOK, "")
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	res.JSON(t, &list)
	for _, entry := range list.Data {
		var member struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(entry, &member); err != nil {
			t.Fatal(err)
		}
		single := get(path+"/subusers/"+member.ID, ownerCookie)
		wantStatus(t, "get membership", single, http.StatusOK, "")
		if !bytes.Equal(bytes.TrimSpace(single.Body), entry) {
			t.Fatalf("membership differs from list: %s vs %s", single.Body, entry)
		}
		wantStatus(t, "other server membership", get("/api/client/servers/"+other+"/subusers/"+member.ID, ownerCookie), http.StatusNotFound, "not_found")
		wantStatus(t, "missing subuser grant", get(path+"/subusers/"+member.ID, w.p.Login(editor)), http.StatusForbidden, "forbidden")
	}
	update := func(subpath, cookie, field, value string) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: path + subpath, Cookie: cookie,
			Body: map[string]string{field: value}})
	}
	editorCookie, renamerCookie := w.p.Login(editor), w.p.Login(renamer)
	wantStatus(t, "description grant", update("/settings/description", editorCookie, "description", "updated"), http.StatusOK, "")
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSettingsDescription, activitytest.Server(server))
	wantStatus(t, "no rename grant", update("/settings", editorCookie, "name", "renamed"), http.StatusForbidden, "forbidden")
	wantStatus(t, "no description grant", update("/settings/description", renamerCookie, "description", "denied"), http.StatusForbidden, "forbidden")
	wantStatus(t, "legacy rename grant", update("/settings", renamerCookie, "name", "renamed"), http.StatusOK, "")
	wantStatus(t, "legacy description compatibility", update("/settings", renamerCookie, "description", "legacy"), http.StatusOK, "")
}
