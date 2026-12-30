package servers_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// suspensions are the two ways to suspend or unsuspend a server of the owner.
var suspensions = []struct {
	name string
	set  func(w *lw, srv string, suspended bool) paneltest.Response
}{
	{"one server", func(w *lw, srv string, suspended bool) paneltest.Response {
		return w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]bool{"suspended": suspended})
	}},
	{"all servers of the user", func(w *lw, _ string, suspended bool) paneltest.Response {
		return w.suspendAll(w.p.SudoLogin(w.root), w.owner.ID, suspended)
	}},
}

// Suspending and unsuspending do not wait for the answer of the node about new
// limits, and lose neither the limits nor the suspension. Each of them, and the
// success, gives the server a higher generation than the spec that the node can
// have loaded just before, so no later start uses that one. A suspension ends
// the sessions and stops the server as it always does.
//
// Task: TASK-0724 AC-01, AC-02, AC-03
func TestSuspensionDuringAnOpenUpdate(t *testing.T) {
	t.Parallel()
	for _, steps := range [][]string{
		{"limits", "suspend", "answer"},
		{"limits", "suspend", "unsuspend", "answer"},
		{"limits", "suspend", "answer", "unsuspend"},
		{"suspend", "limits", "unsuspend", "answer"},
		{"suspend", "limits", "unsuspend", "suspend", "answer"},
	} {
		for _, code := range []string{"", "internal"} {
			t.Run(fmt.Sprintf("%v %q", steps, code), func(t *testing.T) {
				t.Parallel()
				w := newLW(t)
				for _, by := range suspensions {
					srv := w.ownedServer(nil)
					w.runs(srv)
					cmd, memory, suspended := "", 512, false
					set := func(what string, v bool) {
						t.Helper()
						grants, entries, last := int64(0), int64(0), activitytest.LastID(t, w.p.Pool)
						if grants, entries = w.grantGeneration(srv); v {
							grants, entries = grants+1, entries+1
						}
						stops := w.openCount(srv, "stop")
						if res := by.set(w, srv, v); res.Status != http.StatusOK && res.Status != http.StatusNoContent {
							t.Fatalf("%s: %d %s", what, res.Status, res.Body)
						}
						suspended = v
						if g, e := w.grantGeneration(srv); g != grants || e != entries {
							t.Errorf("%s: grants of generation %d with %d revocations, want %d and %d", what, g, e, grants, entries)
						}
						if !v {
							return
						}
						if n := w.openCount(srv, "stop"); n != stops+1 {
							t.Errorf("%s: %d stop commands, want %d", what, n, stops+1)
						}
						activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerSuspend, activitytest.After(last), activitytest.HasSubject("server", srv),
							activitytest.Prop("command_id", w.lastCommand(srv, "stop")))
						wantStatus(t, what+": console", w.do(w.ownerSession, http.MethodPost, w.clientPath(srv, "/console-token"), nil), http.StatusConflict, "server_suspended")
					}
					step := func(name string) {
						t.Helper()
						what := by.name + ": " + name
						was := w.spec(srv).GetGeneration() // the node can load this one until now
						newer := true
						switch name {
						case "limits":
							cmd, newer = w.raise(srv), false
							w.mustProcess(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute)))
						case "suspend", "unsuspend":
							set(what, name == "suspend")
						case "answer":
							if newer = code == ""; newer {
								memory = 600
							}
							w.mustProcess(outcome(cmd, code, nil))
						}
						spec := w.spec(srv)
						if gen := spec.GetGeneration(); newer != (gen > was) {
							t.Errorf("%s: generation %d after %d", what, gen, was)
						}
						if spec.GetSuspended() != suspended {
							t.Errorf("%s: the node loads suspended = %v", what, spec.GetSuspended())
						}
						if got := int(spec.GetLimits().GetMemoryBytes() >> 20); got != memory {
							t.Errorf("%s: the node loads %d MiB, want %d", what, got, memory)
						}
					}
					for _, name := range steps {
						step(name)
					}
					update := map[string]string{"": "applied", "internal": "failed"}[code]
					if got := *w.text(`SELECT state FROM servers.resource_updates WHERE command_id = $1 AND NOT outdated`, cmd); got != update {
						t.Errorf("%s: the update is %s, want %s", by.name, got, update)
					}
					w.wantMemory(by.name, srv, float64(memory))
					if w.suspended(srv) != suspended {
						t.Errorf("%s: suspended is %v, want %v", by.name, !suspended, suspended)
					}
					w.offline(srv)
					if suspended {
						wantStatus(t, by.name+": start while suspended", w.power(w.admin, srv, "start"), http.StatusConflict, "server_suspended")
						step("unsuspend")
					}
					res := w.power(w.ownerSession, srv, "start")
					wantStatus(t, by.name+": start", res, http.StatusAccepted, "")
					if n := w.count(`SELECT count(*) FROM servers.commands WHERE id = $1 AND generation = $2`, commandID(t, res), w.gen(srv)); n != 1 {
						t.Errorf("%s: the start does not ask for the current spec", by.name)
					}
				}
			})
		}
	}
}

// The node goes away while it works on new limits and the server runs. The
// server can be suspended all the same, and that ends the sessions at once. When
// the node is back, the server is stopped and nothing is left open: the limits
// are applied, or refused visibly.
//
// Task: TASK-0724 AC-01, AC-03
func TestSuspensionOnAnOfflineNodeDuringAnOpenUpdate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		what              string
		accepted, answers bool
		memory            float64
		code              any
	}{
		{"the node has the answer", true, true, 600, nil},
		{"the node knows nothing of it", true, false, 512, "urn:halvo:problem:command_lost"},
		{"the node never got it", false, false, 512, "urn:halvo:problem:command_expired"},
	} {
		t.Run(tt.what, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srv := w.ownedServer(nil)
			w.mustProcess(paneltest.Result(*w.text(`SELECT last_command_id FROM servers.servers WHERE id = $1`, srv), "")) // the node has the server
			w.reports(srv, 1, daemonv1.ServerState_SERVER_STATE_RUNNING)
			cmd := w.raise(srv)
			if tt.accepted {
				w.mustProcess(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Second)))
			}
			day := func() {
				t.Helper()
				w.p.Clock.Advance(24 * time.Hour)
				w.admin = w.p.Login(w.root)
				w.sweep()
			}
			day()
			grants, entries := w.grantGeneration(srv)
			okStatus(t, "suspend on an offline node", suspensions[0].set(w, srv, true), http.StatusOK)
			if g, e := w.grantGeneration(srv); g != grants+1 || e != entries+1 {
				t.Errorf("grants of generation %d with %d revocations, want %d and %d", g, e, grants+1, entries+1)
			}
			day()
			w.mustHello(func(r *daemonv1.HelloRequest) {
				r.Servers = []*daemonv1.ServerObservation{{ServerId: srv, ObservedGeneration: 1, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}
				if tt.answers {
					r.Commands = []*daemonv1.CommandStatus{{CommandId: cmd, Result: outcome(cmd, "", nil).GetCommandResult()}}
				}
			})
			w.wantMemory("the node is back", srv, tt.memory)
			if _, code := updState(w.server(srv)); code != tt.code {
				t.Errorf("the update ended with %v, want %v", code, tt.code)
			}
			if spec := w.spec(srv); !spec.GetSuspended() || spec.GetGeneration() <= w.held(srv) {
				t.Errorf("the node has generation %d and loads %d, suspended = %v", w.held(srv), spec.GetGeneration(), spec.GetSuspended())
			}
			if n := w.count(`SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'stop' AND status IN ('pending', 'sent') AND expires_at > $2`, srv, w.p.Clock.Now()); n != 1 {
				t.Errorf("%d stop commands wait for the node, want 1", n)
			}
			res := w.update(srv, map[string]any{"limits": limits(700, 50, 1024)})
			wantStatus(t, "the next change of the limits", res, http.StatusAccepted, "")
			w.succeed(res, nil)
			w.wantMemory("after the next change", srv, 700)
		})
	}
}

// The answer of the node arrives while the suspension holds the server: it waits
// and then finds the new generation. There is no deadlock and nothing is lost.
//
// Task: TASK-0724 AC-01
func TestSuspensionVersusAnswerOfTheNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, run := range map[string]func(s *servers.Service, w *lw, subj authz.Subject, srv string) error{
		"one server": func(s *servers.Service, _ *lw, subj authz.Subject, srv string) error {
			_, err := s.SetSuspension(ctx, subj, srv, true)
			return err
		},
		"all servers of the user": func(s *servers.Service, w *lw, subj authz.Subject, _ string) error {
			return s.SetOwnerSuspension(ctx, subj, w.owner.ID, true, lockOwner(w.owner.ID))
		},
	} {
		for _, pause := range []string{insertCommand, bumpGrantGeneration} {
			t.Run(name+pause, func(t *testing.T) {
				t.Parallel()
				w := newLW(t)
				srvs := []string{w.ownedServer(nil), w.ownedServer(nil)}
				slices.Sort(srvs)
				srv := srvs[1] // the last one that a call for all servers locks
				w.runs(srv)
				cmd := w.raise(srv)
				w.mustProcess(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute)))
				s, ready, release := pausedService(t, w.p, pause)
				errSuspend, errAnswer := raceNodeLock(t, w.p, ready, release,
					func() error { return run(s, w, authz.Subject{UserID: w.root.ID, RootAdmin: true}, srv) },
					func() error { return w.process(outcome(cmd, "", nil)) })
				if errSuspend != nil || errAnswer != nil {
					t.Fatalf("suspension: %v, answer: %v", errSuspend, errAnswer)
				}
				w.wantMemory("after both", srv, 600)
				if spec := w.spec(srv); !spec.GetSuspended() || spec.GetLimits().GetMemoryBytes() != 600<<20 {
					t.Errorf("the node loads %v, suspended = %v", spec.GetLimits(), spec.GetSuspended())
				}
			})
		}
	}
}
