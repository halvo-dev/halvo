package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/backoff"
)

// A Docker under load can hold a container for longer than one call waits. What
// it did then shows only in the state of the container, so the installer and the
// fix-up go on from that state, as the start of a server does after resume. The
// difference is where: the server's actor observes again and refuses every
// command until it has. An installation can wait outside the actor, like its
// other phases, so that the server can be deleted meanwhile.

const (
	// containerLimit bounds creating and starting one container of an install,
	// with all attempts: the budget that a server's container has. In CI, Docker
	// held an installer for more than 20 s and started it then. One that takes
	// minutes for a container hangs, and whoever waits for the server should see
	// an error. The installer's own time limit runs meanwhile, and may end first.
	containerLimit = ContainerBudget
	// inspectTimeout bounds one look at a container, and inspectInterval is the
	// pause before the next one. While a container comes up, the pause grows to
	// inspectIntervalMax: every attempt is several requests to a Docker that has
	// too much to do already.
	inspectTimeout     = 2 * time.Second
	inspectInterval    = time.Second
	inspectIntervalMax = 5 * time.Second
	// taskRemoveTimeout bounds one removal of such a container. The pause before
	// the next one grows from removeInterval to removeIntervalMax, which is how
	// long an installer that Docker starts late can run at most.
	taskRemoveTimeout = 15 * time.Second
	removeInterval    = 5 * time.Second
	removeIntervalMax = time.Minute
	// lateCreateLimit is how long a container is looked for that Docker did not
	// have when it was to be removed, but was asked to create before. It has the
	// environment of the server, and it never runs. After this time it is left to
	// the next start of the daemon.
	lateCreateLimit = 10 * time.Minute
)

var (
	// errPhaseExpired: the deadline of the phase has passed, and the container
	// does not run.
	errPhaseExpired = errors.New("install: the time of the phase is over")
	// errNoContainer: containerLimit has passed.
	errNoContainer = fmt.Errorf("install: no container that runs after %s", containerLimit)
)

// requestError is a failure on the daemon's side, before Docker is asked.
type requestError struct{ error }

func (e requestError) Unwrap() error { return e.error }

// taskStart is one container of an install that has to run.
type taskStart struct {
	name string
	role string // for the hooks
	// deadline is that of the phase. After it nothing is created or started.
	deadline time.Time
	// network: the container is on the Halvo bridge.
	network bool
	// request is what to create. It is made outside the actor, and only if there is
	// no container; every attempt has the same one.
	request func(context.Context) (runtime.TaskRequest, error)
}

// startTask brings up a container of an install outside the actor. The result is
// its state: it runs, or it did already.
func (a *actor) startTask(c *store.Command, t taskStart) {
	limit := time.Now().Add(containerLimit)
	if t.deadline.Before(limit) {
		limit = t.deadline
	}
	// Also a daemon that comes back after the deadline looks at the container.
	if least := time.Now().Add(containerWriteTimeout); limit.Before(least) {
		limit = least
	}
	commandID := c.ID
	a.async(c, limit, func(ctx context.Context) (any, error) {
		tasks, err := a.tasks()
		if err != nil {
			return nil, requestError{err}
		}
		return a.bringUp(ctx, tasks, c, commandID, t)
	})
}

// bringUp goes on from the state of the container until it runs, an attempt
// fails, or ctx ends. A call that Docker does not answer in time is not a result.
func (a *actor) bringUp(ctx context.Context, tasks runtime.Tasks, c *store.Command, commandID string, t taskStart) (*runtime.TaskState, error) {
	var request *runtime.TaskRequest
	late, told, pause := false, false, backoff.New(inspectInterval, inspectIntervalMax)
	last := runtime.ErrUnanswered
	for {
		st, known, err := inspectOnce(ctx, tasks, t.name)
		if st != nil && st.ID != "" && ctx.Err() == nil { // no ID: Docker says nothing about it
			a.lateCreates.Delete(t.name)
		}
		if st != nil && known {
			if err = a.holdFound(ctx, c, commandID, st); err != nil && final(ctx, err) {
				return nil, err
			}
			known = err == nil
		}
		switch {
		case !known:
		case st != nil && st.Status != runtime.TaskCreated:
			if st.Status == runtime.TaskRunning {
				if err = a.sealTask(ctx, tasks, st.ID); err != nil {
					return nil, err
				}
			}
			if late { // Docker has started it after all, maybe just before the limit
				if err = a.reached(ctx, "after:start_"+t.role, c); err != nil && final(ctx, err) {
					return nil, err
				}
			}
			return st, nil
		case !time.Now().Before(t.deadline):
			if st != nil {
				remove, cancel := context.WithTimeout(ctx, containerWriteTimeout)
				_ = tasks.RemoveTask(remove, st.ID)
				cancel()
			}
			return nil, errPhaseExpired
		default:
			if st == nil && request == nil {
				var r runtime.TaskRequest
				if r, err = t.request(ctx); err == nil {
					request = &r
				} else if err = (requestError{err}); final(ctx, err) {
					return nil, err
				}
			}
			if err == nil {
				if st, err = a.createAndStart(ctx, tasks, c, t, st, request); err == nil {
					return st, nil
				}
				if final(ctx, err) {
					return nil, err
				}
				late = true
			}
		}
		if err != nil {
			last = err
			if !told && ctx.Err() == nil {
				told = true
				a.manager.options.Logger.Warn("Docker is slow, waiting for the container of an install", "server_id", a.id, "command_id", commandID, "container", t.name, "error", err.Error())
			}
		}
		if backoff.Wait(ctx, pause.Next()) {
			continue
		}
		switch {
		case !errors.Is(ctx.Err(), context.DeadlineExceeded):
			return nil, ctx.Err()
		case !time.Now().Before(t.deadline):
			return nil, errPhaseExpired
		}
		return nil, fmt.Errorf("%w: %w", errNoContainer, last)
	}
}

// final reports an error that ends the wait for a container: everything but a
// request that Docker has not answered, and the end of ctx itself.
func final(ctx context.Context, err error) bool {
	return !runtime.Unanswered(err) && (ctx.Err() == nil || !errors.Is(err, ctx.Err()))
}

// createAndStart is one attempt. st is the container that was created already.
func (a *actor) createAndStart(ctx context.Context, tasks runtime.Tasks, c *store.Command, t taskStart, st *runtime.TaskState, r *runtime.TaskRequest) (*runtime.TaskState, error) {
	if st == nil {
		id, err := a.createOnce(ctx, tasks, *r)
		if err != nil {
			return nil, err
		}
		if err = a.reached(ctx, "after:create_"+t.role, c); err != nil {
			return nil, err
		}
		st = &runtime.TaskState{ID: id, Name: t.name, Writable: !r.ReadonlyRootfs, ScratchBytes: r.ScratchBytes}
	}
	if err := a.startOnce(ctx, tasks, t, st.ID); err != nil {
		return nil, err
	}
	if err := a.reached(ctx, "after:start_"+t.role, c); err != nil {
		return nil, err
	}
	st.Status = runtime.TaskRunning
	return st, nil
}

// reached is hook for the work outside the actor. Only a test has a hook: the
// install does not wait for a busy actor for nothing, maybe beyond the limit.
func (a *actor) reached(ctx context.Context, point string, c *store.Command) error {
	if a.manager.options.Hook == nil {
		return nil
	}
	return a.call(ctx, func() error { return a.hook(point, c) })
}

// createOnce asks Docker for the container, and remembers it in lateCreates for
// as long as Docker may still create it: until it is there, or until Docker has
// refused the only request for it. What it learns after the end of ctx is too
// late for that: the removal may have looked already.
func (a *actor) createOnce(ctx context.Context, tasks runtime.Tasks, r runtime.TaskRequest) (string, error) {
	_, open := a.lateCreates.LoadOrStore(r.Name, nil)
	call, cancel := context.WithTimeout(ctx, containerWriteTimeout)
	defer cancel()
	id, err := tasks.CreateTask(call, r)
	if ctx.Err() == nil && (err == nil || !open && !runtime.Unanswered(err)) {
		a.lateCreates.Delete(r.Name)
	}
	return id, err
}

// sealTask is for a container that runs although nobody got the answer to its
// start, maybe since a daemon before this one.
func (a *actor) sealTask(ctx context.Context, tasks runtime.Tasks, id string) error {
	ctx, cancel := context.WithTimeout(ctx, containerWriteTimeout)
	defer cancel()
	return tasks.SealTask(ctx, id)
}

// startOnce holds the bridge as it is only for as long as the call takes.
func (a *actor) startOnce(ctx context.Context, tasks runtime.Tasks, t taskStart, id string) error {
	if t.network {
		end, err := a.beginStart(ctx)
		if err != nil {
			return err
		}
		defer end()
	}
	ctx, cancel := context.WithTimeout(ctx, containerWriteTimeout)
	defer cancel()
	return tasks.StartTask(ctx, id)
}

// inspectOnce looks at a container once. known is false if Docker gives no state
// of it; st can still have its ID then.
func inspectOnce(ctx context.Context, tasks runtime.Tasks, name string) (st *runtime.TaskState, known bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	st, err = tasks.InspectTask(ctx, name)
	return st, err == nil && (st == nil || st.Status != runtime.TaskUnknown), err
}

// startFailed says how an install goes on whose container did not come up. fatal
// is an error that is none of this install.
func (a *actor) startFailed(err error) (fatal error, expired bool) {
	var journal journalError
	if a.ctx().Err() != nil || errors.As(err, &journal) {
		return err, false
	}
	return nil, errors.Is(err, errPhaseExpired)
}

// startInstaller creates and starts the installer, or finds it. A newer spec that
// arrives after the first request is for the next install.
func (a *actor) startInstaller(c *store.Command) error {
	spec, err := a.requestSpec(c)
	if err != nil {
		return a.failInstall(c, runtime.Code(err), err)
	}
	image := a.taskImage(spec)
	a.startTask(c, taskStart{name: InstallerName(a.record.ID, c.ID), role: "installer", deadline: c.InstallDeadline, network: true, request: func(ctx context.Context) (runtime.TaskRequest, error) {
		return a.installerRequest(ctx, c, spec, image)
	}})
	return nil
}

func (a *actor) installerStarted(c *store.Command, r workResult) error {
	if r.err == nil {
		return a.installerFound(c, r.value.(*runtime.TaskState))
	}
	fatal, expired := a.startFailed(r.err)
	switch {
	case fatal != nil:
		return fatal
	case expired:
		return a.finishInstall(c, "install_timeout", nil)
	}
	return a.failInstall(c, runtime.Code(r.err), r.err)
}

// startFixup is startInstaller for the current attempt of the fix-up. It runs in
// the image of the installer.
func (a *actor) startFixup(c *store.Command) error {
	installer, err := a.requestSpec(c)
	if err != nil {
		return a.failInstall(c, runtime.Code(err), err)
	}
	spec, image, attempt := a.spec, a.taskImage(installer), c.FixupAttempt
	a.startTask(c, taskStart{name: FixupName(a.record.ID, c.ID, attempt), role: "fixup", deadline: c.FixupDeadline, request: func(ctx context.Context) (r runtime.TaskRequest, err error) {
		err = a.build(ctx, func() error {
			if err := a.hook("before:create_fixup", c); err != nil {
				return err
			}
			volume, err := a.volumePath()
			if err != nil {
				return err
			}
			ids := a.manager.options.Egg.ContainerIDs
			r = FixupRequest(spec, c.ID, attempt, image, volume, ids.UID, ids.GID)
			return nil
		})
		return r, err
	}})
	return nil
}

func (a *actor) fixupStarted(c *store.Command, r workResult) error {
	if r.err == nil {
		return a.fixupFound(c, r.value.(*runtime.TaskState))
	}
	fatal, expired := a.startFailed(r.err)
	var request requestError
	switch {
	case fatal != nil:
		return fatal
	case expired:
		c.FixupTimedOut = true
		return a.nextFixup(c)
	case errors.As(r.err, &request), errors.Is(r.err, errNoContainer):
		// Another attempt would end like this one.
		return a.failInstall(c, runtime.Code(r.err), r.err)
	}
	return a.nextFixup(c)
}

// build runs fn on the actor for a request, unless the command ended meanwhile.
func (a *actor) build(ctx context.Context, fn func() error) error {
	return a.call(ctx, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn()
	})
}

// taskImage is the image of the containers of an install: the one that the pull
// resolved, or the spec's.
func (a *actor) taskImage(spec *daemonv1.ServerSpec) string {
	if a.installImage != "" {
		return a.installImage
	}
	return spec.GetInstall().GetImage()
}

// installerRequest prepares everything that an installer has: its script, the
// budget of a writable layer (D69), and its spec in the journal.
func (a *actor) installerRequest(ctx context.Context, c *store.Command, spec *daemonv1.ServerSpec, image string) (r runtime.TaskRequest, err error) {
	var storage ScratchStorage
	var s *Scratch
	if runtime.WritableInstaller(spec.GetInstall()) {
		if s, err = a.scratch(); err != nil {
			return r, err
		}
		// Docker can be slow with this answer, too.
		if storage, err = s.storage(ctx); err != nil {
			return r, err
		}
	}
	err = a.build(ctx, func() error {
		if err := a.hook("before:create_installer", c); err != nil {
			return err
		}
		volume, err := a.volumePath()
		if err != nil {
			return err
		}
		if s != nil {
			if err = a.reserveScratch(c, s, storage); err != nil {
				return err
			}
		}
		if err = a.keepSpec(c, spec, image); err != nil {
			return err
		}
		script, err := a.writeScript(c, spec)
		if err != nil {
			return err
		}
		memory, timezone := a.manager.options.Egg.installer()
		r = InstallerRequest(spec, c.ID, image, volume, script, memory, timezone)
		if storage.Kernel {
			r.ScratchBytes = s.Limit
		}
		return nil
	})
	return r, err
}
