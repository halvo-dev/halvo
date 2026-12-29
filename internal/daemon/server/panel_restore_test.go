package server

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// restoredPanel is a node with one server of generation 7, whose panel has
// another spec for it: another stop timeout tells them apart.
type restoredPanel struct {
	*harness
	spec  *daemonv1.ServerSpec // of the panel
	err   error
	asked int
}

const (
	heldTimeout  = 30
	panelTimeout = 35
)

func newRestoredPanel(t *testing.T, held func(*daemonv1.ServerSpec)) *restoredPanel {
	t.Helper()
	h := crashHarness(t, crashPolicyOf(60, 0))
	p := &restoredPanel{harness: h, spec: proto.CloneOf(h.spec)}
	h.o.GetSpec = func(context.Context, string) (*daemonv1.ServerSpec, error) {
		p.asked++
		if p.err != nil {
			return nil, p.err
		}
		return proto.CloneOf(p.spec), nil
	}
	h.restartDaemon(t)
	p.spec.Generation, p.spec.StopTimeoutSeconds = 7, heldTimeout
	p.mustDo(t, "create", 7)
	if held != nil {
		// Another command than a start brings such a spec to a node.
		held(p.spec)
		p.spec.Generation = 8
		h.do(t, "start", 8)
	}
	p.asked, p.spec.StopTimeoutSeconds, p.spec.Suspended = 0, panelTimeout, false
	return p
}

func (p *restoredPanel) mustDo(t *testing.T, action string, generation uint64) {
	t.Helper()
	if c := p.do(t, action, generation); c.Phase != "done" || c.ErrorCode != "" {
		t.Fatalf("%s: %s %q", action, c.Phase, c.ErrorCode)
	}
}

// restore is what the link does when it notices one; the panel is at generation.
func (p *restoredPanel) restore(t *testing.T, generation uint64) {
	t.Helper()
	if err := p.s.PanelRestored(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.spec.Generation = generation
}

func (p *restoredPanel) want(t *testing.T, when string, state daemonv1.ServerState, asked int, timeout uint32, stale bool) {
	t.Helper()
	r := p.serverRecord(t)
	spec, err := r.ServerSpec()
	if err != nil {
		t.Fatal(err)
	}
	if r.State != state || p.asked != asked || spec.GetStopTimeoutSeconds() != timeout || r.SpecStale != stale {
		t.Fatalf("%s: %v, asked %d times, stop timeout %d of generation %d, marked %t; want %v, %d, %d, %t", when,
			r.State, p.asked, spec.GetStopTimeoutSeconds(), spec.GetGeneration(), r.SpecStale, state, asked, timeout, stale)
	}
}

// The node has the spec of generation 7. The restored panel is behind it, or has
// given the 7 again to another change. The next start takes the spec of the
// panel, also after a restart of halvod, and only this one asks for it.
//
// Task: TASK-0717 AC-02
func TestStartTakesTheSpecOfARestoredPanel(t *testing.T) {
	for name, generation := range map[string]uint64{"behind": 6, "the same number again": 7, "ahead": 9} {
		for _, again := range []bool{false, true} {
			for _, action := range []string{"start", "restart"} {
				t.Run(name+" "+action, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						p := newRestoredPanel(t, nil)
						defer p.close()
						p.restore(t, generation)
						if again {
							p.restartDaemon(t)
						}
						p.want(t, "marked", offline, 0, heldTimeout, true)
						p.mustDo(t, "stop", generation) // names no generation
						p.want(t, "a stop", offline, 0, heldTimeout, true)
						p.mustDo(t, action, generation)
						pulls := map[string]int{"start": 1, "restart": 2}[action] // a restart always asks (D31)
						p.want(t, "started", running, pulls, panelTimeout, false)
						p.mustDo(t, "stop", generation)
						p.mustDo(t, "start", generation)
						p.want(t, "started once more", running, pulls, panelTimeout, false)
					})
				})
			}
		}
	}
}

// Without a restore a start asks only for a newer generation, as before.
//
// Task: TASK-0717 AC-03
func TestStartWithoutARestoreAsksNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newRestoredPanel(t, nil)
		defer p.close()
		p.mustDo(t, "start", 7)
		p.mustDo(t, "stop", 7)
		p.restartDaemon(t)
		p.mustDo(t, "start", 7)
		p.want(t, "started", running, 0, heldTimeout, false)
	})
}

// A suspension from after the dump does not hold a server that is free on the
// restored panel.
//
// Task: TASK-0717 AC-02
func TestSuspensionFromAfterTheDumpIsForgotten(t *testing.T) {
	for _, action := range []string{"start", "restart"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newRestoredPanel(t, func(s *daemonv1.ServerSpec) { s.Suspended = true })
				defer p.close()
				if c := p.do(t, action, 8); c.ErrorCode != "server_suspended" {
					t.Fatalf("setup: the held spec is not suspended: %q", c.ErrorCode)
				}
				p.restore(t, 6)
				p.mustDo(t, action, 6)
				if p.state(t) != running {
					t.Fatalf("the server is %v", p.state(t))
				}
			})
		})
	}
}

// A server that is suspended on the restored panel does not start, although the
// node holds a spec from after the dump that is free: not by a command, and not
// by itself after a crash.
//
// Task: TASK-0717 AC-02
func TestSuspendedOnTheRestoredPanelDoesNotStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newRestoredPanel(t, nil)
		defer p.close()
		p.mustDo(t, "start", 7)
		starts := p.rt.count(&p.rt.starts)
		p.restore(t, 6)
		p.spec.Suspended = true
		p.rt.exitNow(1)
		synctest.Sleep(time.Minute)
		if got := p.rt.count(&p.rt.starts); got != starts || p.state(t) != offline {
			t.Fatalf("after the crash: %d starts, want %d; the server is %v", got, starts, p.state(t))
		}
		for _, action := range []string{"start", "restart", "install"} {
			if c := p.do(t, action, 6); c.ErrorCode != "server_suspended" || p.rt.count(&p.rt.starts) != starts {
				t.Errorf("%s: %q", action, c.ErrorCode)
			}
		}
	})
}

// A server that crashes after the restore comes back with the spec of the panel,
// although its generation is lower. If the panel does not answer, the held spec
// starts it as before, and the mark stays for the next start.
//
// Task: TASK-0717 AC-02
func TestCrashAfterARestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newRestoredPanel(t, nil)
		defer p.close()
		p.mustDo(t, "start", 7)
		p.restore(t, 5)
		p.err = connect.NewError(connect.CodeUnavailable, "no panel")
		if got := p.crash(t, 1); got != activity.DecisionRestarted {
			t.Fatal(got)
		}
		p.want(t, "without an answer", running, 1, heldTimeout, true)
		p.err = nil
		synctest.Sleep(2 * time.Minute) // past the crash lock
		if got := p.crash(t, 1); got != activity.DecisionRestarted {
			t.Fatal(got)
		}
		p.want(t, "with an answer", running, 2, panelTimeout, false)
	})
}

// After a reboot of the host the servers start again with the specs of the
// restored panel. As without a restore they wait for its answer, and none of
// them stays off.
//
// Task: TASK-0717 AC-02
func TestHostRestartAfterARestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBootHarness(t, 2)
		defer b.close()
		for _, id := range b.order {
			b.specs[id].Generation = 7
			b.submit(t, lifecycleCommand(id, "create", 7))
			b.submit(t, lifecycleCommand(id, "start", 7))
		}
		if err := b.s.PanelRestored(t.Context()); err != nil {
			t.Fatal(err)
		}
		b.mu.Lock()
		b.panel = connect.NewError(connect.CodeUnavailable, "no panel")
		for _, id := range b.order {
			b.specs[id].Generation, b.specs[id].StopTimeoutSeconds = 5, panelTimeout
		}
		b.mu.Unlock()
		b.restartHost(t, secondBoot)
		b.net.down.Store(false)
		synctest.Sleep(10 * time.Minute)
		up := func() (n int) {
			servers, err := b.s.Servers(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, server := range servers {
				spec, err := server.ServerSpec()
				if err != nil {
					t.Fatal(err)
				}
				if server.State == running && spec.GetStopTimeoutSeconds() == panelTimeout && !server.SpecStale {
					n++
				} else if !server.SpecStale {
					t.Errorf("%s has lost its mark: %v", server.ID, server.State)
				}
			}
			return n
		}
		if up() != 0 {
			t.Error("a server has the spec of a panel that did not answer")
		}
		b.mu.Lock()
		b.panel = nil
		b.mu.Unlock()
		synctest.Sleep(10 * time.Minute)
		if got := up(); got != 2 {
			t.Errorf("%d of 2 servers are up with the spec of the panel: %s", got, b.logs.String())
		}
	})
}

// The denylist of a lower generation counts after a restore, and only then
// whatever its generation is.
//
// Task: TASK-0717 AC-02
func TestDenylistOfARestoredPanel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newRestoredPanel(t, nil)
		defer p.close()
		var calls []string
		p.o.TakeNextDenylist = func(string) { calls = append(calls, "take next") }
		p.o.Denylist = func(_ string, _ uint64, patterns []string) { calls = append(calls, patterns...) }
		p.restartDaemon(t)
		p.spec.FileDenylist = []string{"later.yml"}
		p.spec.Generation = 8
		p.mustDo(t, "start", 8)
		p.restore(t, 6)
		p.spec.FileDenylist = []string{"secret.yml"}
		p.mustDo(t, "stop", 6)
		p.mustDo(t, "start", 6)
		if want := []string{"later.yml", "take next", "secret.yml"}; !slices.Equal(calls, want) {
			t.Errorf("%q, want %q", calls, want)
		}
	})
}

// A backup and an update of the resources ask for the spec, too, and take the
// lower generation.
//
// Task: TASK-0717 AC-02
func TestBackupAndUpdateTakeTheSpecOfARestoredPanel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newRestoredPanel(t, nil)
		defer p.close()
		p.restore(t, 5)
		id := p.spec.GetServerId()
		p.m.options.Backups = new(backup.Service)
		p.m.mu.Lock()
		a := p.m.actors[id]
		p.m.mu.Unlock()
		reply := make(chan response, 1)
		if err := a.call(t.Context(), func() error {
			a.record.VolumeReady, a.record.DataDir = true, true
			return a.acceptBackup(request{ctx: t.Context(), command: &daemonv1.Command{Action: &daemonv1.Command_BackupServer{BackupServer: &daemonv1.BackupServer{ServerId: id, Generation: 5}}}, reply: reply}, 5)
		}); err != nil {
			t.Fatal(err)
		}
		if err := (<-reply).err; runtime.Code(err) != "validation_failed" {
			t.Fatal("setup: a backup that names no archive:", err)
		}
		if p.asked != 1 {
			t.Errorf("a backup asked %d times", p.asked)
		}
		p.m.options.Backups = nil

		p.restore(t, 4)
		update := &daemonv1.Command{CommandId: lifecycleCommand(id, "start", 4).GetCommandId(), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)),
			Action: &daemonv1.Command_UpdateResources{UpdateResources: &daemonv1.UpdateResources{ServerId: id, BaseGeneration: 4, NewGeneration: 5, Limits: p.spec.GetLimits(), Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}}}}
		p.submit(t, update)
		if r := p.result(t, update); r.Phase != "done" || r.ErrorCode != "" || p.asked != 2 || p.serverRecord(t).SpecStale {
			t.Errorf("an update: %s %q, asked %d times, marked %t", r.Phase, r.ErrorCode, p.asked, p.serverRecord(t).SpecStale)
		}
	})
}
