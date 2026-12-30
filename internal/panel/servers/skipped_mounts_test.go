package servers_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// skips is a list of the node from pairs of mount and reason.
func skips(pairs ...string) []*daemonv1.SkippedMount {
	var out []*daemonv1.SkippedMount
	for pair := range slices.Chunk(pairs, 2) {
		out = append(out, &daemonv1.SkippedMount{MountId: pair[0], Reason: pair[1]})
	}
	return out
}

func skippedReport(server string, list []*daemonv1.SkippedMount) *daemonv1.ConnectRequest {
	return runtimeMessage(&daemonv1.ServerRuntimeReport{ServerId: server, SkippedMounts: list})
}

// reasons are the skipped mounts in a list of a server, which has no path of
// the host in it (list).
func (w *mw) reasons(cookie, path string) map[string]string {
	w.t.Helper()
	out := map[string]string{}
	for id, m := range w.list(cookie, path) {
		if m.SkippedReason != nil {
			out[id] = *m.SkippedReason
		}
	}
	return out
}

func (w *mw) wantSkipped(when, srv string, want map[string]string) {
	w.t.Helper()
	if got := w.reasons(w.admin, w.adminPath(srv, "/mounts")); !maps.Equal(got, want) {
		w.t.Errorf("%s: skipped %v, want %v", when, got, want)
	}
}

// started starts the server and answers with the mounts that its node left out.
func (w *mw) started(srv string, list []*daemonv1.SkippedMount) {
	w.t.Helper()
	res := w.power(w.admin, srv, "start")
	wantStatus(w.t, "start", res, http.StatusAccepted, "")
	r := paneltest.ResultMsg(commandID(w.t, res), "")
	r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{"x"}, SkippedMounts: list}
	w.mustProcess(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}})
}

// mountsOn is mw with a node that has this version of NodeLink.
func mountsOn(t *testing.T, contract string) *mw {
	t.Helper()
	w := newMW(t)
	w.d.Contract = contract
	w.d.MustHello(t)
	return w
}

// A node below NodeLink v1.13 names the mounts in the outcome of a start. The
// note is on the mount until a start has all of them, or until somebody takes
// the mount off the server.
//
// Task: TASK-0677 AC-01
func TestSkippedMountsOfAStart(t *testing.T) {
	t.Parallel()
	w := mountsOn(t, "v1.12")
	srv := w.newServer()
	maps1 := w.mount(map[string]any{"name": "maps", "target_path": "/mnt/maps"})
	data := w.mount(map[string]any{"name": "data", "target_path": "/mnt/data", "read_only": false})
	free := w.mount(map[string]any{"name": "free", "target_path": "/mnt/free"})
	wantStatus(t, "set", w.setMounts(srv, maps1, data), http.StatusOK, "")
	w.wantSkipped("before a start", srv, map[string]string{})

	w.started(srv, skips(maps1, "mount_invalid", data, "mount_shares_filesystem", free, "mount_invalid"))
	w.wantSkipped("a start without them", srv, map[string]string{maps1: "mount_invalid", data: "mount_shares_filesystem"})

	// A changed mount is still missing in the running container.
	wantStatus(t, "patch", w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+maps1, map[string]any{"source_path": "/srv/halvo/mounts/other"}), http.StatusOK, "")
	wantStatus(t, "off", w.setMounts(srv, maps1), http.StatusOK, "")
	wantStatus(t, "on again", w.setMounts(srv, maps1, data), http.StatusOK, "")
	w.wantSkipped("changed mounts", srv, map[string]string{maps1: "mount_invalid"})

	// The report of a later minor counts only for a node that negotiated it.
	w.mustProcess(skippedReport(srv, nil))
	w.wantSkipped("a field that the node does not have", srv, map[string]string{maps1: "mount_invalid"})

	w.started(srv, nil)
	w.wantSkipped("a start with all of them", srv, map[string]string{})
}

// A v1.13 node reports the mounts with the runtime state, also after a start
// that it made by itself. Only the node of the server is believed (S-04), what
// does not fit costs nothing else in the report, and a report without news
// writes no row.
//
// Task: TASK-0677 AC-01
func TestSkippedMountsOfAReport(t *testing.T) {
	w := mountsOn(t, "v1.13")
	srv := w.newServer()
	one := w.mount(map[string]any{"name": "one", "target_path": "/mnt/one"})
	two := w.mount(map[string]any{"name": "two", "target_path": "/home/container/two", "source_path": "/srv/halvo/mounts/two"})
	w.exec(`INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) SELECT $1, unnest($2::text[]), 'admin', now()`, srv, []string{one, two})
	both := map[string]string{one: "mount_invalid", two: "mount_not_allowed"}
	w.mustProcess(skippedReport(srv, skips(one, "mount_invalid", two, "mount_not_allowed")))
	w.wantSkipped("a report", srv, both)

	// Every write of a row changes its xmin.
	versions := func() string {
		return str(w.text(`SELECT string_agg(xmin::text, ' ' ORDER BY mount_id) FROM servers.server_mounts WHERE server_id = $1`, srv))
	}
	before := versions()
	w.mustProcess(skippedReport(srv, skips(two, "mount_not_allowed", one, "mount_invalid")))
	if after := versions(); after != before {
		t.Errorf("a report without news wrote rows: %s, before %s", after, before)
	}

	other := w.p.EnrollNode("elsewhere")
	other.Contract = "v1.13"
	other.MustHello(t)
	for _, list := range [][]*daemonv1.SkippedMount{nil, skips(one, "mount_shares_filesystem")} {
		runtimeOf(t, w.p, other, skippedReport(srv, list).GetNodeRuntime())
		w.wantSkipped("a report of another node", srv, both)
	}

	// The outcome of a start is older than what the node reports.
	w.started(srv, nil)
	w.wantSkipped("the outcome of a start", srv, both)

	// The rest of a report applies whatever the list has in it: a code of a
	// later minor, mounts that the server does not have, more than the bound.
	long := skips(one, "mount_on_fire", "mnt_bad", "mount_invalid", ids.New(ids.Mount), "mount_invalid")
	for len(long) < infra.MaxServerMounts {
		long = append(long, skips(ids.New(ids.Mount), "mount_invalid")...)
	}
	long = append(long, skips(two, "mount_not_allowed")...)
	msg := skippedReport(srv, long)
	msg.GetServerRuntime().ConsoleDetached = true
	w.mustProcess(msg)
	w.wantSkipped("a list that does not fit", srv, map[string]string{one: "mount_invalid"})
	if w.server(srv)["console_detached"] != true {
		t.Error("the rest of the report is lost")
	}
	logged := w.p.Logs.String()
	if want := fmt.Sprintf(`"ignored":%d,"unknown_reasons":1`, infra.MaxServerMounts); !strings.Contains(logged, want) {
		t.Errorf("the log does not have %s", want)
	}
	if strings.Contains(logged, "mount_on_fire") {
		t.Error("a text of the node is in the log")
	}

	// A crash time from the future drops the crash, not the mounts.
	future := skippedReport(srv, skips(two, "mount_not_allowed"))
	future.GetServerRuntime().LastCrashAt = timestamppb.New(w.p.Clock.Now().Add(servers.MaxRuntimeSkew + time.Second))
	future.GetServerRuntime().RestartDecision = daemonv1.RestartDecision_RESTART_DECISION_RESTARTED
	w.mustProcess(future)
	w.wantSkipped("a crash time from the future", srv, map[string]string{two: "mount_not_allowed"})

	w.mustProcess(skippedReport(srv, nil))
	w.wantSkipped("a start with all of them", srv, map[string]string{})
}

// Whoever sees the mounts of a server gets the code of the reason and nothing
// else about it; whoever does not see the server or the mount gets nothing.
//
// Task: TASK-0677 negative case 1
func TestAttackSkippedMountTellsNoHostPath(t *testing.T) {
	t.Parallel()
	w := mountsOn(t, "v1.12")
	srv := w.newServer()
	shared := w.mount(map[string]any{"name": "shared", "target_path": "/mnt/shared", "source_path": "/srv/halvo/mounts/secret-customer"})
	foreign := w.mount(map[string]any{"name": "foreign", "target_path": "/mnt/foreign", "source_path": "/srv/halvo/mounts/other-customer"})
	wantStatus(t, "set", w.setMounts(srv, shared), http.StatusOK, "")
	w.started(srv, skips(shared, "/srv/halvo/mounts/secret-customer is a symlink", foreign, "mount_invalid"))

	reader, stranger := w.p.CreateUser("reader", false), w.p.CreateUser("stranger", false)
	w.member(srv, reader)
	readerCookie, strangerCookie := w.p.Login(reader), w.p.Login(stranger)
	path := w.clientPath(srv, "/mounts")
	res := w.do(readerCookie, http.MethodGet, path, nil)
	wantStatus(t, "reader", res, http.StatusOK, "")
	var body struct {
		Data []map[string]any `json:"data"`
	}
	res.JSON(t, &body)
	want := map[string]any{"mount_id": shared, "name": "shared", "description": "", "target_path": "/mnt/shared", "read_only": true,
		"user_mountable": false, "enabled": true, "skipped_reason": "mount_invalid"}
	if len(body.Data) != 1 || !maps.Equal(body.Data[0], want) {
		t.Errorf("a member sees %v, want %v", body.Data, want)
	}
	for _, p := range []string{path, w.adminPath(srv, "/mounts")} {
		res := w.do(strangerCookie, http.MethodGet, p, nil)
		if res.Status < 400 || strings.Contains(string(res.Body), "mount_invalid") || strings.Contains(string(res.Body), "customer") {
			t.Errorf("a stranger at %s: %d %s", p, res.Status, res.Body)
		}
	}
	if strings.Contains(w.p.Logs.String(), "secret-customer is") {
		t.Error("the text of the node is in the log")
	}
}

// What the node before left out says nothing about the node after a move, in
// both directions.
//
// Task: TASK-0677 AC-01
func TestSkippedMountsAfterAMove(t *testing.T) {
	w := newTW(t)
	mount := w.createMount(map[string]any{"name": "maps", "target_path": "/mnt/maps"})
	w.setMounts(mount)
	skip := func() {
		t.Helper()
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.server_mounts SET skipped_reason = 'mount_invalid' WHERE server_id = $1`, w.srv); err != nil {
			t.Fatal(err)
		}
	}
	noted := func(when string, want bool) {
		t.Helper()
		var got bool
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT skipped_reason IS NOT NULL FROM servers.server_mounts WHERE server_id = $1`, w.srv).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: a note %v, want %v (%v)", when, got, want, err)
		}
	}
	skip()
	id := w.mustStart()
	w.toVerified(id)
	noted("before the move", true)
	w.advance(id)
	w.wantState("committing", id, servers.TransferCommitting)
	noted("on the target", false)

	skip()
	w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
	w.advance(id)
	wantStatus(t, "revert", w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin}), http.StatusAccepted, "")
	w.advance(id)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
	w.advance(id)
	w.sourceReleased(id)
	w.wantState("reverted", id, servers.TransferReverted)
	noted("back on the source", false)
}
