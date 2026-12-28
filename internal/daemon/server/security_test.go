package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

type testNode struct {
	servers     map[string]*fakeRuntime
	failed      string
	fault       atomic.Bool
	blocked     string
	hung        bool
	finds       atomic.Int32
	killHung    bool
	killStarted chan struct{}
}

func (n *testNode) backend(id string) *fakeRuntime { return n.servers[strings.Split(id, "/")[0]] }
func (n *testNode) List(ctx context.Context) ([]runtime.Container, error) {
	var out []runtime.Container
	for _, r := range n.servers {
		list, err := r.List(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	return out, nil
}
func (n *testNode) Find(ctx context.Context, id string) (*runtime.Container, error) {
	if id == n.failed && n.fault.Load() {
		n.finds.Add(1)
		if n.hung {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, errors.New("injected per-server Docker failure")
	}
	return n.backend(id).Find(ctx, id)
}

func TestLiveDockerFailureIsIsolatedAndRetryBackoffIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, node, second := nodeHarness(t)
		defer h.close()
		h.send(t, "create")
		node.failed = h.spec.GetServerId()
		node.fault.Store(true)
		start := h.send(t, "start")
		accepted := h.result(t, start)
		// TASK-0212: observation loss suspends the durable intent; it does
		// not prove that its effects failed or stopped.
		if got := accepted; got.Phase != "accepted" || got.ErrorCode != "" || got.ExecutionDeadline.IsZero() {
			t.Fatal(got)
		}
		if _, err := h.m.Submit(context.Background(), command(node.failed, "start")); !errors.Is(err, runtime.Failure("runtime_failed")) {
			t.Fatal("live runtime failure did not quarantine the server", err)
		}
		synctest.Wait()
		delay := time.Second
		for i := 0; i < 8; i++ {
			before := node.finds.Load()
			synctest.Sleep(delay)
			if node.finds.Load() != before+1 {
				t.Fatal("retry did not follow bounded backoff", delay, node.finds.Load()-before)
			}
			delay = min(30*time.Second, delay*2)
		}
		submitNode(t, h, second.GetServerId(), "create")
		submitNode(t, h, second.GetServerId(), "start")
		node.fault.Store(false)
		synctest.Sleep(30 * time.Second)
		if got := h.result(t, start); got.Phase != "done" || got.ErrorCode != "" || !got.ExecutionDeadline.Equal(accepted.ExecutionDeadline) || got.ReadyAt.IsZero() {
			t.Fatal("original start did not recover with its original execution bound", got)
		}
	})
}

func TestHungResumeHasOneBoundAcrossServers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, node, second := nodeHarness(t)
		defer h.close()
		h.send(t, "create")
		submitNode(t, h, second.GetServerId(), "create")
		h.m.Close()
		node.failed = h.spec.GetServerId()
		node.hung = true
		node.fault.Store(true)
		before := time.Now()
		var err error
		h.m, err = New(context.Background(), h.o)
		if err != nil || time.Since(before) != 2*time.Second {
			t.Fatal("hung resume was not bounded", time.Since(before), err)
		}
		synctest.Wait()
		before = time.Now()
		if _, err = h.m.Submit(context.Background(), command(node.failed, "stop")); !errors.Is(err, runtime.Failure("runtime_failed")) || time.Since(before) != 0 {
			t.Fatal("hung server did not fail fast", err)
		}
		submitNode(t, h, second.GetServerId(), "start")
	})
}
func (n *testNode) Create(ctx context.Context, s *daemonv1.ServerSpec, id runtime.Launch) (*runtime.Container, error) {
	return n.backend(s.GetServerId()).Create(ctx, s, id)
}
func (n *testNode) Remove(ctx context.Context, id string) error { return n.backend(id).Remove(ctx, id) }
func (n *testNode) Start(ctx context.Context, id string) error  { return n.backend(id).Start(ctx, id) }
func (n *testNode) Attach(ctx context.Context, id string) (runtime.Attachment, error) {
	a, err := n.backend(id).Attach(ctx, id)
	if err == nil && strings.HasPrefix(id, n.blocked) && n.blocked != "" {
		return blockedInput{Attachment: a}, nil
	}
	return a, err
}
func (n *testNode) Logs(ctx context.Context, id string, since, until time.Time) (io.ReadCloser, error) {
	return n.backend(id).Logs(ctx, id, since, until)
}
func (n *testNode) Signal(ctx context.Context, id string, s daemonv1.StopSignal) error {
	return n.backend(id).Signal(ctx, id, s)
}
func (n *testNode) Kill(ctx context.Context, id string) error {
	if n.killHung && strings.HasPrefix(id, n.failed) {
		n.killStarted <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	return n.backend(id).Kill(ctx, id)
}
func (n *testNode) Wait(ctx context.Context, id string) (int32, error) {
	return n.backend(id).Wait(ctx, id)
}

type blockedInput struct{ runtime.Attachment }

func (a blockedInput) Input(ctx context.Context, line string) error {
	if strings.HasPrefix(line, "blocked") {
		<-ctx.Done()
		return ctx.Err()
	}
	return a.Attachment.Input(ctx, line)
}

func nodeHarness(t *testing.T) (*harness, *testNode, *daemonv1.ServerSpec) {
	t.Helper()
	h := newHarness(t, true)
	h.m.Close()
	second := proto.Clone(h.spec).(*daemonv1.ServerSpec)
	second.ServerId = ids.New(ids.Server)
	node := &testNode{servers: map[string]*fakeRuntime{h.spec.GetServerId(): h.rt, second.GetServerId(): {ready: true}}}
	h.o.Runtime = node
	h.o.GetSpec = func(_ context.Context, id string) (*daemonv1.ServerSpec, error) {
		spec := h.spec
		if id == second.GetServerId() {
			spec = second
		}
		return proto.Clone(spec).(*daemonv1.ServerSpec), nil
	}
	var err error
	h.m, err = New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	return h, node, second
}
func submitNode(t *testing.T, h *harness, id, action string) *daemonv1.Command {
	t.Helper()
	c := command(id, action)
	if _, err := h.m.Submit(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	return c
}

func TestFloodedStdinCannotDelayOwnStopOrAnotherServersStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, node, second := nodeHarness(t)
		defer h.close()
		node.blocked = h.spec.GetServerId()
		h.send(t, "create")
		h.send(t, "start")
		submitNode(t, h, second.GetServerId(), "create")
		replies := make(chan error, 320)
		for i := 0; i < 320; i++ {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 1900*time.Millisecond)
				defer cancel()
				replies <- h.m.Input(ctx, h.spec.GetServerId(), "blocked console input")
			}()
		}
		synctest.Wait()
		now := time.Now()
		stop := h.send(t, "stop")
		start := submitNode(t, h, second.GetServerId(), "start")
		if time.Since(now) > time.Second || h.result(t, stop).Phase != "done" || h.result(t, start).Phase != "done" {
			t.Fatal("console input delayed control commands")
		}
		for i := 0; i < 320; i++ {
			if err := <-replies; err == nil {
				t.Fatal("blocked input succeeded")
			}
		}
	})
}

func TestSlowKillAcknowledgementNeverBlocksActor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, node, second := nodeHarness(t)
		defer h.close()
		node.failed = h.spec.GetServerId()
		node.killHung = true
		node.killStarted = make(chan struct{}, 1)
		h.send(t, "create")
		h.send(t, "start")
		if err := h.m.Input(context.Background(), node.failed, "ignore-stop"); err != nil {
			t.Fatal(err)
		}
		submitNode(t, h, second.GetServerId(), "create")
		h.send(t, "stop")
		synctest.Sleep(30 * time.Second)
		select {
		case <-node.killStarted:
		default:
			t.Fatal("original kill deadline was not honored")
		}
		before := time.Now()
		h.send(t, "stop")
		submitNode(t, h, second.GetServerId(), "start")
		if time.Since(before) != 0 {
			t.Fatal("kill acknowledgement blocked command acceptance")
		}
	})
}

func TestObservationFailureIsLocalFailsFastAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, node, second := nodeHarness(t)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		submitNode(t, h, second.GetServerId(), "create")
		h.m.Close()
		node.failed = h.spec.GetServerId()
		node.fault.Store(true)
		var err error
		h.m, err = New(context.Background(), h.o)
		if err != nil {
			t.Fatal("one failed server blocked daemon startup", err)
		}
		synctest.Wait()
		records, err := h.s.Servers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, record := range records {
			if record.ID == node.failed {
				found = record.ObservationFailed && record.State == daemonv1.ServerState_SERVER_STATE_RUNNING
			}
		}
		if !found {
			t.Fatal("last durable observation was not retained")
		}
		now := time.Now()
		if _, err = h.m.Submit(context.Background(), command(node.failed, "stop")); !errors.Is(err, runtime.Failure("runtime_failed")) || time.Since(now) != 0 {
			t.Fatal("failed server command did not fail fast", err)
		}
		submitNode(t, h, second.GetServerId(), "start")
		select {
		case err := <-h.m.Errors:
			t.Fatal("server failure killed daemon", err)
		default:
		}
		seq, _, _ := h.s.Cursor(context.Background())
		node.fault.Store(false)
		synctest.Sleep(time.Second)
		after, _, _ := h.s.Cursor(context.Background())
		if after <= seq {
			t.Fatal("recovery did not emit a normal state event")
		}
		h.send(t, "stop")
	})
}

func TestNarrowedPolicyIsIsolatedAndUnknownActorsAreReaped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.m.Close()
		o := h.o
		o.Policy = testPolicy("different/image:m1")
		var err error
		h.m, err = New(context.Background(), o)
		if err != nil {
			t.Fatal("policy failure killed daemon startup", err)
		}
		synctest.Wait()
		if _, err = h.m.Submit(context.Background(), command(h.spec.GetServerId(), "start")); !errors.Is(err, runtime.Failure("runtime_failed")) {
			t.Fatal(err)
		}
		h.m.Close()
		h.m, err = New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 120; i++ {
			_, err = h.m.Submit(context.Background(), command(ids.New(ids.Server), "stop"))
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		h.m.mu.Lock()
		count := len(h.m.actors)
		h.m.mu.Unlock()
		if count != 1 {
			t.Fatal("ghost actors exhausted node capacity", count)
		}
	})
}

func TestQuarantinePreservesStopIntentAndOriginalKillDeadline(t *testing.T) {
	for _, internal := range []bool{false, true} {
		for _, elapsed := range []time.Duration{5 * time.Second, 35 * time.Second} {
			t.Run(fmt.Sprintf("internal=%t/elapsed=%s", internal, elapsed), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h, node, _ := nodeHarness(t)
					defer h.close()
					h.send(t, "create")
					h.send(t, "start")
					if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
						t.Fatal(err)
					}
					if internal {
						if err := h.m.InternalStop(t.Context(), h.spec.GetServerId(), "internal-stop:disk:"); err != nil {
							t.Fatal(err)
						}
						synctest.Wait()
					} else {
						h.send(t, "stop")
					}
					commands, err := h.s.Commands(context.Background(), time.Time{}, 100)
					if err != nil {
						t.Fatal(err)
					}
					var stop *store.Command
					for _, c := range commands {
						if c.Action == "stop" {
							stop = c
						}
					}
					if stop == nil || stop.KillDeadline.IsZero() {
						t.Fatal("missing stop intent")
					}
					original := stop.KillDeadline
					h.m.Close()
					node.failed = h.spec.GetServerId()
					node.fault.Store(true)
					h.m, err = New(context.Background(), h.o)
					if err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					stop, err = h.s.Command(context.Background(), stop.ID)
					if err != nil || stop.Phase == "done" || !stop.KillDeadline.Equal(original) {
						t.Fatal("quarantine abandoned stop", stop, err)
					}
					h.m.Close()
					synctest.Sleep(elapsed)
					node.fault.Store(false)
					before := time.Now()
					h.m, err = New(context.Background(), h.o)
					if err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if before.Before(original) {
						h.rt.mu.Lock()
						kills := h.rt.kills
						h.rt.mu.Unlock()
						if kills != 0 {
							t.Fatal("kill before original deadline")
						}
						synctest.Sleep(time.Until(original))
					} else if time.Now() != before {
						t.Fatal("past deadline was not applied immediately")
					}
					stop, err = h.s.Command(context.Background(), stop.ID)
					h.rt.mu.Lock()
					kills := h.rt.kills
					h.rt.mu.Unlock()
					if err != nil || stop.Phase != "done" || stop.ErrorCode != "" || !stop.KillDeadline.Equal(original) || kills != 1 {
						t.Fatal("original stop was not completed", stop, kills, err)
					}
				})
			})
		}
	}
}

func TestLiveQuarantineRetriesAnOpenStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, node, _ := nodeHarness(t)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
			t.Fatal(err)
		}
		stop := h.send(t, "stop")
		original := h.result(t, stop).KillDeadline
		node.failed = h.spec.GetServerId()
		node.fault.Store(true)
		h.send(t, "stop") // The observation error quarantines both open stops.
		if h.result(t, stop).Phase == "done" {
			t.Fatal("quarantine abandoned original stop")
		}
		node.fault.Store(false)
		synctest.Sleep(time.Second)
		if !h.result(t, stop).KillDeadline.Equal(original) {
			t.Fatal("retry extended original kill deadline")
		}
		synctest.Sleep(time.Until(original))
		if result := h.result(t, stop); result.Phase != "done" || result.ErrorCode != "" || !result.KillDeadline.Equal(original) {
			t.Fatal(result)
		}
	})
}

func TestDeferredRecoveryTimerDoesNotFireStartupDeadlineEarly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		h.send(t, "create")
		start := h.send(t, "start")
		original := h.result(t, start).StartDeadline
		h.m.Close()
		records, err := h.s.Servers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		records[0].RecoveryPending = true
		if err = h.s.Commit(context.Background(), records[0], nil, nil); err != nil {
			t.Fatal(err)
		}
		h.m, err = New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_STARTING || h.result(t, start).Phase == "done" {
			t.Fatal("recovery notification fired startup timeout early")
		}
		if !h.result(t, start).StartDeadline.Equal(original) {
			t.Fatal("recovery timer extended startup deadline")
		}
		synctest.Sleep(time.Until(original))
		if got := h.result(t, start); got.Phase != "done" || got.ErrorCode != "" || !got.CompletedAt.Equal(original) {
			t.Fatal("original startup deadline was not enforced", got)
		}
	})
}
