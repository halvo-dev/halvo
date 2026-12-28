package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func consoleCommand(server, line, key string) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_SendConsoleCommand{SendConsoleCommand: &daemonv1.SendConsoleCommand{ServerId: server, Command: line, IdempotencyKey: key}}}
}

func echoes(h *harness, line string) int {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	n := 0
	for _, entry := range h.rt.process.history {
		if entry.line == "echo: "+line {
			n++
		}
	}
	return n
}

// AC: SPEC-0007 AC-13
func TestSendConsoleCommandReplayAndHello(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		c := consoleCommand(h.spec.GetServerId(), "say schedule", "step-one")
		if _, err := h.m.Submit(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		want := h.result(t, c).Result()
		if want.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || want.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN || want.GetConsole().GetBytesWritten() != 13 {
			t.Fatal(want)
		}
		alias := consoleCommand(h.spec.GetServerId(), "say changed", "step-one")
		for _, replay := range []*daemonv1.Command{c, alias} {
			r, err := h.m.Submit(t.Context(), replay)
			expected := proto.Clone(want).(*daemonv1.CommandResult)
			expected.CommandId = replay.GetCommandId()
			if err != nil || !proto.Equal(r.GetCommandResult(), expected) {
				t.Fatalf("replay: %v %v", r, err)
			}
		}
		if echoes(h, "say schedule") != 1 || echoes(h, "say changed") != 0 {
			t.Fatal("replayed stdin")
		}
		hello, err := h.m.HelloSnapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, s := range hello.GetCommands() {
			if s.GetCommandId() == c.GetCommandId() {
				found = proto.Equal(s.GetResult(), want)
			}
		}
		if !found {
			t.Fatal("Hello omitted console outcome")
		}
		found = false
		for _, s := range hello.GetCommands() {
			if s.GetCommandId() == alias.GetCommandId() {
				found = s.GetResult().GetConsole().GetState() == want.GetConsole().GetState()
			}
		}
		if !found {
			t.Fatal("Hello omitted replay alias")
		}
		h.m.Close()
		h.m, err = New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		r, err := h.m.Submit(t.Context(), c)
		if err != nil || !proto.Equal(r.GetCommandResult(), want) || echoes(h, "say schedule") != 1 {
			t.Fatalf("restart replay: %v %v", r, err)
		}
	})
}

func TestWritingConsoleAliasSettlesInHelloWithoutReopen(t *testing.T) {
	h := newHarness(t, true)
	defer h.close()
	now := time.Now()
	canonical, _, err := h.s.Accept(t.Context(), &store.Command{ID: ids.New(ids.Command), ServerID: ids.New(ids.Server), Action: "console", ReceivedAt: now, ExecutionDeadline: now.Add(time.Minute), Console: &store.ConsoleWrite{Key: "in-flight"}}, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	canonical.Phase = "writing"
	if err := h.s.Commit(t.Context(), nil, []*store.Command{canonical}, nil); err != nil {
		t.Fatal(err)
	}
	requested := ids.New(ids.Command)
	alias, fresh, err := h.s.Accept(t.Context(), &store.Command{ID: requested, ServerID: canonical.ServerID, Action: "console", ReceivedAt: now, ExecutionDeadline: now.Add(time.Minute), Console: &store.ConsoleWrite{Key: "in-flight"}}, now.Add(time.Minute))
	if err != nil || fresh || alias.Phase != "alias" || alias.Console.AliasOf != canonical.ID {
		t.Fatal("alias not accepted during writing", alias, fresh, err)
	}
	canonical.Phase, canonical.CompletedAt = "done", now
	canonical.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	canonical.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN
	canonical.Console.BytesWritten = 5
	if err := h.s.Commit(t.Context(), nil, []*store.Command{canonical}, nil); err != nil {
		t.Fatal(err)
	}
	// No Store.Open/backfill or manager restart between alias acceptance,
	// canonical completion and Hello: Accept must have indexed this alias.
	hello, err := h.m.HelloSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range hello.GetCommands() {
		if status.GetCommandId() == requested {
			result := status.GetResult()
			if status.GetOpen() || result.GetCommandId() != requested || result.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN || result.GetConsole().GetBytesWritten() != 5 {
				t.Fatal("live alias did not settle without backfill", status)
			}
			return
		}
	}
	t.Fatal("Hello omitted in-flight alias")
}

// AC: SPEC-0007 AC-13
func TestSendConsoleCommandRefusalsAndValidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		for _, stage := range []string{"unknown", "offline", "starting"} {
			if stage == "offline" {
				h.send(t, "create")
			}
			if stage == "starting" {
				h.send(t, "start")
			}
			c := consoleCommand(h.spec.GetServerId(), "say no", stage)
			r, err := h.m.Submit(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			want := "server_not_running"
			if stage == "unknown" {
				want = "not_found"
			}
			if got := h.result(t, c).Result(); got.GetErrorCode() != want || got.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN {
				t.Fatalf("%s: %v / %v", stage, got, r)
			}
		}
		for _, line := range []string{"", strings.Repeat("a", 1025), "one\ntwo", "one\rtwo", "tab\t", "nul\x00", "del\x7f", "c1\u0085", string([]byte{0xff})} {
			if _, _, _, err := ValidateCommand(consoleCommand(h.spec.GetServerId(), line, "valid")); err == nil {
				t.Fatalf("accepted %q", line)
			}
		}
		for _, key := range []string{"", strings.Repeat("k", 129), "bad\nkey"} {
			if _, _, _, err := ValidateCommand(consoleCommand(h.spec.GetServerId(), "ok", key)); err == nil {
				t.Fatal("invalid key")
			}
		}
		if _, _, _, err := ValidateCommand(consoleCommand(h.spec.GetServerId(), strings.Repeat("a", 1024), strings.Repeat("k", 128))); err != nil {
			t.Fatal(err)
		}
		foreign := consoleCommand(ids.New(ids.Server), "say foreign", "foreign")
		if _, err := h.m.Submit(t.Context(), foreign); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := h.result(t, foreign).Result(); got.GetErrorCode() != "not_found" {
			t.Fatal(got)
		}
	})
}

// A server that is still starting after its start is done takes console commands
// like a running one, its stop line included. While a start is open, also that
// of a restart, it refuses them.
//
// Task: TASK-0667 AC-01, SPEC-0007 D81
func TestSendConsoleCommandWhileStarting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		send := func(line, key, code string) {
			t.Helper()
			c := consoleCommand(h.spec.GetServerId(), line, key)
			if _, err := h.m.Submit(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if got := h.result(t, c); got.Phase != "done" || got.ErrorCode != code {
				t.Fatalf("%s: %s %q, want %q", key, got.Phase, got.ErrorCode, code)
			}
			if written := echoes(h, line) == 1; written != (code == "") {
				t.Fatalf("%s: written %v", key, written)
			}
		}
		h.send(t, "create")
		h.send(t, "start")
		send("say one", "start is open", "server_not_running")
		synctest.Sleep(31 * time.Second)
		send("say two", "start is done", "")
		h.do(t, "restart", 1)
		send("say three", "restart is open", "server_not_running")
		synctest.Sleep(31 * time.Second)
		send("say four", "restart is done", "")
		send("stop", "stop line", "")
		h.wantState(t, offline)
		send("say five", "offline", "server_not_running")
	})
}

// blockedRuntime takes no input line until the write is given up.
type blockedRuntime struct{ *fakeRuntime }
type blockedAttachment struct{ runtime.Attachment }

func (r blockedRuntime) Attach(ctx context.Context, id string) (runtime.Attachment, error) {
	a, err := r.fakeRuntime.Attach(ctx, id)
	return blockedAttachment{a}, err
}
func (blockedAttachment) Input(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// A stop line that was never written leaves the server in the state it had.
//
// Task: TASK-0667 AC-01, SPEC-0007 D81
func TestUnwrittenStopLineKeepsTheState(t *testing.T) {
	for _, ready := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, ready)
			defer h.close()
			h.o.Runtime = blockedRuntime{h.rt}
			h.restartDaemon(t)
			h.send(t, "create")
			h.send(t, "start")
			synctest.Sleep(31 * time.Second)
			before := h.state(t)
			// One line is in writing for 5 s; meanwhile the queue fills up.
			if _, err := h.m.Submit(t.Context(), consoleCommand(h.spec.GetServerId(), "say hi", "blocked")); err != nil {
				t.Fatal(err)
			}
			for range 8 {
				synctest.Sleep(500 * time.Millisecond)
				go func() { _ = h.m.Input(context.Background(), h.spec.GetServerId(), "say hi") }()
			}
			synctest.Wait()
			c := consoleCommand(h.spec.GetServerId(), "stop", "stop line")
			if _, err := h.m.Submit(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if got := h.result(t, c).Result(); got.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN || got.GetErrorCode() == "" {
				t.Fatal(got)
			}
			if want := map[bool]daemonv1.ServerState{false: starting, true: running}[ready]; before != want || h.state(t) != want {
				t.Fatalf("state %v, then %v, want %v", before, h.state(t), want)
			}
			synctest.Sleep(3 * time.Second)
		})
	}
}

// AC: SPEC-0007 AC-13
func TestSendConsoleCommandCrashNeverReplays(t *testing.T) {
	for _, point := range []string{"after:accepted", "before:console-write", "after:console-write", "before:written", "before:done"} {
		t.Run(point, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, true)
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				h.m.options.Hook = func(p string, c *store.Command) error {
					if p == point && c.Action == "console" {
						return ErrCrash
					}
					return nil
				}
				c := consoleCommand(h.spec.GetServerId(), "say once", "crash-step")
				if _, err := h.m.Submit(t.Context(), c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				select {
				case err := <-h.m.Errors:
					if !errors.Is(err, ErrCrash) {
						t.Fatal(err)
					}
				default:
					t.Fatal("hook missed")
				}
				writes := echoes(h, "say once")
				h.m.Close()
				var err error
				h.m, err = New(context.Background(), h.o)
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				got := h.result(t, c).Result()
				state := daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN
				code := "console_write_uncertain"
				if point == "after:accepted" {
					state = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN
					code = "validation_failed"
				}
				if point == "before:done" {
					state = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN
					code = ""
				}
				if got.GetErrorCode() != code || got.GetConsole().GetState() != state {
					t.Fatal(got)
				}
				if _, err = h.m.Submit(t.Context(), c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if echoes(h, "say once") != writes {
					t.Fatal("crash replay wrote stdin")
				}
				hello, err := h.m.HelloSnapshot(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, entry := range hello.GetCommands() {
					if entry.GetCommandId() == c.GetCommandId() {
						found = proto.Equal(entry.GetResult(), got)
					}
				}
				if !found {
					t.Fatal("missing restart proof")
				}
			})
		})
	}
}

func TestSendConsoleStopLineKeepsOriginalTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		if err := h.m.Input(t.Context(), h.spec.GetServerId(), "ignore-stop"); err != nil {
			t.Fatal(err)
		}
		c := consoleCommand(h.spec.GetServerId(), "stop", "stop-step")
		if _, err := h.m.Submit(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_STOPPING || echoes(h, "stop") != 1 {
			t.Fatal("stop not detected")
		}
		before := time.Now()
		synctest.Sleep(10 * time.Second)
		h.m.Close()
		var err error
		h.m, err = New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(time.Until(before.Add(30 * time.Second)))
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || echoes(h, "stop") != 1 {
			t.Fatal("stop timer replay/reset")
		}
	})
}

type partialConsoleRuntime struct{ *fakeRuntime }
type partialConsoleAttachment struct{ runtime.Attachment }

func (r partialConsoleRuntime) Attach(ctx context.Context, id string) (runtime.Attachment, error) {
	a, err := r.fakeRuntime.Attach(ctx, id)
	if err != nil {
		return nil, err
	}
	return partialConsoleAttachment{a}, nil
}
func (a partialConsoleAttachment) InputBytes(ctx context.Context, _ string) (uint32, error) {
	<-ctx.Done()
	return 1, ctx.Err()
}

// AC: SPEC-0007 AC-13
func TestSendConsolePartialWriteFiveSecondBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.m.Close()
		h.o.Runtime = partialConsoleRuntime{h.rt}
		var err error
		h.m, err = New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		c := consoleCommand(h.spec.GetServerId(), "partial", "partial-step")
		before := time.Now()
		if _, err := h.m.Submit(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		synctest.Sleep(5 * time.Second)
		got := h.result(t, c).Result()
		if time.Since(before) != 5*time.Second || got.GetErrorCode() != "console_write_uncertain" || got.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN || got.GetConsole().GetBytesWritten() != 1 {
			t.Fatal(got, time.Since(before))
		}
		if _, err := h.m.Submit(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	})
}

func TestConsoleLifecycleFencingPreservesWriteEvidence(t *testing.T) {
	for _, phase := range []string{"accepted", "writing", "written"} {
		c := &store.Command{Action: "console", Phase: phase, Console: &store.ConsoleWrite{}}
		done(c, "server_deleting")
		want := daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN
		code := "validation_failed"
		if phase == "writing" {
			want = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN
			code = "console_write_uncertain"
		}
		if phase == "written" {
			want = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN
			code = ""
		}
		if c.Result().GetConsole().GetState() != want || c.ErrorCode != code {
			t.Fatal(phase, c.Result())
		}
	}
}

func TestConsoleActorReplayChecksServerBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		c := consoleCommand(h.spec.GetServerId(), "say own", "own-step")
		if _, err := h.m.Submit(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		other := ids.New(ids.Server)
		h.m.mu.Lock()
		a := h.m.newActor(&store.Server{ID: other})
		h.m.mu.Unlock()
		foreign := proto.Clone(c).(*daemonv1.Command)
		foreign.GetSendConsoleCommand().ServerId = other
		reply := make(chan response, 1)
		if err := a.accept(request{ctx: t.Context(), command: foreign, reply: reply}); err != nil {
			t.Fatal(err)
		}
		if got := <-reply; !errors.Is(got.err, runtime.Failure("not_found")) {
			t.Fatal("foreign replay disclosed journal", got.err)
		}
		if echoes(h, "say own") != 1 {
			t.Fatal("replay wrote stdin")
		}
	})
}

func TestDurableConsoleJoinsWriteAcknowledgementOnExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		written, release := make(chan struct{}), make(chan struct{})
		var w *inputWriter
		write := func(context.Context, string) error { w.cancel(); close(written); <-release; return nil }
		w = newInputWriter(t.Context(), write, func() error { return nil })
		defer w.close()
		result := make(chan error, 1)
		go func() { result <- w.enqueueConsole(t.Context(), "stop", 5*time.Second, write, true) }()
		<-written
		synctest.Wait()
		select {
		case err := <-result:
			close(release)
			t.Fatal("exit hid pending write acknowledgement", err)
		default:
		}
		close(release)
		synctest.Wait()
		if err := <-result; err != nil {
			t.Fatal("completed write lost on exit", err)
		}
	})
}
