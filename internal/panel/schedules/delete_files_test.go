package schedules_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// setupV113 is setup with a node that negotiated v1.13 (TASK-0622).
func setupV113(t *testing.T) *world {
	t.Helper()
	w := setup(t)
	w.d.Contract = infra.DeleteFilesContractVersion
	w.d.MustHello(t)
	return w
}

func deleteFiles(seq int, cont bool, paths ...string) any {
	return task(seq, "delete_files", map[string]any{"delete_files": paths}, 0, cont)
}

func deletedPath(code string) *daemonv1.DeletedServerPath {
	if code == "" {
		return &daemonv1.DeletedServerPath{DeletedEntries: 1}
	}
	return &daemonv1.DeletedServerPath{ErrorCode: code}
}

func outcome(codes ...string) *daemonv1.DeleteServerFilesOutcome {
	o := &daemonv1.DeleteServerFilesOutcome{}
	for _, c := range codes {
		o.Results = append(o.Results, deletedPath(c))
	}
	return o
}

// deleteResult applies the result of a DeleteServerFiles reported by node.
func (w *world) deleteResult(node, effect, code string, o *daemonv1.DeleteServerFilesOutcome) (bool, error) {
	w.t.Helper()
	res := paneltest.ResultMsg(effect, code)
	res.CompletedAt = timestamppb.New(w.p.Clock.Now())
	res.DeleteServerFiles = o
	var applied bool
	err := db.InTx(w.t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		var err error
		applied, err = w.p.App.Servers.ApplyStreamResult(w.t.Context(), tx, node, res, nil)
		return err
	})
	return applied, err
}

func (w *world) stepCode(run string, seq int) string {
	return w.text(`SELECT coalesce(error_code,'') FROM schedules.run_steps WHERE run_id=$1 AND sequence=$2`, run, seq)
}

// startDelete saves a schedule with one delete_files task, runs it and returns
// the run and its command.
func (w *world) startDelete(paths ...string) (schedules.Schedule, string, string) {
	w.t.Helper()
	v := w.save("@daily", []any{deleteFiles(1, false, paths...)})
	r := w.run(v)
	w.advance(r.ID)
	return v, r.ID, w.effect(r.ID, 1)
}

// stopCommand queues a stop, which every node speaks.
func (w *world) stopCommand() string {
	w.t.Helper()
	id := ids.New(ids.Command)
	w.exec(`INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at) VALUES ($1,$2,$3,'stop',1,'pending',$4,$5)`,
		id, w.server, w.d.NodeID, w.p.Clock.Now().Add(time.Minute), w.p.Clock.Now())
	return id
}

// deliver hands a command to the node's stream, once that is attached.
func (w *world) deliver(id string) {
	w.t.Helper()
	for w.text(`SELECT status FROM servers.commands WHERE id=$1`, id) != "sent" {
		if _, err := w.p.App.Servers.Deliver(w.t.Context(), id); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *world) deletions() int {
	w.t.Helper()
	return w.count(`SELECT count(*) FROM servers.commands WHERE action='delete_files'`)
}

// AC-04: while the server's node does not speak v1.13, create, update and
// import answer a delete_files task exactly as they answer an unknown action,
// and the step of an existing task fails with feature_unavailable and queues
// nothing.
//
// Task: TASK-0622 AC-04
func TestDeleteFilesTaskNeedsV113(t *testing.T) {
	for _, contract := range []string{"v1.12", "v1.11", "v1.10"} {
		t.Run(contract, func(t *testing.T) {
			w := setup(t)
			w.d.Contract = contract
			w.d.MustHello(t)
			v := w.save("@daily", []any{power(1, "stop", 0, false)})
			unknown := task(1, "missing", map[string]any{"delete_files": []string{"logs"}}, 0, false)
			schedule := func(item any) any { return map[string]any{"name": "x", "cron": "@daily", "tasks": []any{item}} }
			for name, req := range map[string]struct {
				method, suffix, pointer string
				body                    func(any) any
			}{
				"create": {"POST", "", "/tasks/0/action", schedule},
				"import": {"POST", "/import", "/schedule/tasks/0/action", func(item any) any {
					return map[string]any{"format": "halvo.schedule.v1", "schedule": schedule(item)}
				}},
				"replace tasks": {"PATCH", "/" + v.ID, "/tasks/0/action", func(item any) any { return map[string]any{"tasks": []any{item}} }},
				"create task":   {"POST", "/" + v.ID + "/tasks", "/action", func(item any) any { return item }},
				"update task": {"PATCH", "/" + v.ID + "/tasks/" + v.Tasks[0].ID, "/action", func(item any) any {
					return map[string]any{"action": item.(map[string]any)["action"], "payload": item.(map[string]any)["payload"]}
				}},
			} {
				got, want := w.request(w.cookie, req.method, req.suffix, req.body(deleteFiles(1, false, "logs"))), w.request(w.cookie, req.method, req.suffix, req.body(unknown))
				var g, u struct {
					Type, Title, Detail string
					Status              int
					Errors              []map[string]any
				}
				got.JSON(t, &g)
				want.JSON(t, &u)
				if got.Status != 422 || got.Code() != "validation_failed" || fmt.Sprint(g) != fmt.Sprint(u) || !strings.Contains(string(got.Body), `"`+req.pointer+`"`) {
					t.Errorf("%s: %d %s\nan unknown action: %d %s", name, got.Status, got.Body, want.Status, want.Body)
				}
			}

			// A task saved while the node spoke v1.13 (a node rollback or a
			// transfer to an older node).
			w.exec(`UPDATE schedules.tasks SET action='delete_files', payload='{"delete_files":["logs"]}' WHERE schedule_id=$1`, v.ID)
			rec := &sender{}
			w.p.App.Servers.SetSender(rec)
			r := w.run(v)
			w.advance(r.ID)
			if w.step(r.ID, 1) != "failed" || w.stepCode(r.ID, 1) != "feature_unavailable" || w.state(r.ID) != "failed" {
				t.Errorf("step %s %q, run %s", w.step(r.ID, 1), w.stepCode(r.ID, 1), w.state(r.ID))
			}
			if n := w.count(`SELECT count(*) FROM servers.commands WHERE action='delete_files'`); n != 0 || rec.cmd != nil {
				t.Errorf("%d commands queued, sent %v", n, rec.cmd)
			}
			// The schedule can still be renamed, read and deleted.
			if res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]string{"name": "renamed"}); res.Status != 200 {
				t.Errorf("rename: %d %s", res.Status, res.Body)
			}
			if res := w.request(w.cookie, "DELETE", "/"+v.ID, nil); res.Status != 204 {
				t.Errorf("delete: %d %s", res.Status, res.Body)
			}
		})
	}
}

// AC-04: a node that no longer speaks v1.13 when the queued command is due
// gets nothing; the command expires and the step fails.
//
// Task: TASK-0622 AC-04
func TestDeleteFilesIsNotSentToADowngradedNode(t *testing.T) {
	w := setupV113(t)
	_, run, effect := w.startDelete("logs")
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	stream := w.d.Connect(t)
	if err := stream.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.New(w.p.Clock.Now())}}}); err != nil {
		t.Fatal(err)
	}
	// A stop before and after it shows that the stream works and what it
	// carried in between.
	first, second := w.stopCommand(), w.stopCommand()
	for _, id := range []string{first, effect, second} {
		w.deliver(id)
	}
	for _, want := range []string{first, second} {
		if msg, err := stream.Next(t); err != nil || msg.GetCommand().GetCommandId() != want {
			t.Fatalf("the node got %v (%v), want %s", msg, err, want)
		}
	}
	w.p.Clock.Advance(servers.PowerExpiry)
	if out, err := w.p.App.Servers.Deliver(t.Context(), effect); err != nil || !out.Done {
		t.Fatalf("deliver after expiry: %+v %v", out, err)
	}
	w.advance(run)
	if w.step(run, 1) != "failed" || w.stepCode(run, 1) != "command_expired" {
		t.Errorf("step %s %q", w.step(run, 1), w.stepCode(run, 1))
	}
}

// Task: TASK-0622 AC-01
func TestDeleteFilesTaskPaths(t *testing.T) {
	w := setupV113(t)
	v := w.save("@daily", []any{})
	body := func(paths any) any {
		return map[string]any{"tasks": []any{task(1, "delete_files", map[string]any{"delete_files": paths}, 0, false)}}
	}
	many := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("logs/%d.log", i)
		}
		return out
	}
	deep := strings.TrimSuffix(strings.Repeat("d/", 64), "/")
	for _, ok := range [][]string{many(1), many(20), {"logs", "logs/latest.log", "wörld/😀 *.log", "-rf", "a..b", "...", ".hidden", "sub/.halvo-tmp", deep}, {strings.Repeat("😀", 63) + "/" + strings.Repeat("a", 255)}} {
		if res := w.request(w.cookie, "PATCH", "/"+v.ID, body(ok)); res.Status != 200 {
			t.Errorf("%q: %d %s", ok, res.Status, res.Body)
		}
	}
	const list = "/tasks/0/payload/delete_files"
	for _, bad := range []struct {
		paths   any
		pointer string
	}{
		{many(21), list}, {[]string{}, list}, {nil, list}, {"logs", list}, {map[string]any{}, list},
		{[]any{"logs", 1}, list + "/1"}, {[]string{"logs", "logs"}, list + "/1"}, {[]string{""}, list + "/0"},
		{[]string{"."}, list + "/0"}, {[]string{"/"}, list + "/0"}, {[]string{"/etc/passwd"}, list + "/0"}, {[]string{".."}, list + "/0"},
		{[]string{"../other"}, list + "/0"}, {[]string{"logs/../../x"}, list + "/0"}, {[]string{"./logs"}, list + "/0"}, {[]string{"logs/"}, list + "/0"},
		{[]string{"a//b"}, list + "/0"}, {[]string{`a\b`}, list + "/0"}, {[]string{"a\x00b"}, list + "/0"}, {[]string{"a\nb"}, list + "/0"},
		{[]string{"a\u0085b"}, list + "/0"}, {[]string{".halvo-tmp/x"}, list + "/0"}, {[]string{deep + "/d"}, list + "/0"},
		{[]string{strings.Repeat("a", 256)}, list + "/0"}, {[]string{strings.Repeat("abc/", 128) + "a"}, list + "/0"},
	} {
		res := w.request(w.cookie, "PATCH", "/"+v.ID, body(bad.paths))
		if res.Status != 422 || !strings.Contains(string(res.Body), `"`+bad.pointer+`"`) {
			t.Errorf("%q: %d %s, want %s", bad.paths, res.Status, res.Body, bad.pointer)
		}
	}
	res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"tasks": []any{task(1, "delete_files", map[string]any{"delete_files": []string{"a"}, "power": "stop"}, 0, false)}})
	if res.Status != 422 {
		t.Errorf("extra payload member: %d %s", res.Status, res.Body)
	}

	// Export and import keep the task.
	if res := w.request(w.cookie, "PATCH", "/"+v.ID, body([]string{"logs/latest.log", "cache"})); res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	exported := w.request(w.cookie, "GET", "/"+v.ID+"/export", nil)
	imported := w.request(w.cookie, "POST", "/import", string(exported.Body))
	var copied schedules.Schedule
	if imported.Status != 201 {
		t.Fatalf("import: %d %s", imported.Status, imported.Body)
	}
	imported.JSON(t, &copied)
	if again := w.request(w.cookie, "GET", "/"+copied.ID+"/export", nil); string(again.Body) != string(exported.Body) || !strings.Contains(string(again.Body), `"logs/latest.log","cache"`) {
		t.Errorf("import changed the document:\n%s\n%s", exported.Body, again.Body)
	}
}

// AC-01: the step sends the paths of the run, stores the outcome per path and
// takes its state from it. A path that does not exist is done (owner decision);
// any other error fails the step with the first one in request order.
//
// Task: TASK-0622 AC-01
func TestDeleteFilesStepOutcome(t *testing.T) {
	for _, tc := range []struct {
		name  string
		codes []string
		step  string
		code  string
	}{
		{"all deleted", []string{"", ""}, "succeeded", ""},
		{"only missing paths", []string{"not_found", "not_found"}, "succeeded", ""},
		{"deleted and missing", []string{"", "not_found", ""}, "succeeded", ""},
		{"missing before denied", []string{"not_found", "file_denied"}, "failed", "file_denied"},
		{"first error in request order", []string{"", "file_type_unsupported", "file_denied"}, "failed", "file_type_unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := setupV113(t)
			w.exec(`UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, w.server) // a stopped server too
			paths := []string{"logs/latest.log", "cache", "world/session.lock"}[:len(tc.codes)]
			v, run, effect := w.startDelete(paths...)
			rec := &sender{}
			w.p.App.Servers.SetSender(rec)
			if _, err := w.p.App.Servers.Deliver(t.Context(), effect); err != nil {
				t.Fatal(err)
			}
			if got := rec.cmd.GetDeleteServerFiles(); rec.cmd.GetCommandId() != effect || got.GetServerId() != w.server || !slices.Equal(got.GetPaths(), paths) {
				t.Fatalf("sent %v", rec.cmd)
			}
			if applied, err := w.deleteResult(w.d.NodeID, effect, "", outcome(tc.codes...)); err != nil || !applied {
				t.Fatalf("result: %v %v", applied, err)
			}
			w.advance(run)
			if w.step(run, 1) != tc.step || w.stepCode(run, 1) != tc.code {
				t.Errorf("step %s %q, want %s %q", w.step(run, 1), w.stepCode(run, 1), tc.step, tc.code)
			}
			stored := w.text(`SELECT string_agg(r->>'error_code'||':'||(r->>'deleted_entries'), ',' ORDER BY n) FROM servers.commands, jsonb_array_elements(delete_results) WITH ORDINALITY e(r,n) WHERE id=$1`, effect)
			want := make([]string, len(tc.codes))
			for i, c := range tc.codes {
				want[i] = fmt.Sprintf("%s:%d", c, deletedPath(c).GetDeletedEntries())
			}
			if stored != strings.Join(want, ",") {
				t.Errorf("stored %s, want %v", stored, want)
			}
			if w.count(`SELECT count(*) FROM schedules.schedules WHERE id=$1 AND active`, v.ID) != 1 {
				t.Error("the schedule was paused")
			}
		})
	}
}

// AC-05: server.files.delete is checked at every write and again at run time
// for the authority frozen in the run.
//
// Task: TASK-0622 AC-05
func TestDeleteFilesPermission(t *testing.T) {
	w := setupV113(t)
	user := w.p.CreateUser("sub", false)
	cookie := w.p.Login(user)
	base := []string{"server.schedules.create", "server.schedules.update", "server.schedules.read", "server.power.stop"}
	with := append(slices.Clone(base), "server.files.delete")
	item := deleteFiles(1, false, "logs")
	v := w.save("@daily", []any{power(2, "stop", 0, false)})
	for _, req := range []struct {
		name, method, suffix string
		body                 any
		want                 int
	}{
		{"create", "POST", "", map[string]any{"name": "x", "cron": "@daily", "tasks": []any{item}}, 201},
		{"import", "POST", "/import", map[string]any{"format": "halvo.schedule.v1", "schedule": map[string]any{"name": "x", "cron": "@daily", "tasks": []any{item}}}, 201},
		{"replace tasks", "PATCH", "/" + v.ID, map[string]any{"tasks": []any{item}}, 200},
		{"execute", "POST", "/" + v.ID + "/execute", nil, 202},
		{"rename", "PATCH", "/" + v.ID, map[string]any{"name": "y"}, 200},
		{"create task", "POST", "/" + v.ID + "/tasks", deleteFiles(3, false, "logs"), 201},
	} {
		w.exec(`DELETE FROM platform.rate_counters`)
		w.member(user, base...)
		if res := w.request(cookie, req.method, req.suffix, req.body); res.Status != 403 {
			t.Errorf("%s without the permission: %d %s", req.name, res.Status, res.Body)
		}
		w.member(user, with...)
		if res := w.request(cookie, req.method, req.suffix, req.body); res.Status != req.want {
			t.Errorf("%s with the permission: %d %s", req.name, res.Status, res.Body)
		}
	}
	w.exec(`DELETE FROM schedules.schedules`)

	// Lost between create and run, and between the reservation and the step.
	v = w.save("@daily", []any{deleteFiles(1, true, "logs")})
	if res := w.request(cookie, "PATCH", "/"+v.ID, map[string]string{"name": "sub authority"}); res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	r := w.run(v)
	w.member(user, base...)
	w.advance(r.ID)
	if w.step(r.ID, 1) != "failed" || w.stepCode(r.ID, 1) != "schedule_authority_lost" || w.text(`SELECT coalesce(paused_reason,'') FROM schedules.schedules WHERE id=$1`, v.ID) != "schedule_authority_lost" {
		t.Errorf("step %s %q", w.step(r.ID, 1), w.stepCode(r.ID, 1))
	}
	if n := w.count(`SELECT count(*) FROM servers.commands WHERE action='delete_files'`); n != 0 {
		t.Errorf("%d commands queued without the permission", n)
	}
}

// AC-02: a server that is suspended, restored, installed, transferred, not
// provisioned, whose node is offline or in maintenance gets no command.
//
// Task: TASK-0622 AC-02
func TestAttackDeleteFilesServerStates(t *testing.T) {
	for _, tc := range []struct{ name, sql, code string }{
		{"suspended", `UPDATE servers.servers SET suspended_at=now() WHERE id=$1`, "server_suspended"},
		{"restoring", `UPDATE servers.servers SET restore_state='running' WHERE id=$1`, "server_restoring"},
		{"installing", `UPDATE servers.servers SET install_state='running' WHERE id=$1`, "server_installing"},
		{"install pending", `UPDATE servers.servers SET install_state='pending' WHERE id=$1`, "server_installing"},
		{"not provisioned", `UPDATE servers.servers SET provisioning='pending' WHERE id=$1`, "server_not_ready"},
		{"maintenance", `UPDATE infra.nodes SET maintenance_mode=true WHERE id=(SELECT node_id FROM servers.servers WHERE id=$1)`, "node_maintenance"},
		{"in transfer", `INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at)
			SELECT 'trf_01m834d12we2e8b2v8d8353hcz',s.id,s.node_id,n.id,'streaming',false,false,now() FROM servers.servers s, infra.nodes n WHERE s.id=$1 AND n.id<>s.node_id`, "server_transferring"},
		{"node offline", `UPDATE infra.nodes SET last_seen_at=last_seen_at-interval '1 day' WHERE id=(SELECT node_id FROM servers.servers WHERE id=$1)`, "node_offline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := setupV113(t)
			w.p.EnrollNode("other")
			v := w.save("@daily", []any{deleteFiles(1, false, "logs")})
			r := w.run(v)
			w.exec(tc.sql, w.server)
			w.advance(r.ID)
			if w.step(r.ID, 1) != "failed" || w.stepCode(r.ID, 1) != tc.code {
				t.Errorf("step %s %q, want %s", w.step(r.ID, 1), w.stepCode(r.ID, 1), tc.code)
			}
			if n := w.count(`SELECT count(*) FROM servers.commands WHERE action='delete_files'`); n != 0 {
				t.Errorf("%d commands queued", n)
			}
		})
	}
}

// AC-06: a panel restart between any two transitions reuses the linked
// command, a repeated result changes nothing, and a failed transaction leaves
// neither link nor command.
//
// Task: TASK-0622 AC-06
func TestDeleteFilesIsQueuedOnce(t *testing.T) {
	w := setupV113(t)
	v := w.save("@daily", []any{deleteFiles(1, false, "logs")})
	r := w.run(v)
	inserter := w.p.App.Servers.Inserter
	w.p.App.Servers.Inserter = brokenInserter{}
	if _, err := w.s.Advance(t.Context(), r.ID); !errors.Is(err, errInjectedCrash) {
		t.Fatalf("failure did not retry: %v", err)
	}
	commands := func() int { return w.count(`SELECT count(*) FROM servers.commands WHERE action='delete_files'`) }
	if commands() != 0 || w.count(`SELECT count(*) FROM schedules.run_steps WHERE effect_linked`) != 0 {
		t.Fatal("a rolled back step left its command or its link")
	}
	w.p.App.Servers.Inserter = inserter
	for range 3 { // the job runs again after a restart
		w.advance(r.ID)
	}
	effect := w.effect(r.ID, 1)
	if commands() != 1 {
		t.Fatalf("%d commands", commands())
	}
	rec := &sender{}
	w.p.App.Servers.SetSender(rec)
	for range 2 { // redelivery until the node accepts keeps the command ID
		if _, err := w.p.App.Servers.Deliver(t.Context(), effect); err != nil || rec.cmd.GetCommandId() != effect {
			t.Fatalf("deliver: %v %v", rec.cmd, err)
		}
	}
	if applied, err := w.deleteResult(w.d.NodeID, effect, "", outcome("")); err != nil || !applied {
		t.Fatalf("result: %v %v", applied, err)
	}
	before := w.text(`SELECT to_jsonb(c)::text FROM servers.commands c WHERE id=$1`, effect)
	for _, again := range []*daemonv1.DeleteServerFilesOutcome{outcome(""), outcome("file_denied")} {
		if applied, err := w.deleteResult(w.d.NodeID, effect, "", again); err != nil || applied {
			t.Errorf("repeated result: %v %v", applied, err)
		}
	}
	if applied, err := w.deleteResult(w.d.NodeID, effect, "operation_interrupted", nil); err != nil || applied {
		t.Errorf("repeated result as a failure: %v %v", applied, err)
	}
	if after := w.text(`SELECT to_jsonb(c)::text FROM servers.commands c WHERE id=$1`, effect); after != before {
		t.Errorf("a repeated result changed the command:\n%s\n%s", before, after)
	}
	rec.cmd = nil
	if out, err := w.p.App.Servers.Deliver(t.Context(), effect); err != nil || !out.Done || rec.cmd != nil {
		t.Errorf("a finished command was sent again: %+v %v %v", out, err, rec.cmd)
	}
	w.advance(r.ID)
	w.advance(r.ID)
	if w.state(r.ID) != "succeeded" || commands() != 1 {
		t.Errorf("run %s, %d commands", w.state(r.ID), commands())
	}
}

// AC-06: a missing result ends the step as failed, before and after the node
// accepted the command, and a later result does not reopen it.
//
// Task: TASK-0622 AC-06
func TestDeleteFilesMissingResult(t *testing.T) {
	for _, tc := range []struct {
		name     string
		accepted bool
		code     string
	}{{"never accepted", false, "command_expired"}, {"accepted, no result", true, "command_lost"}} {
		t.Run(tc.name, func(t *testing.T) {
			w := setupV113(t)
			_, run, effect := w.startDelete("logs")
			start := w.p.Clock.Now()
			if tc.accepted {
				if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
					_, err := w.p.App.Servers.ApplyAccepted(t.Context(), tx, w.d.NodeID, &daemonv1.CommandAccepted{CommandId: effect, ExecutionDeadline: timestamppb.New(start.Add(30 * time.Second))}, nil)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			for w.step(run, 1) == "running" && w.p.Clock.Now().Sub(start) < 5*time.Minute {
				w.p.Clock.Advance(5 * time.Second)
				if err := w.p.App.Servers.Sweep(t.Context()); err != nil {
					t.Fatal(err)
				}
				w.advance(run)
			}
			if w.step(run, 1) != "failed" || w.stepCode(run, 1) != tc.code {
				t.Fatalf("step %s %q, want %s", w.step(run, 1), w.stepCode(run, 1), tc.code)
			}
			// The late result is stored; the step stays failed.
			if applied, err := w.deleteResult(w.d.NodeID, effect, "", outcome("")); err != nil || !applied {
				t.Fatalf("late result: %v %v", applied, err)
			}
			w.advance(run)
			if w.step(run, 1) != "failed" || w.state(run) != "failed" || w.count(`SELECT count(*) FROM servers.commands WHERE id=$1 AND delete_results IS NOT NULL`, effect) != 1 {
				t.Errorf("late result: step %s, run %s", w.step(run, 1), w.state(run))
			}
		})
	}
}

// AC-02, S-04, S-07: a result of another node changes nothing, and a result
// that does not fit the command is refused and leaves the step open.
//
// Task: TASK-0622 AC-02
func TestAttackDeleteFilesResults(t *testing.T) {
	w := setupV113(t)
	_, run, effect := w.startDelete("logs", "cache")
	other := w.p.EnrollNode("other")
	other.Contract = infra.DeleteFilesContractVersion
	other.MustHello(t)
	before := w.text(`SELECT to_jsonb(c)::text FROM servers.commands c WHERE id=$1`, effect)
	unchanged := func(name string) {
		t.Helper()
		if after := w.text(`SELECT to_jsonb(c)::text FROM servers.commands c WHERE id=$1`, effect); after != before {
			t.Errorf("%s changed the command: %s", name, after)
		}
	}
	if applied, err := w.deleteResult(other.NodeID, effect, "", outcome("", "")); err != nil || applied {
		t.Errorf("another node's result: %v %v", applied, err)
	}
	unchanged("another node's result")

	entries := func(rs ...*daemonv1.DeletedServerPath) *daemonv1.DeleteServerFilesOutcome {
		return &daemonv1.DeleteServerFilesOutcome{Results: rs}
	}
	for name, bad := range map[string]struct {
		code string
		o    *daemonv1.DeleteServerFilesOutcome
	}{
		"no outcome":            {"", nil},
		"empty outcome":         {"", outcome()},
		"too few entries":       {"", outcome("")},
		"too many entries":      {"", outcome("", "", "")},
		"21 entries":            {"", outcome(make([]string, 21)...)},
		"failed with outcome":   {"internal", outcome("", "")},
		"over-long code":        {"", outcome("", strings.Repeat("a", 65))},
		"code with markup":      {"", outcome("", "<script>")},
		"partial success":       {"", entries(&daemonv1.DeletedServerPath{Partial: true}, deletedPath(""))},
		"kept without error":    {"", entries(&daemonv1.DeletedServerPath{KeptEntries: 1}, deletedPath(""))},
		"kept with other error": {"", entries(&daemonv1.DeletedServerPath{ErrorCode: "not_found", KeptEntries: 1}, deletedPath(""))},
		"count out of range":    {"", entries(&daemonv1.DeletedServerPath{DeletedEntries: 1<<64 - 1}, deletedPath(""))},
	} {
		if applied, err := w.deleteResult(w.d.NodeID, effect, bad.code, bad.o); !errors.Is(err, servers.ErrInvalidMessage) || applied {
			t.Errorf("%s: %v %v", name, applied, err)
		}
		unchanged(name)
	}

	// An outcome on a command of another action.
	power := ids.New(ids.Command)
	w.exec(`INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at) VALUES ($1,$2,$3,'stop',1,'pending',$4,$4)`, power, w.server, w.d.NodeID, w.p.Clock.Now())
	if applied, err := w.deleteResult(w.d.NodeID, power, "", outcome("")); !errors.Is(err, servers.ErrInvalidMessage) || applied {
		t.Errorf("outcome on another action: %v %v", applied, err)
	}

	// In a Hello the entry is dropped alone; the valid one after it settles.
	res := paneltest.ResultMsg(effect, "")
	res.DeleteServerFiles = outcome("")
	if _, err := w.d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: effect, Result: res}}); err != nil {
		t.Fatal(err)
	}
	if s := w.text(`SELECT status FROM servers.commands WHERE id=$1`, effect); s != "pending" {
		t.Errorf("a Hello entry with too few results set %s", s)
	}
	res.DeleteServerFiles = &daemonv1.DeleteServerFilesOutcome{Results: []*daemonv1.DeletedServerPath{
		{ErrorCode: "file_denied", Partial: true, DeletedEntries: 4, KeptEntries: 2}, {ErrorCode: "file_limit_exceeded", Partial: true, DeletedEntries: 1, KeptEntries: 1}}}
	if _, err := w.d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: effect, Result: res}}); err != nil {
		t.Fatal(err)
	}
	w.advance(run)
	if w.step(run, 1) != "failed" || w.stepCode(run, 1) != "file_denied" {
		t.Errorf("step %s %q", w.step(run, 1), w.stepCode(run, 1))
	}
	if got := w.text(`SELECT delete_results::text FROM servers.commands WHERE id=$1`, effect); !strings.Contains(got, `"kept_entries": 2`) || !strings.Contains(got, `"deleted_entries": 4`) {
		t.Errorf("stored %s", got)
	}
}

// A newer node can name an error that the panel does not know, for example after
// a rollback of the panel. The result settles its command; the path has a
// general code.
//
// Task: TASK-0674 AC-02
func TestDeleteFilesResultWithAnUnknownCode(t *testing.T) {
	w := setupV113(t)
	_, run, effect := w.startDelete("logs", "cache")
	o := outcome("", "code_of_a_newer_node")
	o.Results[1].KeptEntries = 3 // the panel cannot know which codes keep something
	res := paneltest.ResultMsg(effect, "")
	res.CompletedAt = timestamppb.New(w.p.Clock.Now())
	res.DeleteServerFiles = o
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.d.NodeID, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}); err != nil {
		t.Fatalf("result: %v", err)
	}
	w.advance(run)
	if w.step(run, 1) != "failed" || w.stepCode(run, 1) != "runtime_failed" {
		t.Errorf("step %s %q, want failed runtime_failed", w.step(run, 1), w.stepCode(run, 1))
	}
	if got := w.text(`SELECT delete_results::text FROM servers.commands WHERE id=$1`, effect); !strings.Contains(got, `"runtime_failed"`) || strings.Contains(got, "newer_node") {
		t.Errorf("stored %s", got)
	}
}

// After a rollback the older daemon reports a deletion that the newer one
// finished as interrupted. The panel takes the report: the stream stays, a
// settled command keeps its success and an open one fails.
//
// Task: TASK-0622 AC-06
func TestDeleteFilesInterruptedReportKeepsTheStream(t *testing.T) {
	for _, tc := range []struct {
		name, step, code string
		settled          bool
	}{
		{"result applied before the rollback", "succeeded", "", true},
		{"result lost before the rollback", "failed", "operation_interrupted", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := setupV113(t)
			_, run, effect := w.startDelete("logs")
			w.exec(`UPDATE servers.commands SET status='accepted',execution_deadline=$2 WHERE id=$1`, effect, w.p.Clock.Now().Add(time.Minute))
			if tc.settled {
				if ok, err := w.deleteResult(w.d.NodeID, effect, "", outcome("")); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			w.d.Contract = "v1.12"
			w.d.MustHello(t)
			stream := w.d.Connect(t)
			defer stream.Close()
			stop := w.stopCommand()
			if err := stream.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.New(w.p.Clock.Now())}}}); err != nil {
				t.Fatal(err)
			}
			w.deliver(stop)
			// The panel reads the stream in order: it takes the result of the
			// stop only if the report before it did not close the stream.
			for _, r := range []*daemonv1.CommandResult{paneltest.ResultMsg(effect, "operation_interrupted"), paneltest.ResultMsg(stop, "")} {
				r.CompletedAt = timestamppb.New(w.p.Clock.Now())
				if err := stream.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}}); err != nil {
					t.Fatal(err)
				}
			}
			for end := time.Now().Add(20 * time.Second); w.text(`SELECT status FROM servers.commands WHERE id=$1`, stop) != "succeeded"; {
				if time.Now().After(end) {
					t.Fatal("the report closed the stream")
				}
			}
			w.advance(run)
			if w.step(run, 1) != tc.step || w.stepCode(run, 1) != tc.code {
				t.Errorf("step %s %q, want %s %q", w.step(run, 1), w.stepCode(run, 1), tc.step, tc.code)
			}
		})
	}
}

// A succeeded command that a rolled back panel settled has no stored outcome.
// What happened to the paths is unknown: the step fails at once instead of
// failing its job until the step deadline.
//
// Task: TASK-0622 AC-06
func TestAttackDeleteFilesSucceededWithoutOutcome(t *testing.T) {
	w := setupV113(t)
	_, run, effect := w.startDelete("logs")
	w.exec(`UPDATE servers.commands SET status='succeeded',completed_at=now() WHERE id=$1`, effect)
	if _, err := w.s.Advance(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	if w.step(run, 1) != "failed" || w.stepCode(run, 1) != "operation_interrupted" || w.state(run) != "failed" {
		t.Errorf("step %s %q, run %s", w.step(run, 1), w.stepCode(run, 1), w.state(run))
	}
}

// AC-05: every write of a schedule with a delete_files task, or of one of its
// tasks, is refused to a member without server.files.delete, by session and by
// account API key.
//
// Task: TASK-0622 AC-05
func TestAttackDeleteFilesTaskWrites(t *testing.T) {
	w := setupV113(t)
	user := w.p.CreateUser("sub", false)
	cookie := w.p.Login(user)
	base := []string{"server.schedules.create", "server.schedules.update", "server.schedules.read", "server.schedules.delete", "server.power.stop"}
	key := w.p.Do(paneltest.Request{Method: "POST", Path: "/api/client/account/api-keys", Cookie: w.p.SudoLogin(user), Body: map[string]any{"description": "x"}})
	var out struct {
		Key string `json:"key"`
	}
	key.JSON(t, &out)
	bearer := map[string]string{"Authorization": "Bearer " + out.Key}
	v := w.save("@daily", []any{deleteFiles(1, false, "logs"), power(2, "stop", 0, false)})
	del, stop := v.Tasks[0].ID, v.Tasks[1].ID
	before := w.text(`SELECT string_agg(to_jsonb(t)::text, '|' ORDER BY id) FROM schedules.tasks t WHERE schedule_id=$1`, v.ID)
	// An incomplete task is refused before the permission is looked at.
	incomplete := map[string]bool{"action alone": true, "payload of a stop": true}
	for _, req := range []struct {
		name, method, suffix string
		body                 any
	}{
		{"other paths", "PATCH", "/" + v.ID + "/tasks/" + del, map[string]any{"payload": map[string]any{"delete_files": []string{"world"}}}},
		{"offset", "PATCH", "/" + v.ID + "/tasks/" + del, map[string]any{"offset_seconds": 5}},
		{"continue", "PATCH", "/" + v.ID + "/tasks/" + del, map[string]any{"continue_on_failure": true}},
		{"action to delete_files", "PATCH", "/" + v.ID + "/tasks/" + stop, map[string]any{"action": "delete_files", "payload": map[string]any{"delete_files": []string{"world"}}}},
		{"action alone", "PATCH", "/" + v.ID + "/tasks/" + stop, map[string]any{"action": "delete_files"}},
		{"payload of a stop", "PATCH", "/" + v.ID + "/tasks/" + stop, map[string]any{"payload": map[string]any{"delete_files": []string{"world"}}}},
		{"the stop next to it", "PATCH", "/" + v.ID + "/tasks/" + stop, map[string]any{"offset_seconds": 1}},
		{"add a stop", "POST", "/" + v.ID + "/tasks", power(3, "stop", 0, false)},
		{"cron", "PATCH", "/" + v.ID, map[string]any{"cron": "* * * * *"}},
		{"activate", "PATCH", "/" + v.ID, map[string]any{"active": true}},
		{"execute", "POST", "/" + v.ID + "/execute", nil},
	} {
		w.exec(`DELETE FROM platform.rate_counters`)
		w.member(user, base...)
		a := w.request(cookie, req.method, req.suffix, req.body)
		b := w.p.Do(paneltest.Request{Method: req.method, Path: "/api/client/servers/" + w.server + "/schedules" + req.suffix, Headers: bearer, Body: req.body})
		want := 403
		if incomplete[req.name] {
			want = 422
		}
		if a.Status != want || b.Status != want {
			t.Errorf("%s: session %d %s, account key %d %s, want %d", req.name, a.Status, a.Body, b.Status, b.Body, want)
		}
	}
	if after := w.text(`SELECT string_agg(to_jsonb(t)::text, '|' ORDER BY id) FROM schedules.tasks t WHERE schedule_id=$1`, v.ID); after != before {
		t.Errorf("tasks changed:\n%s\n%s", before, after)
	}
	if w.count(`SELECT count(*) FROM schedules.runs`) != 0 {
		t.Error("a run exists")
	}
	// The key of a member with the permission works like the session.
	w.member(user, append(slices.Clone(base), "server.files.delete")...)
	w.exec(`DELETE FROM platform.rate_counters`)
	if r := w.p.Do(paneltest.Request{Method: "POST", Path: "/api/client/servers/" + w.server + "/schedules/" + v.ID + "/execute", Headers: bearer}); r.Status != 202 {
		t.Errorf("execute with the permission: %d %s", r.Status, r.Body)
	}
}

// The owner of another server reaches neither the schedule nor its task, also
// not through their own server.
//
// Task: TASK-0622 AC-05
func TestAttackDeleteFilesOtherServer(t *testing.T) {
	w := setupV113(t)
	v := w.save("@daily", []any{deleteFiles(1, false, "logs")})
	mallory := w.p.CreateUser("mallory", false)
	own, _ := w.p.CreateServer(w.p.Login(w.root), w.d.NodeID, mallory.ID)
	w.exec(`UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='running' WHERE id=$1`, own)
	cookie := w.p.Login(mallory)
	for _, server := range []string{own, w.server} {
		for _, req := range []struct {
			method, suffix string
			body           any
		}{
			{"GET", "/" + v.ID, nil}, {"GET", "/" + v.ID + "/export", nil}, {"GET", "/" + v.ID + "/runs", nil},
			{"POST", "/" + v.ID + "/execute", nil},
			{"PATCH", "/" + v.ID, map[string]any{"name": "x"}},
			{"PATCH", "/" + v.ID + "/tasks/" + v.Tasks[0].ID, map[string]any{"payload": map[string]any{"delete_files": []string{"world"}}}},
			{"POST", "/" + v.ID + "/tasks", deleteFiles(2, false, "world")},
			{"DELETE", "/" + v.ID, nil},
		} {
			w.exec(`DELETE FROM platform.rate_counters`)
			res := w.p.Do(paneltest.Request{Method: req.method, Path: "/api/client/servers/" + server + "/schedules" + req.suffix, Cookie: cookie, Body: req.body})
			if res.Status != 404 {
				t.Errorf("%s %s: %d %s", req.method, req.suffix, res.Status, res.Body)
			}
		}
	}
	if _, err := w.s.Execute(t.Context(), authz.Subject{UserID: mallory.ID}, own, v.ID); err == nil {
		t.Error("executed through another server")
	}
	if w.deletions() != 0 || w.count(`SELECT count(*) FROM schedules.runs`) != 0 {
		t.Error("something ran")
	}
}
