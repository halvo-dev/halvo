package server

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// A server whose stored spec has a started pattern from before the limit of one
// pattern runs on after an update of the daemon and takes newer specs of its
// egg. A new pattern beyond the limit is refused and changes nothing.
// Task: TASK-0662 AC-02
func TestRunningServerKeepsAPatternBeyondTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.m.Close()

		id := h.spec.GetServerId()
		h.spec.Started.Regexes = []string{strings.Repeat("x{0,1000}", 7)}
		if err := h.o.Policy.ValidateNew(h.spec, nil); err == nil {
			t.Fatal("the pattern is within the limit")
		}
		record, err := h.s.Server(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if record.Spec, err = proto.Marshal(h.spec); err != nil {
			t.Fatal(err)
		}
		if err := h.s.Commit(ctx, record, nil, nil); err != nil {
			t.Fatal(err)
		}
		if h.m, err = New(ctx, h.o); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := h.state(t); got != daemonv1.ServerState_SERVER_STATE_RUNNING || h.rt.starts != 1 {
			t.Fatalf("after the update of the daemon: %v, %d starts", got, h.rt.starts)
		}

		a := h.m.actors[id]
		load := func(generation uint64) error {
			h.spec.Generation = generation
			return a.call(ctx, func() error { return a.loadSpec(generation) })
		}
		h.spec.Environment["NEW"] = "1"
		if err := load(2); err != nil {
			t.Fatalf("a newer spec with the same pattern: %v", err)
		}
		h.spec.Started.Regexes = []string{strings.Repeat("y{0,1000}", 7)}
		if err := load(3); runtime.Code(err) != "validation_failed" {
			t.Errorf("another pattern beyond the limit: %v", err)
		}
		if a.spec.GetGeneration() != 2 || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Errorf("generation %d, %v", a.spec.GetGeneration(), h.state(t))
		}
	})
}
