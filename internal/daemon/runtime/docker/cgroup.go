package docker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime/cgroup"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The cgroup of a container belongs to root, and the container only reads it:
// a JVM finds its memory limit there.

const (
	// sealTimeout bounds the work on the cgroup of a container that starts.
	sealTimeout = 5 * time.Second
	// sealRunningTimeout bounds it for one that runs already. Nothing waits for
	// that, and what is left is up to the next call.
	sealRunningTimeout = time.Minute
	// maxSeals bounds the containers that are worked on at the same time.
	maxSeals = 4
)

// readonlyPaths are Docker's default read-only paths of a container and its
// cgroup. The list replaces Docker's own, so it has to contain that one;
// TestRootContainerDefaultPaths compares them.
func readonlyPaths() []string {
	return []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger", cgroup.Root}
}

// sealStarted takes the cgroup of a container that was just started. It fails
// only if there are cgroups below it that cannot be removed; the container is
// removed then. Anything else is logged once per daemon start, and halvod
// doctor shows it: the read-only mount does not depend on it.
func (r *Runtime) sealStarted(ctx context.Context, id string) error {
	err := r.seal(ctx, id, sealTimeout)
	if err == nil {
		return nil
	}
	if !errors.Is(err, cgroup.ErrOccupied) {
		r.leaveSeal()
		r.sealFailed(id, err)
		return nil
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, rerr := r.client.ContainerRemove(cleanup, id, client.ContainerRemoveOptions{Force: true}); rerr != nil && !isNotFound(rerr) {
		err = errors.Join(err, rerr)
	}
	return err
}

func (r *Runtime) sealFailed(id string, err error) {
	if errors.Is(err, context.Canceled) {
		return // the daemon stops; the next one starts with SealRunning
	}
	r.sealWarning.Do(func() {
		slog.Warn("the cgroup of a container does not belong to root; see halvod doctor (logged once)", "container_id", id, "error", err.Error())
	})
}

// leaveSeal asks for another round of SealRunning.
func (r *Runtime) leaveSeal() {
	select {
	case r.sealLeft <- struct{}{}:
	default: // one is waiting already
	}
}

// SealLeft receives a value after a start that left the cgroup of its container
// as it is, or that ended before Docker answered: SealRunning has to be called
// again.
func (r *Runtime) SealLeft() <-chan struct{} { return r.sealLeft }

func (r *Runtime) seal(ctx context.Context, id string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pid, fullID, err := r.containerPid(ctx, id)
	if err != nil || pid == 0 {
		return err
	}
	return r.sealCgroup(ctx, pid, fullID)
}

// containerPid is the first process of a container, 0 if it does not run.
func (r *Runtime) containerPid(ctx context.Context, id string) (pid int, fullID string, err error) {
	res, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if isNotFound(err) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	if s := res.Container.State; s == nil || !s.Running {
		return 0, "", nil
	}
	return res.Container.State.Pid, res.Container.ID, nil
}

// OwnRunning is the part of SealRunning that takes the same short time for every
// container: it removes no cgroup. It returns an error if SealRunning has
// something to do, which then logs it.
func (r *Runtime) OwnRunning(ctx context.Context) error {
	return r.eachRunning(ctx, func(ctx context.Context, id string) error {
		pid, fullID, err := r.containerPid(ctx, id)
		if err != nil || pid == 0 {
			return err
		}
		return r.ownCgroup(ctx, pid, fullID)
	})
}

// SealRunning takes the cgroups of all running containers of Halvo. It returns
// an error if one is left.
func (r *Runtime) SealRunning(ctx context.Context) error {
	err := r.eachRunning(ctx, func(ctx context.Context, id string) error { return r.seal(ctx, id, sealRunningTimeout) })
	if err != nil {
		r.sealFailed("", err)
	}
	return err
}

// Unsealed counts the running containers of Halvo whose cgroup does not belong
// to root, and changes nothing.
func (r *Runtime) Unsealed(ctx context.Context) (int, error) {
	var mu sync.Mutex
	n := 0
	err := r.eachRunning(ctx, func(ctx context.Context, id string) error {
		pid, fullID, err := r.containerPid(ctx, id)
		if err != nil || pid == 0 {
			return err
		}
		sealed, err := cgroup.Sealed(ctx, pid, fullID)
		if err == nil && !sealed {
			mu.Lock()
			n++
			mu.Unlock()
		}
		return err
	})
	return n, err
}

// created reports whether a container is one that this daemon creates: its name
// and its label have to fit.
func created(c container.Summary) bool {
	server, sandbox := c.Labels["halvo.server_id"], c.Labels["halvo.netns_for"]
	return slices.ContainsFunc(c.Names, func(name string) bool {
		name = strings.TrimPrefix(name, "/")
		return ids.Valid(ids.Server, server) && name == "halvo-"+server ||
			ids.Valid(ids.Server, sandbox) && name == macvlan.SandboxPrefix+sandbox ||
			c.Labels["halvo.task"] == "true" && validTaskName(name)
	})
}

// eachRunning calls do for the running servers, installers, fixups and network
// sandboxes, a few at a time, and joins the errors.
func (r *Runtime) eachRunning(ctx context.Context, do func(ctx context.Context, id string) error) error {
	seen := map[string]bool{}
	for _, label := range []string{"halvo.server_id", "halvo.task", "halvo.netns_for"} {
		res, err := r.client.ContainerList(ctx, client.ContainerListOptions{Filters: client.Filters{}.Add("label", label)})
		if err != nil {
			return err
		}
		for _, c := range res.Items {
			if created(c) {
				seen[c.ID] = true
			}
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	slots := make(chan struct{}, maxSeals)
	for id := range seen {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := do(ctx, id); err != nil {
				mu.Lock()
				defer mu.Unlock()
				errs = append(errs, fmt.Errorf("container %s: %w", id, err))
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
