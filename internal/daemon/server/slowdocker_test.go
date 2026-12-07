package server

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// slowRuntime delays the container writes (create, start, remove). Docker's
// overlay2 graphdriver, which Docker uses with userns-remap, took up to
// 3.2 s for a create on the TASK-0028 Linux host.
type slowRuntime struct {
	*fakeRuntime
	delay time.Duration
}

func (s slowRuntime) pause(ctx context.Context) error {
	select {
	case <-time.After(s.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s slowRuntime) Create(ctx context.Context, spec *daemonv1.ServerSpec, l runtime.Launch) (*runtime.Container, error) {
	if err := s.pause(ctx); err != nil {
		return nil, err
	}
	return s.fakeRuntime.Create(ctx, spec, l)
}

func (s slowRuntime) Start(ctx context.Context, id string) error {
	if err := s.pause(ctx); err != nil {
		return err
	}
	return s.fakeRuntime.Start(ctx, id)
}

func (s slowRuntime) Remove(ctx context.Context, id string) error {
	if err := s.pause(ctx); err != nil {
		return err
	}
	return s.fakeRuntime.Remove(ctx, id)
}

// A Docker that needs a few seconds per container write still creates and
// starts the server; the write bound is not the 2 s of a read.
func TestSlowContainerWritesStillStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.m.Close()
		h.o.Runtime = slowRuntime{fakeRuntime: h.rt, delay: 3 * time.Second}
		var err error
		if h.m, err = New(context.Background(), h.o); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"create", "start"} {
			c := h.send(t, action)
			synctest.Sleep(time.Minute)
			if got := h.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
				t.Fatalf("%s %+v", action, got)
			}
		}
	})
}
