package platform

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/backoff"
)

// cgroupCalls records when the parts of containerCgroups are called.
type cgroupCalls struct {
	begin     time.Time
	own, seal []time.Duration
	// ownErr is the result of own; fail is the number of calls of seal that
	// take a minute and leave something.
	ownErr error
	fail   int
	again  chan struct{}
}

func (f *cgroupCalls) cgroups() *containerCgroups {
	*f = cgroupCalls{begin: time.Now(), ownErr: f.ownErr, fail: f.fail, again: make(chan struct{}, 1)}
	return &containerCgroups{again: f.again, own: func(context.Context) error {
		f.own = append(f.own, time.Since(f.begin))
		return f.ownErr
	}, seal: func(ctx context.Context) error {
		f.seal = append(f.seal, time.Since(f.begin))
		if f.fail == 0 {
			return nil
		}
		f.fail--
		if !backoff.Wait(ctx, time.Minute) {
			return ctx.Err()
		}
		return errors.New("left")
	}}
}

func minutes(n ...int) (out []time.Duration) {
	for _, m := range n {
		out = append(out, time.Duration(m)*time.Minute)
	}
	return out
}

// The start of the daemon does the short part for the running containers and
// waits for no other. The rest follows at once, and is repeated until nothing
// is left.
// Task: TASK-0649 AC-03
func TestContainerCgroupsAtDaemonStart(t *testing.T) {
	for name, tc := range map[string]struct {
		own  error
		fail int
		want []time.Duration
	}{
		"nothing left": {nil, 0, nil},
		"one round":    {errors.New("left"), 0, minutes(0)},
		// A round takes a minute; the pauses are 1, 2, 4, 8, 10 and 10 minutes.
		"many rounds": {errors.New("left"), 6, minutes(0, 2, 5, 10, 19, 30, 41)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				f := &cgroupCalls{ownErr: tc.own, fail: tc.fail}
				c := f.cgroups()
				c.start(ctx)
				if len(f.own) != 1 || len(f.seal) != 0 || time.Since(f.begin) != 0 {
					t.Fatalf("the start called %v and %v and took %v", f.own, f.seal, time.Since(f.begin))
				}
				done := make(chan struct{})
				go func() { defer close(done); c.run(ctx) }()
				synctest.Sleep(24 * time.Hour)
				if len(f.own) != 1 || !slices.Equal(f.seal, tc.want) {
					t.Errorf("called at %v, want %v", f.seal, tc.want)
				}
				cancel()
				<-done
			})
		})
	}
}

// Docker that does not answer delays the start of the daemon by a bounded time.
// Task: TASK-0649 AC-03
func TestContainerCgroupsStartIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		begin := time.Now()
		c := containerCgroups{own: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		c.start(t.Context())
		if waited := time.Since(begin); waited != 10*time.Second || !c.left {
			t.Errorf("the start waited %v, left %v", waited, c.left)
		}
	})
}

// A start that leaves the cgroup of its container as it is starts the rounds
// again, with the first pause, as often as it happens.
// Task: TASK-0649 AC-03
func TestContainerCgroupsAfterAStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		f := &cgroupCalls{ownErr: errors.New("left"), fail: 3}
		c := f.cgroups()
		c.start(ctx)
		done := make(chan struct{})
		go func() { defer close(done); c.run(ctx) }()
		synctest.Sleep(time.Hour)
		want := minutes(0, 2, 5, 10)
		if !slices.Equal(f.seal, want) {
			t.Fatalf("called at %v, want %v", f.seal, want)
		}
		f.fail = 1
		f.again <- struct{}{}
		synctest.Sleep(time.Hour)
		f.again <- struct{}{}
		synctest.Sleep(time.Hour)
		want = append(want, minutes(61, 64, 121)...)
		if !slices.Equal(f.seal, want) {
			t.Errorf("called at %v, want %v", f.seal, want)
		}
		f.fail = 1
		f.again <- struct{}{}
		synctest.Sleep(90 * time.Second) // in the middle of a round
		cancel()
		<-done
		if waited := time.Since(f.begin); waited != 3*time.Hour+90*time.Second {
			t.Errorf("a daemon that stops waits: %v", waited)
		}
	})
}

// halvod doctor names running containers whose cgroup is not root's.
// Task: TASK-0649 AC-05
func TestDoctorContainerCgroups(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	fake := &fakeDoctorRuntime{}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return fake, nil }
	if ch := doctorChecks(t)["container_cgroups"]; ch.Status != doctor.OK || ch.Fix != "" {
		t.Errorf("all sealed: %+v", ch)
	}
	fake.unsealed, fake.unsealedErr = 3, errors.New("one more did not answer")
	if ch := doctorChecks(t)["container_cgroups"]; ch.Status != doctor.Warning || !strings.HasSuffix(ch.Detail, "root: 3") || !strings.Contains(ch.Fix, "restart halvod.service") {
		t.Errorf("three left: %+v", ch)
	}
	fake.unsealed = 0
	if ch := doctorChecks(t)["container_cgroups"]; ch.Status != doctor.Warning || !strings.Contains(ch.Detail, "one more did not answer") || ch.Fix == "" {
		t.Errorf("not readable: %+v", ch)
	}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return nil, errors.New("no socket") }
	if ch, ok := doctorChecks(t)["container_cgroups"]; ok {
		t.Errorf("without Docker: %+v", ch)
	}
}
