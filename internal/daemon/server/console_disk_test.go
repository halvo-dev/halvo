package server

import (
	"context"
	goruntime "runtime"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/store/storetest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// consoleLimit is the time the console socket gives a command.
const consoleLimit = 2 * time.Second

// runningConsole is a running server of h, with what reaches its stdin.
func runningConsole(t *testing.T, h *harness) (*actor, <-chan string) {
	t.Helper()
	stdin := make(chan string, 8)
	writer := newInputWriter(t.Context(), func(_ context.Context, line string) error { stdin <- line; return nil }, func() error { return nil })
	t.Cleanup(writer.close)
	return &actor{id: h.spec.GetServerId(), manager: h.m, writer: writer, inputState: daemonv1.ServerState_SERVER_STATE_RUNNING, inputBucket: console.NewBucket(5, 8, time.Now())}, stdin
}

// input sends a line as the console socket does. A command that is not answered
// in time fails the test, after release has let it go.
func input(t *testing.T, a *actor, line string, release func()) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), consoleLimit)
	defer cancel()
	answer := make(chan error, 1)
	go func() { answer <- a.consoleInput(ctx, line) }()
	select {
	case err := <-answer:
		if err != nil {
			return runtime.Code(err)
		}
		return ""
	case <-time.After(2 * consoleLimit):
		release()
		t.Fatalf("%q waits for the database", line)
		return ""
	}
}

// Task: TASK-0686 AC-01
func TestConsoleInputDoesNotWaitForTheDatabase(t *testing.T) {
	h := newHarness(t, false)
	defer h.close()
	a, stdin := runningConsole(t, h)
	release := storetest.Hold(t, h.s)
	if code := input(t, a, "say hello", release); code != "" {
		t.Errorf("refused with %s", code)
	}
	release()
	select {
	case line := <-stdin:
		if line != "say hello" {
			t.Errorf("stdin got %q", line)
		}
	default:
		t.Error("nothing reached stdin")
	}
}

// Task: TASK-0686 AC-02
func TestConsoleInputOfARestoringServer(t *testing.T) {
	h := newHarness(t, false)
	defer h.close()
	a, stdin := runningConsole(t, h)
	other, _ := runningConsole(t, h)
	other.id = ids.New(ids.Server)
	j := &store.RestoreJournal{ServerID: a.id, FenceID: ids.New(ids.Restore)}

	// The fence counts from the moment it is to be written.
	release := storetest.Hold(t, h.s)
	saved := make(chan error, 1)
	go func() { saved <- h.s.SaveRestore(context.Background(), j, nil) }()
	for limit := time.After(consoleLimit); ; {
		if restoring, err := h.s.Restoring(t.Context(), a.id); err != nil {
			t.Fatal(err)
		} else if restoring {
			break
		}
		select {
		case <-limit:
			release()
			t.Fatal("no fence while it is written")
		default:
			goruntime.Gosched()
		}
	}
	if code := input(t, a, "stop", release); code != "server_restoring" {
		t.Errorf("while the fence is written: %q", code)
	}
	if code := input(t, other, "list", release); code != "" {
		t.Errorf("another server: %q", code)
	}
	release()
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	if code := input(t, a, "stop", func() {}); code != "server_restoring" {
		t.Errorf("with the fence: %q", code)
	}
	if err := h.s.ClearRestore(t.Context(), a.id, j.FenceID); err != nil {
		t.Fatal(err)
	}
	if code := input(t, a, "list", func() {}); code != "" {
		t.Errorf("after the restore: %q", code)
	}
	if line := <-stdin; line != "list" {
		t.Errorf("stdin got %q", line)
	}
}
