package docker

import (
	"context"
	"log/slog"
	"net"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// Rootless is what a Docker needs that runs as a user without rights
// (SPEC-0017 D15). It cannot pass the private directories of halvod, and it
// cannot write to a cgroup that belongs to root.
type Rootless interface {
	// Stage gives Docker a path of its own for every source. Until done is
	// called, Sweep leaves the paths alone.
	Stage(sources []string) (paths []string, done func(), err error)
	// Restore stages the sources of paths that Stage returned again: they are
	// gone after a restart of the machine.
	Restore(paths []string) (done func(), err error)
	// Source returns the source of a path that Stage returned, and an error for
	// every other path.
	Source(path string) (string, error)
	// Sweep removes the paths that inUse does not name.
	Sweep(inUse func() ([]string, error)) error
	// Dial opens the connection on which one container is started. It fails
	// unless the Docker at its other end puts the container behind the firewall.
	Dial(ctx context.Context) (net.Conn, error)
	// Lend gives the user of Docker the limits of a container's cgroup while fn
	// runs.
	Lend(ctx context.Context, pid int, containerID string, fn func() error) error
}

// binds are the bind mounts of host.
func binds(host *container.HostConfig) []*mount.Mount {
	var out []*mount.Mount
	for i := range host.Mounts {
		if host.Mounts[i].Type == mount.TypeBind {
			out = append(out, &host.Mounts[i])
		}
	}
	return out
}

// create is ContainerCreate with staged bind mounts on a rootless Docker.
func (r *Runtime) create(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	if r.config.Rootless == nil {
		res, err := r.client.ContainerCreate(ctx, options)
		return res, unanswered(err)
	}
	mounts := binds(options.HostConfig)
	sources := make([]string, len(mounts))
	for i, m := range mounts {
		sources[i] = m.Source
	}
	paths, done, err := r.config.Rootless.Stage(sources)
	if err != nil {
		return client.ContainerCreateResult{}, err
	}
	defer done()
	for i, m := range mounts {
		m.Source = paths[i]
	}
	res, err := r.client.ContainerCreate(ctx, options)
	return res, unanswered(err)
}

// restage makes sure that the bind mounts of a container are there before it
// starts. done ends the time in which they may be without one.
func (r *Runtime) restage(ctx context.Context, id string) (done func(), err error) {
	if r.config.Rootless == nil {
		return func() {}, nil
	}
	res, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return nil, unanswered(err)
	}
	var paths []string
	if res.Container.HostConfig != nil {
		for _, m := range binds(res.Container.HostConfig) {
			paths = append(paths, m.Source)
		}
	}
	return r.config.Rootless.Restore(paths)
}

// mountSource is the source that halvod gave for a mount that Docker names: ""
// if a rootless Docker names a path that was not staged.
func (r *Runtime) mountSource(source string) string {
	if r.config.Rootless == nil {
		return source
	}
	source, err := r.config.Rootless.Source(source)
	if err != nil {
		return ""
	}
	return source
}

// start starts a container. On a rootless Docker the request has a client and
// so a connection from Rootless.Dial of its own: a Docker that was restarted
// since its firewall was checked never gets it.
func (r *Runtime) start(ctx context.Context, id string) error {
	c := r.client
	if r.config.Rootless != nil {
		var err error
		c, err = client.New(
			client.WithHost(r.client.DaemonHost()),
			client.WithDialContext(func(ctx context.Context, _, _ string) (net.Conn, error) { return r.config.Rootless.Dial(ctx) }),
			client.WithAPIVersion(r.client.ClientVersion()),
		)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close() }()
	}
	_, err := c.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return unanswered(err)
}

// Sweep removes the staged bind mounts that no container uses any more.
func (r *Runtime) Sweep(ctx context.Context) {
	if r.config.Rootless == nil {
		return
	}
	err := r.config.Rootless.Sweep(func() ([]string, error) {
		res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true})
		if err != nil {
			return nil, err
		}
		var used []string
		for _, c := range res.Items {
			for _, m := range c.Mounts {
				used = append(used, m.Source)
			}
		}
		return used, nil
	})
	if err != nil {
		slog.Warn("the mounts of removed containers stay until the next one is removed", "error", err.Error())
	}
}

// update is ContainerUpdate, which on a rootless Docker needs the limits of the
// sealed cgroup.
func (r *Runtime) update(ctx context.Context, id string, options client.ContainerUpdateOptions) error {
	fn := func() error {
		_, err := r.client.ContainerUpdate(ctx, id, options)
		return err
	}
	if r.config.Rootless == nil {
		return fn()
	}
	pid, fullID, err := r.containerPid(ctx, id)
	if err != nil {
		return err
	}
	if pid == 0 {
		return fn()
	}
	return r.config.Rootless.Lend(ctx, pid, fullID, fn)
}

// Component is the version of a component that Docker names, such as
// rootlesskit; "" if it does not.
func (r *Runtime) Component(ctx context.Context, name string) (string, error) {
	v, err := r.client.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return "", err
	}
	for _, c := range v.Components {
		if c.Name == name {
			return c.Version, nil
		}
	}
	return "", nil
}
