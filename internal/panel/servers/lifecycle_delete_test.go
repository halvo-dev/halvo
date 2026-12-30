package servers_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// sentCommand is one command handed to a node stream.
type sentCommand struct {
	node string
	cmd  *daemonv1.Command
}

// recordingSender records the delivery job's sends (S-04: the node stream).
type recordingSender struct {
	mu   sync.Mutex
	sent []sentCommand
}

func (r *recordingSender) Send(_ context.Context, nodeID string, cmd *daemonv1.Command) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, sentCommand{nodeID, cmd})
	return nil
}

func (r *recordingSender) last() sentCommand {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent[len(r.sent)-1]
}

// deletion reads the stored deletion state of a server ("" for none).
func (w *lw) deletion(serverID string) (state string, code *string, attempts int, retry *time.Time) {
	w.t.Helper()
	var st *string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT deletion_state, deletion_error_code, deletion_attempts, deletion_retry_at
		FROM servers.servers WHERE id = $1`, serverID).Scan(&st, &code, &attempts, &retry); err != nil {
		w.t.Fatal(err)
	}
	return str(st), code, attempts, retry
}

func (w *lw) del(serverID string, force bool) paneltest.Response {
	q := "?force=false"
	if force {
		q = "?force=true"
	}
	return w.do(w.admin, http.MethodDelete, w.adminPath(serverID, q), nil)
}

func (w *lw) mustDelete(serverID string, force bool) string {
	w.t.Helper()
	res := w.del(serverID, force)
	if res.Status != http.StatusAccepted {
		w.t.Fatalf("delete %s force=%v: %d %s", serverID, force, res.Status, res.Body)
	}
	return commandID(w.t, res)
}

func (w *lw) openDeletes(serverID string) int {
	return w.count("SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'delete' AND status IN ('pending', 'sent', 'accepted')", serverID)
}

func (w *lw) exists(serverID string) bool {
	return w.count("SELECT count(*) FROM servers.servers WHERE id = $1", serverID) == 1
}

// SPEC-0005 AC-21, AC-44 deletion part (D32, D45, D49, D62, S-03, S-04):
// a normal delete (pending, revocation, DeleteServer, client 404 at once,
// allocations still assigned), its failure (failed with the code), the
// automatic re-queue after the backoff, the admin retry, its success
// (allocations free with notes cleared, the rows gone in the order of D45);
// DeleteServer is sent only on the server's node stream and a result of
// another node changes nothing.
// AC: SPEC-0005 AC-21
// AC: SPEC-0005 AC-44
func TestDeleteNormal(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	rec := &recordingSender{}
	w.p.App.Servers.SetSender(rec)
	w.mustAllocs("203.0.113.9", "25565-25566")
	a1, a2 := w.alloc("203.0.113.9", 25565), w.alloc("203.0.113.9", 25566)
	srv := w.mustCreateWith(explicit(a1, a2), map[string]any{"owner_id": w.owner.ID})
	wantStatus(t, "notes", w.client(w.ownerSession, http.MethodPatch, srv, "/"+a2, map[string]any{"notes": "geyser"}), http.StatusOK, "")
	mate, mateSession := w.user("mate")
	w.member(srv, mate, "server.console.read")
	gg, entries := w.grantGeneration(srv)

	cmd := w.mustDelete(srv, false)
	if st, _, _, _ := w.deletion(srv); st != "pending" {
		t.Fatalf("deletion state %s", st)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerDelete, activitytest.Server(srv), activitytest.HasSubject("server", srv),
		activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"command_id": cmd, "force": false}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerAllocationUpdate, activitytest.Server(srv), activitytest.HasSubject("allocation", a2),
		activitytest.Actor(genactivity.UserActor, w.owner.ID), activitytest.Props(map[string]any{"ip": "203.0.113.9", "port": 25566, "changed": []string{"notes"}}))
	if gg2, e2 := w.grantGeneration(srv); gg2 != gg+1 || e2 != entries+1 {
		t.Fatalf("delete revocation: gg %d→%d entries %d→%d", gg, gg2, entries, e2)
	}
	for who, cookie := range map[string]string{"owner": w.ownerSession, "subuser": mateSession, "root": w.admin} {
		wantStatus(t, who+" GET", w.do(cookie, http.MethodGet, w.clientPath(srv, ""), nil), http.StatusNotFound, "not_found")
	}
	if h := w.hold(a1); str(h.Server) != srv {
		t.Fatal("a pending deletion released its allocations")
	}
	var admin struct {
		Deletion *struct {
			State string  `json:"state"`
			Type  *string `json:"error_type"`
		} `json:"deletion"`
	}
	w.do(w.admin, http.MethodGet, w.adminPath(srv, ""), nil).JSON(t, &admin)
	if admin.Deletion == nil || admin.Deletion.State != "pending" || admin.Deletion.Type != nil {
		t.Fatalf("AdminServer.deletion %+v", admin.Deletion)
	}
	// Repeating the normal delete returns the open command (one attempt).
	if again := w.mustDelete(srv, false); again != cmd {
		t.Fatalf("a repeated delete queued %s besides %s", again, cmd)
	}
	wantStatus(t, "details while deleting", w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/details"), map[string]any{"name": "x"}), http.StatusConflict, "server_deleting")
	wantStatus(t, "startup while deleting", w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"), map[string]any{"expected_generation": w.config(srv)}), http.StatusConflict, "server_deleting")
	wantStatus(t, "suspend while deleting", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": true}), http.StatusConflict, "server_deleting")

	// S-04: DeleteServer goes to the server's node only.
	if _, err := w.p.App.Servers.Deliver(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}
	if s := rec.last(); s.node != w.d.NodeID || s.cmd.GetDeleteServer().GetServerId() != srv || s.cmd.GetCommandId() != cmd {
		t.Fatalf("delivered %+v", s)
	}
	// A result of another node is dropped.
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	if _, err := w.p.App.NodeLink.Process(context.Background(), other.NodeID, int64(other.Epoch), paneltest.Result(cmd, "")); err != nil { //nolint:gosec // epoch ≥ 1
		t.Fatal(err)
	}
	if !w.exists(srv) {
		t.Fatal("another node's result deleted the server")
	}

	// Failure: failed with the code, re-queued only after 2^1 minutes.
	w.mustProcess(paneltest.Result(cmd, "runtime_failed"))
	st, code, attempts, retry := w.deletion(srv)
	if st != "failed" || str(code) != "runtime_failed" || attempts != 1 || retry == nil || !retry.Equal(w.p.Clock.Now().Add(2*time.Minute)) {
		t.Fatalf("after failure: %s %s %d %v", st, str(code), attempts, retry)
	}
	w.do(w.admin, http.MethodGet, w.adminPath(srv, ""), nil).JSON(t, &admin)
	if admin.Deletion == nil || admin.Deletion.State != "failed" || str(admin.Deletion.Type) != "urn:halvo:problem:runtime_failed" {
		t.Fatalf("AdminServer.deletion after failure %+v", admin.Deletion)
	}
	w.mustHello(nil)
	if n := w.openDeletes(srv); n != 0 {
		t.Fatal("re-queued before the backoff")
	}
	w.p.Clock.Advance(2 * time.Minute)
	w.mustHello(nil)
	if n := w.openDeletes(srv); n != 1 {
		t.Fatalf("after the backoff: %d open deletes", n)
	}
	retryCmd := w.lastCommand(srv, "delete")
	// The second failure doubles the backoff (2^2 minutes).
	w.mustProcess(paneltest.Result(retryCmd, "storage_failed"))
	if _, _, attempts, retry := w.deletion(srv); attempts != 2 || !retry.Equal(w.p.Clock.Now().Add(4*time.Minute)) {
		t.Fatalf("second failure: %d %v", attempts, retry)
	}
	// An admin retry queues at once.
	retryCmd = w.mustDelete(srv, false)
	if st, code, _, retry := w.deletion(srv); st != "pending" || code != nil || retry != nil {
		t.Fatalf("admin retry: %s %v %v", st, code, retry)
	}

	// Success: allocations free with notes cleared, every row gone.
	w.mustProcess(paneltest.Result(retryCmd, ""))
	if w.exists(srv) {
		t.Fatal("the server row survived a successful delete")
	}
	for _, id := range []string{a1, a2} {
		if h := w.hold(id); h.Server != nil || h.HoldServer != nil || h.Notes != nil {
			t.Fatalf("allocation %s after delete: %+v", id, h)
		}
	}
	for table, n := range map[string]int{
		"variables": w.count("SELECT count(*) FROM servers.server_variables WHERE server_id = $1", srv),
		"subusers":  w.count("SELECT count(*) FROM authz.subusers WHERE server_id = $1", srv),
		"commands":  w.count("SELECT count(*) FROM servers.commands WHERE server_id = $1", srv),
	} {
		if n != 0 {
			t.Fatalf("%d %s rows left", n, table)
		}
	}
	// A late duplicate of the result is dropped.
	w.mustProcess(paneltest.Result(retryCmd, ""))
	wantStatus(t, "admin GET after delete", w.do(w.admin, http.MethodGet, w.adminPath(srv, ""), nil), http.StatusNotFound, "not_found")
}

// SPEC-0005 AC-21 force part (D32, D44, D49): force on a pending and on a
// failed deletion releases the desired holders and the subusers at once,
// keeps the running holds, hides the tombstone from every list and
// getAdminServer, re-queues DeleteServer once per missing open command and
// deletes the tombstone on success. The external ID is free with the force, not
// before: nobody finds the tombstone or can change it.
// AC: SPEC-0005 AC-21
// Task: TASK-0528
func TestDeleteForce(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "25565-25567")
	b1, b2, b3 := w.alloc("203.0.113.9", 25565), w.alloc("203.0.113.9", 25566), w.alloc("203.0.113.9", 25567)
	srv := w.mustCreateWith(explicit(b1), map[string]any{"owner_id": w.owner.ID, "external_id": "billing:42"})
	// A running container binds b1.
	start := w.start(srv)
	w.accept(start)
	gen, hash := w.specHash(srv)
	w.mustProcess(w.startResult(start, srv, gen, hash, "c-1"))
	w.wantHold("running", b1, srv, "running")
	mate, _ := w.user("mate")
	w.member(srv, mate, "server.console.read")

	w.mustDelete(srv, false)
	again := map[string]any{"owner_id": w.owner.ID, "external_id": "billing:42"}
	res := w.createWith(explicit(b2), again)
	wantStatus(t, "the external ID of a server that waits for its deletion", res, http.StatusConflict, "conflict")
	wantPointer(t, res, "/external_id")
	cmd := w.mustDelete(srv, true)
	if st, _, _, _ := w.deletion(srv); st != "forced" {
		t.Fatalf("force on pending: %s", st)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerDelete, activitytest.Server(srv), activitytest.Prop("force", true))
	// An admin outside the server: actor_is_admin (D4).
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerPowerStart, activitytest.Server(srv), activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Admin(true))
	if h := w.hold(b1); h.Server != nil || str(h.State) != "releasing" || str(h.HoldServer) != srv {
		t.Fatalf("b1 after force: %+v", h)
	}
	if n := w.count("SELECT count(*) FROM authz.subusers WHERE server_id = $1", srv); n != 0 {
		t.Fatal("force kept the subusers")
	}
	if p := w.text("SELECT primary_allocation_id FROM servers.servers WHERE id = $1", srv); p != nil {
		t.Fatal("force kept the primary")
	}
	// b1 stays unavailable while the old container may bind it.
	wantStatus(t, "external ID of a tombstone", w.do(w.admin, http.MethodGet, "/api/application/servers/by-external-id/billing:42/lookup", nil), http.StatusNotFound, "not_found")
	other := w.mustCreateWith(explicit(b2), again)
	wantStatus(t, "assign the held allocation", w.build(other, map[string]any{"add_ids": []string{b1}}), http.StatusConflict, "allocation_in_use")
	// Hidden from every list and getAdminServer.
	res = w.do(w.admin, http.MethodGet, "/api/application/servers?limit=100", nil)
	if res.Status != http.StatusOK || containsID(res, srv) {
		t.Fatalf("tombstone in the admin list: %s", res.Body)
	}
	if containsID(w.do(w.ownerSession, http.MethodGet, "/api/client/servers", nil), srv) {
		t.Fatal("tombstone in the client list")
	}
	wantStatus(t, "getAdminServer of a tombstone", w.do(w.admin, http.MethodGet, w.adminPath(srv, ""), nil), http.StatusNotFound, "not_found")
	tombs, err := w.p.App.Servers.NodeTombstones(context.Background(), paneltest.Subject(w.root), w.d.NodeID)
	if err != nil || len(tombs) != 1 || tombs[0].ID != srv {
		t.Fatalf("node tombstones %v %v", tombs, err)
	}
	wantStatus(t, "normal delete of a tombstone", w.del(srv, false), http.StatusConflict, "conflict")
	if repeated := w.mustDelete(srv, true); repeated != cmd {
		t.Fatal("a repeated force queued a second attempt")
	}

	// A failed attempt stays forced and is re-queued once after its backoff.
	w.mustProcess(paneltest.Result(cmd, "runtime_failed"))
	if st, code, attempts, _ := w.deletion(srv); st != "forced" || code != nil || attempts != 1 {
		t.Fatalf("forced after failure: %s %v %d", st, code, attempts)
	}
	w.p.Clock.Advance(2 * time.Minute)
	w.mustHello(nil)
	w.mustHello(nil)
	if n := w.openDeletes(srv); n != 1 {
		t.Fatalf("reconciliation queued %d", n)
	}
	cmd = w.lastCommand(srv, "delete")
	// The sweep queues nothing while one is open.
	if err := w.p.App.Servers.SweepDeletions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := w.openDeletes(srv); n != 1 {
		t.Fatalf("sweep duplicated: %d", n)
	}
	w.mustProcess(paneltest.Result(cmd, ""))
	if w.exists(srv) {
		t.Fatal("tombstone survived the daemon's confirmation")
	}
	if id := w.text("SELECT external_id FROM servers.servers WHERE id = $1", other); str(id) != "billing:42" {
		t.Errorf("the new server has the external ID %q", str(id))
	}
	w.wantHold("b1 after the confirmation", b1, "", "")

	// Force on a failed deletion.
	srv3 := w.mustCreateWith(explicit(b3), map[string]any{"owner_id": w.owner.ID})
	c3 := w.mustDelete(srv3, false)
	w.mustProcess(paneltest.Result(c3, "runtime_failed"))
	c3b := w.mustDelete(srv3, true)
	if st, _, _, _ := w.deletion(srv3); st != "forced" || c3b == c3 {
		t.Fatalf("force on failed: %s %s", st, c3b)
	}
	if h := w.hold(b3); h.Server != nil {
		t.Fatal("force on failed kept the desired holder")
	}
	// The released allocation is free for another server at once.
	wantStatus(t, "assign a released allocation", w.build(other, map[string]any{"add_ids": []string{b3}}), http.StatusOK, "")
}

func containsID(res paneltest.Response, id string) bool {
	return strings.Contains(string(res.Body), id)
}

// SPEC-0005 AC-44 deletion part (D45): the delete paths succeed in their
// order (TestDeleteNormal, TestDeleteForce); the wrong order fails at the
// statement, not at commit: releasing the primary before the server's
// primary is cleared, and deleting the server row while an allocation
// still names it.
// AC: SPEC-0005 AC-44
func TestDeleteForeignKeyOrder(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "25565")
	a := w.alloc("203.0.113.9", 25565)
	srv := w.mustCreateWith(explicit(a), map[string]any{"owner_id": w.owner.ID})
	ctx := context.Background()
	for name, stmts := range map[string][]string{
		"release before the primary":       {"UPDATE infra.allocations SET server_id = NULL WHERE id = '" + a + "'"},
		"server row before the allocation": {"UPDATE servers.servers SET primary_allocation_id = NULL WHERE id = '" + srv + "'", "DELETE FROM servers.servers WHERE id = '" + srv + "'"},
	} {
		tx, err := w.p.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var failed int
		for i, sql := range stmts {
			if _, err := tx.Exec(ctx, sql); err != nil {
				failed = i + 1
				break
			}
		}
		_ = tx.Rollback(ctx)
		if failed != len(stmts) {
			t.Fatalf("%s: statement %d of %d failed, want the last one", name, failed, len(stmts))
		}
	}
}

// SPEC-0005 AC-46 (D49): the DeleteServer result is lost, the node
// reconnects more than an hour later with no command and no observation,
// the panel queues a new DeleteServer from its own records, the daemon
// succeeds idempotently and the server is removed; more than 100 pending
// deletions are worked off across Hello and the sweep; another node's
// Hello queues nothing for them (S-04).
// AC: SPEC-0005 AC-46
func TestDeleteReconciliation(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	cmd := w.mustDelete(srv, false)
	w.accept(cmd)
	// The result is lost: past the execution deadline and the grace the
	// sweep marks the command lost; the deletion failed and backs off.
	w.p.Clock.Advance(time.Minute + servers.LostGrace + time.Second)
	if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, code, _, _ := w.deletion(srv); st != "failed" || str(code) != "command_lost" {
		t.Fatalf("after the lost result: %s %s", st, str(code))
	}
	w.p.Clock.Advance(time.Hour + time.Minute)
	if _, err := w.hello(func(r *daemonv1.HelloRequest) { r.Servers, r.Commands = nil, nil }); err != nil {
		t.Fatal(err)
	}
	if n := w.openDeletes(srv); n != 1 {
		t.Fatalf("reconnect queued %d deletes", n)
	}
	w.mustProcess(paneltest.Result(w.lastCommand(srv, "delete"), ""))
	if w.exists(srv) {
		t.Fatal("the server survived the reconciled delete")
	}

	// 120 pending deletions without commands (inserted directly).
	ctx := context.Background()
	var pending []string
	for range 120 {
		id := ids.New(ids.Server)
		pending = append(pending, id)
		w.exec(`INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation, provisioning,
			runtime_state, observed_generation, created_at, deletion_state) VALUES ($1, 'p', $2, $3, 'halvo-test-server', 512, 50, 1024, 1, 'ready',
			'offline', 1, now(), 'pending')`, id, w.d.NodeID, w.owner.ID)
	}
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	if n := w.count("SELECT count(*) FROM servers.commands WHERE action = 'delete' AND status = 'pending'"); n != 0 {
		t.Fatalf("another node's Hello queued %d", n)
	}
	w.mustHello(nil)
	if n := w.count("SELECT count(*) FROM servers.commands WHERE action = 'delete' AND node_id = $1 AND status = 'pending'", w.d.NodeID); n != servers.MaxReconcilePerHello {
		t.Fatalf("one Hello queued %d", n)
	}
	if err := w.p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range pending {
		if n := w.openDeletes(id); n != 1 {
			t.Fatalf("%s has %d open deletes after Hello and sweep", id, n)
		}
	}
}

// SPEC-0005 AC-12 (D62): the automatic re-queue backoff is 2^n minutes for
// n failed attempts, at most 6 hours.
// AC: SPEC-0005 AC-12
func TestDeleteBackoff(t *testing.T) {
	t.Parallel()
	for n, want := range map[int32]time.Duration{0: 0, 1: 2 * time.Minute, 2: 4 * time.Minute, 5: 32 * time.Minute,
		8: 256 * time.Minute, 9: 6 * time.Hour, 40: 6 * time.Hour} {
		if got := servers.DeleteBackoff(n); got != want {
			t.Errorf("DeleteBackoff(%d) = %v, want %v", n, got, want)
		}
	}
}
