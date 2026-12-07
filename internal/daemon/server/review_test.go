package server

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

func TestNeverAttemptedConsoleStopDoesNotKill(t *testing.T) {
	for _, kind := range []string{"gone", "full", "expired"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, true)
				defer h.close()
				h.spec.StopTimeoutSeconds = 1
				h.send(t, "create")
				h.send(t, "start")
				h.m.options.Hook = func(point string, c *store.Command) error {
					if point != "before:console-write" {
						return nil
					}
					a := h.m.actors[h.spec.GetServerId()]
					a.spec.StopTimeoutSeconds = 1
					if kind == "gone" {
						a.writer.cancel()
						return nil
					}
					// An interactive backlog blocks transport admission, independently
					// of the actor or the reserved power slot.
					started := make(chan struct{})
					block := func(ctx context.Context, _ string) error {
						select {
						case <-started:
						default:
							close(started)
						}
						<-ctx.Done()
						return ctx.Err()
					}
					go func() { _ = a.writer.enqueueConsole(a.ctx(), "interactive", 2*time.Second, block, false) }()
					<-started
					n := 8
					if kind == "expired" {
						n = 4
					}
					for range n {
						a.writer.queue <- inputJob{ctx: a.ctx(), line: "backlog", timeout: 2 * time.Second, write: block, reply: make(chan error, 1), attempt: &atomic.Uint32{}}
					}
					return nil
				}
				c := consoleCommand(h.spec.GetServerId(), "stop", "never-written-stop")
				if _, err := h.m.Submit(t.Context(), c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if kind == "expired" {
					synctest.Sleep(5 * time.Second)
				}
				result := h.result(t, c).Result()
				if result.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN || result.GetConsole().GetBytesWritten() != 0 {
					t.Fatal(result)
				}
				want := "validation_failed"
				if kind == "gone" {
					want = "server_not_running"
				}
				if result.GetErrorCode() != want {
					t.Fatal(result)
				}
				if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || echoes(h, "stop") != 0 {
					t.Fatal("never-written stop changed runtime")
				}
				synctest.Sleep(31 * time.Second)
				h.rt.mu.Lock()
				kills := h.rt.kills
				h.rt.mu.Unlock()
				if kills != 0 || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatal("never-written stop killed process", kills)
				}
			})
		})
	}
}

func TestConsoleTokenBucketRefusesBeforeJournal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		for i := range 8 {
			c := consoleCommand(h.spec.GetServerId(), "say limited", strconv.Itoa(i))
			if _, err := h.m.Submit(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		c := consoleCommand(h.spec.GetServerId(), "say refused", "limited")
		if _, err := h.m.Submit(t.Context(), c); !errors.Is(err, runtime.Failure("validation_failed")) {
			t.Fatal(err)
		}
		if got, err := h.s.Command(t.Context(), c.GetCommandId()); err != nil || got != nil {
			t.Fatal("rate refusal was journaled", got, err)
		}
	})
}
