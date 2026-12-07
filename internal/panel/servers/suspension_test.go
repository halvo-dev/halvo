package servers_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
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
