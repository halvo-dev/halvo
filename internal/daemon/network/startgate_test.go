package network

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// A container start waits at the gate until the recreation ends, for a bounded
// time, or until the start itself is stopped.
//
// Task: TASK-0675 AC-02, AC-03
func TestAStartWaitsAtTheGate(t *testing.T) {
	for name, tc := range map[string]struct {
		after  func(release, cancel func()) // a second
		want   error
		waited time.Duration
	}{
		"released":            {func(release, _ func()) { release() }, nil, time.Second},
		"the hold hangs":      {func(func(), func()) {}, ErrUnavailable, StartWait},
		"the start is halted": {func(_, cancel func()) { cancel() }, context.Canceled, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var g StartGate
				release, ok := g.Hold()
				if !ok {
					t.Fatal("the gate is closed")
				}
				if _, again := g.Hold(); again {
					t.Error("two recreations at the same time")
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				begin := time.Now()
				time.AfterFunc(time.Second, func() { tc.after(release, cancel) })
				leave, err := g.Enter(ctx)
				if waited := time.Since(begin); waited != tc.waited || !errors.Is(err, tc.want) {
					t.Fatalf("%v after %v, want %v after %v", err, waited, tc.want, tc.waited)
				}
				if err == nil {
					leave()
				} else {
					release()
				}
				// Nothing stays behind: the next recreation can begin.
				if _, ok = g.Hold(); !ok {
					t.Error("the gate stays closed")
				}
			})
		})
	}
}

// The gate stays open while a container is starting.
//
// Task: TASK-0675 AC-03
func TestTheGateWaitsForAStart(t *testing.T) {
	var g StartGate
	first, err := g.Enter(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second, err := g.Enter(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, leave := range []func(){first, second} {
		if _, ok := g.Hold(); ok {
			t.Error("held during a start")
		}
		leave()
	}
	if _, ok := g.Hold(); !ok {
		t.Error("not free after the starts")
	}
}

// A start that comes during a recreation goes on with the new network, and gets a
// clear error if there is none. One that is refused holds nothing back.
//
// Task: TASK-0675 AC-02, AC-03
func TestAStartDuringARecreation(t *testing.T) {
	for name, tc := range map[string]struct {
		docker error // of every creation
		want   error
	}{
		"recreated":       {nil, nil},
		"no network left": {errDocker, ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBridgeTest(t)
				started := make(chan error, 2)
				b.d.onCreate = func(context.Context, Config) error {
					go func() {
						end, err := b.g.BeginStart(t.Context())
						if err == nil {
							end()
						}
						started <- err
					}()
					synctest.Wait()
					if len(started) != 0 {
						t.Error("a container started while there was no network")
					}
					return tc.docker
				}
				b.g.SetBridgeMTU(1400)
				b.g.Tick(t.Context(), false)
				b.g.followMTU(t.Context())
				if err := <-started; !errors.Is(err, tc.want) {
					t.Errorf("start: %v, want %v", err, tc.want)
				}
				synctest.Wait()
				if _, ok := b.g.starts.Hold(); !ok {
					t.Error("the next recreation cannot begin")
				}
			})
		})
	}
}
