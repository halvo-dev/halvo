package servers_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Audit F-01: the suspension stop expires during a two-minute partition;
// reconnecting with the old running spec must queue a fresh stop.
// AC: SPEC-0005 AC-20
func TestSuspensionReconcilesExpiredStopOnHello(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", srv)
	oldGeneration := w.spec(srv).GetGeneration()
	okStatus(t, "suspend", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]bool{"suspended": true}), http.StatusOK)
	first := w.lastCommand(srv, "stop")
	w.p.Clock.Advance(2 * time.Minute)
	if _, err := w.p.App.Servers.Deliver(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	if status := str(w.text("SELECT status FROM servers.commands WHERE id = $1", first)); status != "expired" {
		t.Fatalf("partition stop: %s, want expired", status)
	}
	obs := func(state daemonv1.ServerState) {
		w.mustHello(func(r *daemonv1.HelloRequest) {
			r.Servers = []*daemonv1.ServerObservation{{ServerId: srv, State: state, ObservedGeneration: oldGeneration}}
		})
	}
	obs(daemonv1.ServerState_SERVER_STATE_RUNNING)
	retry := w.lastCommand(srv, "stop")
	if retry == first {
		t.Fatal("reconnected suspended server is still running with only its expired stop")
	}
	if n := w.count("SELECT count(*) FROM river_job WHERE args->>'command_id' = $1", retry); n != 1 {
		t.Fatalf("retry outbox jobs: %d, want 1", n)
	}
	obs(daemonv1.ServerState_SERVER_STATE_RUNNING)
	if n := w.openCount(srv, "stop"); n != 2 {
		t.Fatalf("repeated Hello queued duplicate stops: %d", n)
	}
	rec := &recordingSender{}
	w.p.App.Servers.SetSender(rec)
	if _, err := w.p.App.Servers.Deliver(context.Background(), retry); err != nil {
		t.Fatal(err)
	}
	if sent := rec.last(); sent.node != w.d.NodeID || sent.cmd.GetStopServer().GetServerId() != srv {
		t.Fatalf("reconciled stop delivery: %+v", sent)
	}
	w.mustProcess(paneltest.Result(retry, ""))
	obs(daemonv1.ServerState_SERVER_STATE_OFFLINE)
	if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := w.openCount(srv, "stop"); n != 2 {
		t.Fatalf("offline suspended server queued another stop: %d", n)
	}
}

// A successful stop result is not an offline observation. Failed, expired and
// lost attempts all need another stop, while an open stop/kill suppresses it.
// AC: SPEC-0005 AC-20
func TestSuspensionSweepRetriesUntilOffline(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"running", "starting", "stopping", "unknown"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srv := w.ownedServer(nil)
			w.exec("UPDATE servers.servers SET runtime_state = $2 WHERE id = $1", srv, state)
			okStatus(t, "suspend", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]bool{"suspended": true}), http.StatusOK)
			sweep := func(want int) {
				t.Helper()
				if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
					t.Fatal(err)
				}
				if n := w.openCount(srv, "stop"); n != want {
					t.Fatalf("stop commands: %d, want %d", n, want)
				}
			}
			sweep(1) // pending stop: no duplicate
			first := w.lastCommand(srv, "stop")
			w.mustProcess(paneltest.Result(first, "internal"))
			sweep(2) // failed stop
			second := w.lastCommand(srv, "stop")
			w.accept(second)
			sweep(2) // accepted stop: no duplicate
			w.p.Clock.Advance(2 * time.Minute)
			sweep(3) // lost accepted stop
			if code := str(w.text("SELECT error_code FROM servers.commands WHERE id = $1", second)); code != "command_lost" {
				t.Fatalf("lost stop: %s", code)
			}
			w.p.Clock.Advance(2 * time.Minute)
			sweep(4) // expired pending stop
			fourth := w.lastCommand(srv, "stop")
			w.mustProcess(paneltest.Result(fourth, ""))
			sweep(5) // success alone is not an offline observation
			w.offline(srv)
			sweep(5)
		})
	}
}

// Hello must not wait for the periodic sweep to expire an undelivered stop,
// and another node cannot reconcile the suspended server through its Hello.
// AC: SPEC-0005 AC-20
func TestSuspensionHelloExpiryAndNodeIsolation(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", srv)
	okStatus(t, "suspend", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]bool{"suspended": true}), http.StatusOK)
	w.p.Clock.Advance(2 * time.Minute)
	other := w.p.EnrollNode("other")
	if _, err := other.Hello([]*daemonv1.ServerObservation{{ServerId: srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}, nil); err != nil {
		t.Fatal(err)
	}
	if n := w.openCount(srv, "stop"); n != 1 {
		t.Fatalf("foreign Hello queued %d stops", n)
	}
	// Missing from its own snapshot means unknown, never confirmed offline.
	w.mustHello(nil)
	if n := w.openCount(srv, "stop"); n != 2 {
		t.Fatalf("Hello without an intervening expiry sweep queued %d stops, want 2", n)
	}
	for range 2 {
		w.p.Clock.Advance(2 * time.Minute)
		w.mustHello(func(r *daemonv1.HelloRequest) {
			r.Servers = []*daemonv1.ServerObservation{{ServerId: srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}
		})
	}
	if n := w.openCount(srv, "stop"); n != 4 {
		t.Fatalf("successive lost deliveries did not retry: %d", n)
	}
}

// A current Hello's open command remains authoritative even beyond its
// deadline; the reconciler must not fight an executing stop or kill.
// AC: SPEC-0005 AC-20
func TestSuspensionHelloOpenKillAndConcurrentSweep(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET suspended_at = now(), runtime_state = 'running' WHERE id = $1", srv)
	stop := commandID(t, w.power(w.admin, srv, "kill"))
	deadline := w.p.Clock.Now().Add(time.Minute)
	w.p.Clock.Advance(2 * time.Minute)
	hello := func() error {
		_, err := w.hello(func(r *daemonv1.HelloRequest) {
			r.Servers = []*daemonv1.ServerObservation{{ServerId: srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}
			r.Commands = []*daemonv1.CommandStatus{{CommandId: stop, Open: true, ExecutionDeadline: timestamppb.New(deadline)}}
		})
		return err
	}
	if err := hello(); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := w.openCount(srv, "stop"); n != 0 {
		t.Fatalf("an open kill was duplicated by %d stops", n)
	}
	w.mustProcess(paneltest.Result(stop, "internal"))
	ready := make(chan struct{})
	done := make(chan error, 2)
	go func() { <-ready; _, err := w.hello(nil); done <- err }()
	go func() { <-ready; done <- w.p.App.Servers.Sweep(context.Background()) }()
	close(ready)
	for range 2 {
		if err := paneltest.Outcome(t, done); err != nil {
			t.Fatal(err)
		}
	}
	if n := w.openCount(srv, "stop"); n != 1 {
		t.Fatalf("concurrent Hello/sweep queued %d stops, want 1", n)
	}
}

// D76 is a narrow recovery permission: no owner, subuser, delegated admin,
// scoped API key or scheduled action gets the root-admin exception.
// AC: SPEC-0005 AC-20
// AC: SPEC-0005 AC-22
func TestSuspendedPowerAuthorization(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET suspended_at = now(), runtime_state = 'running' WHERE id = $1", srv)
	mate, cookie := w.user("mate")
	w.member(srv, mate, "server.power.stop")
	root := paneltest.Subject(w.root)
	name, perms, scope := "suspension admin", []string{"admin.servers.suspend"}, authz.AllNodes()
	role, err := w.p.App.Roles.Create(context.Background(), root, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), root, w.owner.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	// Role changes revoke existing sessions (S-03); exercise the delegated
	// admin's current session rather than its revoked owner session.
	w.ownerSession = w.p.Login(w.owner)
	for _, action := range []string{"start", "restart", "stop", "kill"} {
		for _, session := range []string{w.ownerSession, cookie} {
			wantStatus(t, "non-root "+action, w.power(session, srv, action), http.StatusConflict, "server_suspended")
		}
		if action == "start" || action == "restart" {
			wantStatus(t, "root "+action, w.power(w.admin, srv, action), http.StatusConflict, "server_suspended")
			if _, err := w.p.App.Servers.SystemPower(context.Background(), srv, action); problem.CodeOf(err) != apierrors.ServerSuspended {
				t.Fatalf("CLI %s: %v, want server_suspended", action, err)
			}
			continue
		}
		okStatus(t, "root "+action, w.power(w.admin, srv, action), http.StatusAccepted)
		if _, err := w.p.App.Servers.SystemPower(context.Background(), srv, action); err != nil {
			t.Fatalf("CLI %s: %v", action, err)
		}
		key := authz.NewKeySubject(w.root.ID, ids.New(ids.Key), authz.AccountKey, []string{"server.details.read", "server.power.stop"}, true)
		if _, err := w.p.App.Servers.Power(context.Background(), key, srv, action); problem.CodeOf(err) != apierrors.ServerSuspended {
			t.Fatalf("API key %s: %v, want server_suspended", action, err)
		}
		if err := w.p.App.Servers.ScheduledPower(context.Background(), root, srv, action, ids.New(ids.Command), func(pgx.Tx) error {
			t.Error("a suspended scheduled action linked its effect")
			return nil
		}); problem.CodeOf(err) != apierrors.ServerSuspended {
			t.Fatalf("scheduled %s: %v, want server_suspended", action, err)
		}
	}
}

// Retries roll back with their last-command pointer and River job; neither an
// unsuspended server nor a deleting server may receive a suspension retry.
// AC: SPEC-0005 AC-20
func TestSuspensionReconcileRollbackAndEligibility(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", srv)
	okStatus(t, "suspend", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]bool{"suspended": true}), http.StatusOK)
	first := w.lastCommand(srv, "stop")
	w.mustProcess(paneltest.Result(first, "internal"))
	jobs := w.count("SELECT count(*) FROM river_job")
	forced := errors.New("rollback reconciliation")
	ctx := context.Background()
	err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		if err := w.p.App.Infra.LockNode(ctx, tx, w.d.NodeID); err != nil {
			return err
		}
		if err := w.p.App.Servers.ApplySnapshot(ctx, tx, w.d.NodeID, []*daemonv1.ServerObservation{{ServerId: srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}); err != nil {
			return err
		}
		return forced
	})
	if !errors.Is(err, forced) {
		t.Fatal(err)
	}
	if w.openCount(srv, "stop") != 1 || w.count("SELECT count(*) FROM river_job") != jobs || str(w.text("SELECT last_command_id FROM servers.servers WHERE id = $1", srv)) != first {
		t.Fatal("rolled-back reconciliation left a command, job or last-command pointer")
	}
	okStatus(t, "unsuspend", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]bool{"suspended": false}), http.StatusOK)
	w.mustHello(func(r *daemonv1.HelloRequest) {
		r.Servers = []*daemonv1.ServerObservation{{ServerId: srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}
	})
	if err := w.p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if w.openCount(srv, "stop") != 1 {
		t.Fatal("an unsuspended server received a retry")
	}
	w.exec("UPDATE servers.servers SET suspended_at = now() WHERE id = $1", srv)
	w.mustDelete(srv, false)
	w.mustHello(nil)
	if err := w.p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if w.openCount(srv, "stop") != 1 {
		t.Fatal("a deleting server received a suspension retry")
	}
}

type suspendedPowerReadOnlyGrants struct{}

func (suspendedPowerReadOnlyGrants) Grants(context.Context, authz.Subject, authz.Resource) ([]permissions.Permission, error) {
	return []permissions.Permission{permissions.ServerDetailsRead}, nil
}

// Even the root recovery exception still checks server.power.stop against
// fresh transaction grants; it cannot turn a pre-lock grant into authority.
// AC: SPEC-0005 AC-20
func TestSuspendedPowerUsesFreshGrants(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET suspended_at = now() WHERE id = $1", srv)
	w.p.App.Servers.SetTxGrants(func(db.DBTX) authz.GrantSource { return suspendedPowerReadOnlyGrants{} })
	for _, action := range []string{"stop", "kill"} {
		wantStatus(t, "fresh grants "+action, w.power(w.admin, srv, action), http.StatusForbidden, "forbidden")
		if w.openCount(srv, action) != 0 {
			t.Fatalf("%s was queued without a locked grant", action)
		}
	}
}

type suspensionBarrierClock struct {
	now            func() time.Time
	paused         atomic.Bool
	ready, release chan struct{}
}

func (c *suspensionBarrierClock) Now() time.Time {
	if c.paused.CompareAndSwap(false, true) {
		close(c.ready)
		<-c.release
	}
	return c.now()
}

// A manual stop/kill holds the server before its command insert takes a
// foreign-key KEY SHARE lock on the node. The sweep's node lock must let that
// insert finish while the sweep waits for the server, without a lock cycle.
// AC: SPEC-0005 AC-20
func TestSuspensionSweepAndManualKillLockOrder(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET suspended_at = now(), runtime_state = 'running' WHERE id = $1", srv)
	c := &suspensionBarrierClock{now: w.p.Clock.Now, ready: make(chan struct{}), release: make(chan struct{})}
	w.p.App.Servers.Clock = c
	unblock := func() {
		select {
		case <-c.release:
		default:
			close(c.release)
		}
	}
	t.Cleanup(unblock)
	ctx := context.Background()
	powerDone, sweepDone := make(chan error, 1), make(chan error, 1)
	go func() { _, err := w.p.App.Servers.SystemPower(ctx, srv, "kill"); powerDone <- err }()
	paneltest.Wait(t, c.ready) // power owns the server; no command/FK yet
	go func() { sweepDone <- w.p.App.Servers.Sweep(ctx) }()
	w.p.WaitReadyOrBlocked(t, make(chan struct{})) // sweep owns the node and waits for the server
	unblock()
	if err := paneltest.Outcome(t, powerDone); err != nil {
		t.Errorf("manual kill: %v", err)
	}
	if err := paneltest.Outcome(t, sweepDone); err != nil {
		t.Errorf("suspension sweep: %v", err)
	}
	if n := w.openCount(srv, "stop"); n != 0 {
		t.Fatalf("sweep duplicated the manual kill with %d stops", n)
	}
}

// Requests that already passed their fast checks still see suspension under
// the server lock. The exception does not allow root-admin start/restart.
// AC: SPEC-0005 AC-20
func TestSuspendedPowerRechecksUnderLock(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, action string
		root         bool
		status       int
	}{
		{"owner stop", "stop", false, http.StatusConflict},
		{"owner kill", "kill", false, http.StatusConflict},
		{"root start", "start", true, http.StatusConflict},
		{"root restart", "restart", true, http.StatusConflict},
		{"root stop", "stop", true, http.StatusAccepted},
		{"root kill", "kill", true, http.StatusAccepted},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srv := w.ownedServer(nil)
			cookie := w.ownerSession
			if c.root {
				cookie = w.admin
			}
			ready, release := pauseAtClientChecked(w)
			done := make(chan paneltest.Response, 1)
			go func() { done <- w.power(cookie, srv, c.action) }()
			paneltest.Wait(t, ready)
			okStatus(t, "suspend", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]bool{"suspended": true}), http.StatusOK)
			close(release)
			res := <-done
			w.p.App.Servers.Hooks.Set(nil)
			code := "server_suspended"
			if c.status == http.StatusAccepted {
				code = ""
			}
			wantStatus(t, c.name, res, c.status, code)
		})
	}
}

// TASK-0545: the suspension of every server of a user
// (setAdminUserServersSuspension).

// suspendAll sends the request for the owner.
func (w *lw) suspendAll(cookie, userID string, suspended bool) paneltest.Response {
	return w.do(cookie, http.MethodPut, "/api/application/users/"+userID+"/servers/suspension", map[string]bool{"suspended": suspended})
}

// row is what a suspension can change of a server, as text.
func (w *lw) row(serverID string) string {
	w.t.Helper()
	return str(w.text(`SELECT concat_ws(' ', generation, grant_generation, suspended_at, install_state, runtime_state, last_command_id, deletion_state,
		(SELECT count(*) FROM servers.commands WHERE server_id = s.id),
		(SELECT count(*) FROM authz.revocation_log WHERE server_id = s.id)) FROM servers.servers s WHERE id = $1`, serverID))
}

func (w *lw) rows(serverIDs ...string) (out []string) {
	w.t.Helper()
	for _, id := range serverIDs {
		out = append(out, w.row(id))
	}
	return out
}

func (w *lw) suspended(serverID string) bool {
	w.t.Helper()
	return w.count("SELECT count(*) FROM servers.servers WHERE id = $1 AND suspended_at IS NOT NULL", serverID) == 1
}

// lockOwner stands for auth.Admin.ServersSuspension in the tests that call the
// service: it locks the owner as the real decision does.
func lockOwner(ownerID string) func(ctx context.Context, tx pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SELECT 1 FROM auth.users WHERE id = $1 FOR UPDATE", ownerID)
		return err
	}
}

// Every server of the user takes the state through the single path: the stop
// command, the revocation and the event of each. What already has the state,
// and what belongs to somebody else, stays as it is, and so does a repeated
// call.
//
// Task: TASK-0545 AC-03
func TestSuspendAllServersOfUser(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	offline, running, installing := w.ownedServer(nil), w.ownedServer(nil), w.ownedServer(nil)
	elsewhere := w.ownedServer(map[string]any{"node_id": other.NodeID})
	before := w.ownedServer(nil)
	neighbor, _ := w.user("neighbor")
	foreign := w.mustCreateWith(nil, map[string]any{"owner_id": neighbor.ID})
	shared := w.mustCreateWith(nil, map[string]any{"owner_id": neighbor.ID})
	w.member(shared, w.owner, "server.power.start")
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", running)
	w.exec("UPDATE servers.servers SET install_state = 'running' WHERE id = $1", installing)
	okStatus(t, "suspend one", w.do(w.admin, http.MethodPost, w.adminPath(before, "/suspension"), map[string]bool{"suspended": true}), http.StatusOK)
	w.p.Clock.Advance(time.Hour)
	kept := w.rows(before, foreign, shared)
	was := map[string]int{}
	for _, id := range []string{offline, running, installing, elsewhere} {
		was[id] = w.count("SELECT generation FROM servers.servers WHERE id = $1", id)
	}
	sudo := w.p.SudoLogin(w.root)
	last := activitytest.LastID(t, w.p.Pool)

	okStatus(t, "suspend all", w.suspendAll(sudo, w.owner.ID, true), http.StatusNoContent)
	for _, id := range []string{offline, running, installing, elsewhere} {
		if !w.suspended(id) || w.count("SELECT generation FROM servers.servers WHERE id = $1", id) != was[id]+1 {
			t.Errorf("server %s: %s", id, w.row(id))
		}
		if _, entries := w.grantGeneration(id); entries != 1 {
			t.Errorf("server %s: %d revocations, want 1", id, entries)
		}
		stops := 0
		if id == running {
			stops = 1
		}
		if n := w.openCount(id, "stop"); n != stops {
			t.Errorf("server %s: %d stop commands, want %d", id, n, stops)
		}
		activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerSuspend, activitytest.After(last), activitytest.HasSubject("server", id),
			activitytest.Actor(genactivity.UserActor, w.root.ID))
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerSuspend, activitytest.After(last), activitytest.HasSubject("server", running),
		activitytest.Prop("command_id", w.lastCommand(running, "stop")))
	if got := str(w.text("SELECT install_state FROM servers.servers WHERE id = $1", installing)); got != "running" {
		t.Errorf("the installation became %s", got)
	}
	if got := w.rows(before, foreign, shared); !slices.Equal(got, kept) {
		t.Errorf("an earlier suspension or a foreign server changed:\n%q\n%q", kept, got)
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminServerSuspend, activitytest.After(last)); n != 4 {
		t.Errorf("%d suspension events, want 4", n)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminUserServersSuspension, activitytest.After(last), activitytest.HasSubject("user", w.owner.ID),
		activitytest.Props(map[string]any{"suspended": true, "count": 4}), activitytest.Actor(genactivity.UserActor, w.root.ID))

	// Again: nothing changes and nothing is recorded.
	everything := []string{offline, running, installing, elsewhere, before, foreign, shared}
	kept, last = w.rows(everything...), activitytest.LastID(t, w.p.Pool)
	okStatus(t, "suspend all again", w.suspendAll(sudo, w.owner.ID, true), http.StatusNoContent)
	if got := w.rows(everything...); !slices.Equal(got, kept) || activitytest.LastID(t, w.p.Pool) != last {
		t.Fatalf("a repeated call changed something:\n%q\n%q", kept, got)
	}

	// The reverse lifts every suspension, also the earlier one, and starts
	// nothing.
	commands := w.count("SELECT count(*) FROM servers.commands")
	okStatus(t, "unsuspend all", w.suspendAll(sudo, w.owner.ID, false), http.StatusNoContent)
	for _, id := range []string{offline, running, installing, elsewhere, before} {
		if w.suspended(id) {
			t.Errorf("server %s is still suspended", id)
		}
		activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerUnsuspend, activitytest.After(last), activitytest.HasSubject("server", id))
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminUserServersSuspension, activitytest.After(last), activitytest.HasSubject("user", w.owner.ID),
		activitytest.Props(map[string]any{"suspended": false, "count": 5}))
	if n := w.count("SELECT count(*) FROM servers.commands"); n != commands {
		t.Errorf("the reverse queued %d commands", n-commands)
	}
	// A user without a server: nothing to do.
	last = activitytest.LastID(t, w.p.Pool)
	idle, _ := w.user("idle")
	okStatus(t, "a user without servers", w.suspendAll(sudo, idle.ID, true), http.StatusNoContent)
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminUserServersSuspension, activitytest.After(last))
}

// One server that cannot take the state refuses the whole call before its first
// write, and the answer names it. A server that has the state already is asked
// for nothing.
//
// Task: TASK-0545 AC-03
func TestAttackSuspendAllRefusesBeforeFirstWrite(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	target, _ := w.p.CreateNode("target")
	srvs := []string{w.ownedServer(nil), w.ownedServer(nil), w.ownedServer(nil)}
	slices.Sort(srvs)
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE owner_id = $1", w.owner.ID)
	sudo := w.p.SudoLogin(w.root)
	for _, c := range []struct {
		name string
		code apierrors.Code
		on   func(srv string)
		off  func(srv string)
	}{
		{"transfer", apierrors.ServerTransferring, func(srv string) {
			w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, created_at)
				VALUES ($1, $2, $3, $4, 'streaming', false, false, now())`, ids.New(ids.Transfer), srv, w.d.NodeID, target)
		}, func(srv string) { w.exec("DELETE FROM servers.transfers WHERE server_id = $1", srv) }},
		{"deletion", apierrors.ServerDeleting, func(srv string) { w.exec("UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1", srv) },
			func(srv string) { w.exec("UPDATE servers.servers SET deletion_state = NULL WHERE id = $1", srv) }},
		{"open resource update", apierrors.ServerBusy, func(srv string) {
			wantStatus(t, "resource update", w.update(srv, map[string]any{"limits": limits(1024, 50, 1024)}), http.StatusAccepted, "")
		}, func(srv string) {
			w.exec("UPDATE servers.resource_updates SET state = 'applied' WHERE server_id = $1", srv)
		}},
	} {
		// The first and the last one in ID order: no server is written before
		// all of them are checked.
		for _, bad := range []string{srvs[0], srvs[2]} {
			c.on(bad)
			before, last := w.rows(srvs...), activitytest.LastID(t, w.p.Pool)
			res := w.suspendAll(sudo, w.owner.ID, true)
			if res.Status != http.StatusConflict || res.Code() != string(c.code) || !strings.Contains(string(res.Body), bad) {
				t.Errorf("%s: %d %s, want 409 %s with %s", c.name, res.Status, res.Body, c.code, bad)
			}
			if got := w.rows(srvs...); !slices.Equal(got, before) || activitytest.LastID(t, w.p.Pool) != last {
				t.Errorf("%s: the refusal changed something:\n%q\n%q", c.name, before, got)
			}
			// Suspended already, it blocks nobody.
			w.exec("UPDATE servers.servers SET suspended_at = '2026-01-02T03:04:05Z' WHERE id = $1", bad)
			kept := w.row(bad)
			okStatus(t, c.name+" of a suspended server", w.suspendAll(sudo, w.owner.ID, true), http.StatusNoContent)
			if got := w.row(bad); got != kept {
				t.Errorf("%s: the suspended server changed: %s → %s", c.name, kept, got)
			}
			c.off(bad)
			w.exec("UPDATE servers.servers SET suspended_at = NULL WHERE owner_id = $1", w.owner.ID)
		}
	}
}

// The servers module decides about its own permission: whoever lacks
// admin.servers.suspend on the node of one server suspends none, and the
// refusal does not say which server it is about. Without a decision about the
// accounts it does nothing.
//
// Task: TASK-0545 AC-03
func TestAttackSuspendAllNeedsEveryNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	here := w.ownedServer(nil)
	res := w.do(w.admin, http.MethodPost, "/api/application/servers", map[string]any{
		"egg": "halvo-test-server", "name": "there", "node_id": other.NodeID, "owner_id": w.owner.ID, "limits": limits(512, 50, 1024),
	})
	okStatus(t, "create on the other node", res, http.StatusCreated)
	there := serverID(t, res)
	ctx := context.Background()
	root := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	limited := w.p.CreateUser("limited", false)
	var roles []string
	for _, c := range []struct {
		name  string
		nodes authz.NodeScope
		perms []string
	}{
		{"users", authz.AllNodes(), []string{string(permissions.AdminUsersServersSuspension)}},
		{"one node", authz.OnNodes(w.d.NodeID), []string{string(permissions.AdminServersSuspend), string(permissions.AdminServersRead)}},
	} {
		role, err := w.p.App.Roles.Create(ctx, root, authz.RoleInput{Name: &c.name, Permissions: &c.perms, Nodes: &c.nodes})
		if err != nil {
			t.Fatal(err)
		}
		roles = append(roles, role.ID)
	}
	if _, err := w.p.App.Roles.AssignRoles(ctx, root, limited.ID, roles); err != nil {
		t.Fatal(err)
	}
	before := w.rows(here, there)
	refused := errors.New("refused by the auth module")
	for name, c := range map[string]struct {
		subj      authz.Subject
		authorize func(ctx context.Context, tx pgx.Tx) error
		check     func(err error) bool
	}{
		"no permission on a node": {authz.Subject{UserID: limited.ID}, lockOwner(w.owner.ID), func(err error) bool {
			return problem.CodeOf(err) == apierrors.Forbidden && !strings.Contains(err.Error(), there) && !strings.Contains(err.Error(), other.NodeID)
		}},
		"no decision": {root, nil, func(err error) bool { return err != nil && problem.CodeOf(err) == apierrors.Internal }},
		"a refusal of the auth module": {root, func(context.Context, pgx.Tx) error { return refused },
			func(err error) bool { return errors.Is(err, refused) }},
	} {
		if err := w.p.App.Servers.SetOwnerSuspension(ctx, c.subj, w.owner.ID, true, c.authorize); !c.check(err) {
			t.Errorf("%s: %v", name, err)
		}
		if got := w.rows(here, there); !slices.Equal(got, before) {
			t.Errorf("%s changed a server:\n%q\n%q", name, before, got)
		}
	}
	// The same admin through the API: the dominance rule comes first.
	res = w.suspendAll(w.p.SudoLogin(limited), w.owner.ID, true)
	wantStatus(t, "over the API", res, http.StatusForbidden, string(apierrors.TargetNotDominated))
	w.exec("UPDATE servers.servers SET owner_id = $2 WHERE id = $1", there, w.root.ID)
	okStatus(t, "with every server on the admin's node", w.suspendAll(w.p.SudoLogin(limited), w.owner.ID, true), http.StatusNoContent)
	if !w.suspended(here) || w.suspended(there) {
		t.Fatal("the wrong servers are suspended")
	}

	// A user without servers has no node to check admin.servers.suspend on: an
	// admin who holds it nowhere gets the answer of a call with nothing to do.
	helper, idle := w.p.CreateUser("helper", false), w.p.CreateUser("idle", false)
	if _, err := w.p.App.Roles.AssignRoles(ctx, root, helper.ID, roles[:1]); err != nil {
		t.Fatal(err)
	}
	last, sudo := activitytest.LastID(t, w.p.Pool), w.p.SudoLogin(helper)
	for _, suspended := range []bool{true, false} {
		okStatus(t, "a user without servers", w.suspendAll(sudo, idle.ID, suspended), http.StatusNoContent)
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminUserServersSuspension, activitytest.After(last))
	if err := w.p.App.Servers.SetOwnerSuspension(ctx, authz.Subject{UserID: helper.ID}, w.root.ID, true, lockOwner(w.root.ID)); problem.CodeOf(err) != apierrors.Forbidden {
		t.Errorf("the same admin on a user with a server: %v, want forbidden", err)
	}
}

// The first lock of the suspension of all servers of a user, after the read that
// names them, and its last one before the accounts.
const (
	lockOwnedNodes   = "-- name: NodeEpochForShare "
	lockOwnedServers = "FROM servers.servers WHERE id = ANY ($1) ORDER BY id FOR UPDATE"
)

// A server that reached the user before the account is locked belongs to the
// call, one that left them does not; one that comes later waits and is not
// suspended.
//
// Task: TASK-0545 AC-03
func TestSuspendAllVersusOwnerChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	setup := func(t *testing.T, pause string) (w *lw, run func() error, ready <-chan struct{}, release chan<- struct{}) {
		t.Helper()
		w = newLW(t)
		s, ready, release := pausedService(t, w.p, pause)
		subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
		return w, func() error { return s.SetOwnerSuspension(ctx, subj, w.owner.ID, true, lockOwner(w.owner.ID)) }, ready, release
	}
	t.Run("before the account is locked", func(t *testing.T) {
		t.Parallel()
		w, run, ready, release := setup(t, lockOwnedNodes)
		stays, leaves := w.ownedServer(nil), w.ownedServer(nil)
		done := make(chan error, 1)
		go func() { done <- run() }()
		paneltest.Wait(t, ready)
		comes := w.ownedServer(nil)
		w.exec("UPDATE servers.servers SET owner_id = $2 WHERE id = $1", leaves, w.root.ID)
		close(release)
		if err := paneltest.Outcome(t, done); err != nil {
			t.Fatal(err)
		}
		if !w.suspended(stays) || !w.suspended(comes) || w.suspended(leaves) {
			t.Fatalf("suspended: stays %v, comes %v, leaves %v", w.suspended(stays), w.suspended(comes), w.suspended(leaves))
		}
		activitytest.AssertOne(t, w.p.Pool, genactivity.AdminUserServersSuspension, activitytest.Props(map[string]any{"suspended": true, "count": 2}))
	})
	t.Run("after the account is locked", func(t *testing.T) {
		t.Parallel()
		w, run, ready, release := setup(t, bumpGrantGeneration)
		stays := w.ownedServer(nil)
		var res paneltest.Response
		errSuspend, _ := raceNodeLock(t, w.p, ready, release, run, func() error {
			res = w.createWith(nil, map[string]any{"owner_id": w.owner.ID})
			return nil
		})
		okStatus(t, "create", res, http.StatusCreated)
		if errSuspend != nil || !w.suspended(stays) || w.suspended(serverID(t, res)) {
			t.Fatalf("suspension %v; suspended: %v, the later server %v", errSuspend, w.suspended(stays), w.suspended(serverID(t, res)))
		}
	})
	t.Run("changing at every attempt", func(t *testing.T) {
		t.Parallel()
		w := newLW(t)
		// The second server keeps the user's node locked at every attempt.
		srv, stays := w.ownedServer(nil), w.ownedServer(nil)
		deps, attempts := w.p.App.Servers.Deps, 0
		deps.Pool = w.p.TracedPool(func(sql string) {
			if strings.Contains(sql, lockOwnedNodes) {
				attempts++
				w.exec("UPDATE servers.servers SET owner_id = CASE owner_id WHEN $2 THEN $3 ELSE $2 END WHERE id = $1", srv, w.owner.ID, w.root.ID)
			}
		})
		s, err := servers.NewService(deps)
		if err != nil {
			t.Fatal(err)
		}
		err = s.SetOwnerSuspension(ctx, authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.owner.ID, true, lockOwner(w.owner.ID))
		if problem.CodeOf(err) != apierrors.Conflict || attempts != 3 || w.suspended(srv) || w.suspended(stays) {
			t.Fatalf("%v after %d attempts, suspended %v and %v; want conflict after 3", err, attempts, w.suspended(srv), w.suspended(stays))
		}
	})
}

// The suspension waits for every row it needs before it holds a server, so
// whoever holds such a row can still lock a server of the user: the node
// (Hello), the install and the last command (a command result) and the primary
// allocation (a power start). Its own writes reach them through foreign keys,
// the last command only at the commit.
//
// Task: TASK-0545 AC-03
func TestSuspendAllLockOrder(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, lock string }{
		{"node", "SELECT 1 FROM infra.nodes n JOIN servers.servers s ON s.node_id = n.id WHERE s.id = $1 FOR UPDATE OF n"},
		{"install command", "SELECT 1 FROM servers.commands c JOIN servers.servers s ON s.install_command_id = c.id WHERE s.id = $1 FOR UPDATE OF c"},
		{"last command", "SELECT 1 FROM servers.commands c JOIN servers.servers s ON s.last_command_id = c.id WHERE s.id = $1 FOR UPDATE OF c"},
		{"primary allocation", "SELECT 1 FROM infra.allocations a JOIN servers.servers s ON s.primary_allocation_id = a.id WHERE s.id = $1 FOR UPDATE OF a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			w.mustAllocs("203.0.113.9", "25565-25566")
			var srvs []string
			for _, port := range []int{25565, 25566} {
				id := w.mustCreateWith(explicit(w.alloc("203.0.113.9", port)), map[string]any{"owner_id": w.owner.ID})
				install, power := ids.New(ids.Command), w.start(id)
				w.exec(`INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at, console_line)
					VALUES ($1, $2, $3, 'console', 1, 'pending', now() + interval '1 minute', now(), 'list')`, install, id, w.d.NodeID)
				w.exec("UPDATE servers.servers SET install_command_id = $2, last_command_id = $3, runtime_state = 'offline' WHERE id = $1", id, install, power)
				srvs = append(srvs, id)
			}
			slices.Sort(srvs)
			done := make(chan error, 1)
			ctx := context.Background()
			if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, c.lock, srvs[1])
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("lock: %v %v", tag, err)
				}
				go func() {
					done <- w.p.App.Servers.SetOwnerSuspension(ctx, authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.owner.ID, true, lockOwner(w.owner.ID))
				}()
				w.p.WaitReadyOrBlocked(t, make(chan struct{}))
				_, err = tx.Exec(ctx, "SELECT 1 FROM servers.servers WHERE id = ANY ($1) FOR UPDATE NOWAIT", srvs)
				return err
			}); err != nil {
				t.Errorf("the waiting suspension holds a server: %v", err)
			}
			if err := paneltest.Outcome(t, done); err != nil {
				t.Fatal(err)
			}
			if !w.suspended(srvs[0]) || !w.suspended(srvs[1]) {
				t.Fatal("not suspended")
			}
		})
	}
}

// A Hello holds every server of its node, and every server that left it with
// something open, when it locks the commands it lists (TASK-0641). The
// suspension locks the commands first, so it keeps a Hello out with the node
// rows: those of the servers and those of the commands they name.
//
// Task: TASK-0545 AC-03
func TestSuspendAllVersusHelloLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name string
		// prepare returns the transaction that locks a server of the user first.
		prepare func(w *lw, srvs []string) func() error
	}{
		{"Hello", func(w *lw, srvs []string) func() error {
			start := w.start(srvs[1])
			return func() error {
				_, err := w.d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: start, Open: true}})
				return err
			}
		}},
		{"Hello of a node the server has left", func(w *lw, srvs []string) func() error {
			start, other, transfer := w.start(srvs[1]), w.p.EnrollNode("suspend-target"), ids.New(ids.Transfer)
			other.MustHello(t)
			w.exec(`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at)
 VALUES($1,$2,$3,$4,'committed',false,false,now())`, transfer, srvs[1], w.d.NodeID, other.NodeID)
			w.exec(`INSERT INTO servers.transfer_cleanups(transfer_id,node_id,server_id,kind,created_at) VALUES($1,$2,$3,'pending_transfer_cleanup',now())`, transfer, w.d.NodeID, srvs[1])
			w.exec("UPDATE servers.servers SET node_id = $2 WHERE id = ANY ($1)", srvs, other.NodeID)
			return func() error {
				_, err := w.d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: start, Open: true}})
				return err
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srvs := []string{w.ownedServer(nil), w.ownedServer(nil)}
			slices.Sort(srvs)
			second := c.prepare(w, srvs)
			s, ready, release := pausedService(t, w.p, lockOwnedServers)
			errAll, errOther := raceNodeLock(t, w.p, ready, release, func() error {
				return s.SetOwnerSuspension(ctx, authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.owner.ID, true, lockOwner(w.owner.ID))
			}, second)
			if errAll != nil || errOther != nil {
				t.Fatalf("suspend all: %v, %s: %v", errAll, c.name, errOther)
			}
			if !w.suspended(srvs[0]) || !w.suspended(srvs[1]) {
				t.Fatal("not suspended")
			}
		})
	}
}

// Against the other writers of several servers there is no deadlock: a
// decommission of the node, a suspension of the same servers, a forced
// deletion, and a password change of the owner, which holds the account and
// waits for the revocation head.
//
// Task: TASK-0545 AC-03
func TestSuspendAllVersusOtherWriters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		pause string
		run   func(w *lw, subj authz.Subject, srvs []string) error
	}{
		{"decommission", bumpGrantGeneration, func(w *lw, subj authz.Subject, _ []string) error {
			lose(w.p)
			_, err := w.p.App.Servers.DecommissionNode(ctx, subj, w.d.NodeID, "res", true)
			return err
		}},
		{"suspend all", lockRevocationHead, func(w *lw, subj authz.Subject, _ []string) error {
			return w.p.App.Servers.SetOwnerSuspension(ctx, subj, w.owner.ID, false, lockOwner(w.owner.ID))
		}},
		{"one suspension", bumpGrantGeneration, func(w *lw, subj authz.Subject, srvs []string) error {
			_, err := w.p.App.Servers.SetSuspension(ctx, subj, srvs[1], false)
			return err
		}},
		{"forced deletion", lockRevocationHead, func(w *lw, subj authz.Subject, srvs []string) error {
			return forceDelete(w.p.App.Servers, subj, srvs[1])
		}},
		{"password change of the owner", bumpGrantGeneration, func(w *lw, _ authz.Subject, _ []string) error {
			res := w.do(w.ownerSession, http.MethodPost, "/api/client/account/password",
				map[string]any{"current_password": w.owner.Password, "new_password": "a new long password 123"})
			if res.Status != http.StatusNoContent && res.Code() != string(apierrors.SudoRequired) {
				return errors.New(string(res.Body))
			}
			return nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srvs := []string{w.ownedServer(nil), w.ownedServer(nil)}
			slices.Sort(srvs)
			w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE node_id = $1", w.d.NodeID)
			if c.name == "password change of the owner" {
				w.ownerSession = w.p.SudoLogin(w.owner)
			}
			subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
			s, ready, release := pausedService(t, w.p, c.pause)
			errAll, errOther := raceNodeLock(t, w.p, ready, release,
				func() error { return s.SetOwnerSuspension(ctx, subj, w.owner.ID, true, lockOwner(w.owner.ID)) },
				func() error { return c.run(w, subj, srvs) })
			if errAll != nil || errOther != nil {
				t.Fatalf("suspend all: %v, %s: %v", errAll, c.name, errOther)
			}
			activitytest.AssertOne(t, w.p.Pool, genactivity.AdminUserServersSuspension, activitytest.Props(map[string]any{"suspended": true, "count": 2}))
		})
	}
}

// Every session change of the panel waits for the revocation head, so the
// suspension takes it when everything else is written: with 1000 servers that
// is less than half of the call.
//
// Task: TASK-0545 AC-03
func TestSuspendAllRevokesLast(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srvs := []string{w.ownedServer(nil), w.ownedServer(nil), w.ownedServer(nil)}
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = ANY ($1)", srvs)
	writes := map[string]int{"-- name: SetSuspended ": 3, insertCommand: 3, "-- name: SetLastCommand ": 3, "-- name: InsertEvent ": 4}
	seen, heads := map[string]int{}, 0
	deps := w.p.App.Servers.Deps
	deps.Pool = w.p.TracedPool(func(sql string) {
		if strings.Contains(sql, lockRevocationHead) {
			heads++
		}
		for name := range writes {
			if strings.Contains(sql, name) {
				seen[name]++
				if heads > 0 {
					t.Errorf("%q while the revocation head is held", name)
				}
			}
		}
	})
	s, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOwnerSuspension(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.owner.ID, true, lockOwner(w.owner.ID)); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(seen, writes) || heads != len(srvs) {
		t.Errorf("writes %v and %d revocations, want %v and %d", seen, heads, writes, len(srvs))
	}
}

// A user with more servers than one transaction takes is refused before the
// first change.
//
// Task: TASK-0545 AC-03
func TestSuspendAllIsBounded(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	more := make([]string, servers.MaxOwnerSuspension)
	for i := range more {
		more[i] = ids.New(ids.Server)
	}
	w.exec(`INSERT INTO servers.servers
		SELECT (jsonb_populate_record(NULL::servers.servers, to_jsonb(s) || jsonb_build_object(
			'id', new_id, 'db_prefix', databases.new_prefix(), 'primary_allocation_id', NULL))).*
		FROM servers.servers s, unnest($2::text[]) new_id WHERE s.id = $1`, srv, more)
	ctx := context.Background()
	subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	all := func() error {
		return w.p.App.Servers.SetOwnerSuspension(ctx, subj, w.owner.ID, true, lockOwner(w.owner.ID))
	}
	if err := all(); problem.CodeOf(err) != apierrors.Conflict {
		t.Fatalf("%d servers: %v, want conflict", servers.MaxOwnerSuspension+1, err)
	}
	if n := w.count("SELECT count(*) FROM servers.servers WHERE suspended_at IS NOT NULL"); n != 0 {
		t.Fatalf("%d servers suspended by a refused call", n)
	}
	w.exec("UPDATE servers.servers SET owner_id = $2 WHERE id = $1", srv, w.root.ID)
	if err := all(); err != nil {
		t.Fatal(err)
	}
	if n := w.count("SELECT count(*) FROM servers.servers WHERE suspended_at IS NOT NULL"); n != servers.MaxOwnerSuspension {
		t.Fatalf("%d servers suspended, want %d", n, servers.MaxOwnerSuspension)
	}
}
