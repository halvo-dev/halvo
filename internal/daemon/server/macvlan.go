package server

import (
	"context"
	"errors"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Macvlan is the macvlan network mode of SPEC-0013 and the operator's networks
// of SPEC-0017 D4 (implemented by network/macvlan.Manager). Nil: every such
// start is macvlan_unavailable or network_mode_unavailable (D1, T-P04).
type Macvlan interface {
	// Prepare starts the server's sandbox and installs and verifies its
	// guard (D4, D22); it returns the sandbox ID the container joins. ports are
	// published on a bridge of the operator.
	Prepare(ctx context.Context, serverID string, n *daemonv1.ServerNetwork, ports []runtime.PortBinding) (string, error)
	// Created checks the created container against the guarded sandbox.
	Created(ctx context.Context, serverID, networkContainer string) error
	// Confirm checks the started server process's netns (D22).
	Confirm(ctx context.Context, serverID string, pid int) error
	// Reattach re-verifies a running server after a daemon restart (D7);
	// n is the server's current spec network (review F10).
	Reattach(ctx context.Context, serverID string, n *daemonv1.ServerNetwork, networkContainer string, pid int) error
	// Release removes the sandbox once the server container is gone.
	Release(serverID string)
}

// HostNetwork is the network mode HOST of SPEC-0017 D3 (implemented by
// network/hostnet.Manager). Nil: every such start is network_mode_unavailable.
type HostNetwork interface {
	// Prepare loads and verifies the guard of the server for its allocations;
	// it returns what the container needs to run behind it.
	Prepare(ctx context.Context, serverID string, ports []runtime.PortBinding) (*runtime.HostNetwork, error)
	// Created checks that the created container is in the guarded slice.
	Created(ctx context.Context, serverID, slice string) error
	// Confirm checks that the started process is.
	Confirm(ctx context.Context, serverID string, pid int) error
	// Reattach verifies a running server after a daemon restart, with the
	// ports it was started with.
	Reattach(ctx context.Context, serverID string, ports []runtime.PortBinding, slice string, pid int) error
	// Release removes the guard once the server container is gone.
	Release(serverID string)
}

// Catalog codes of SPEC-0013 (D1, D6, D28) and SPEC-0017 (D3, D4).
const (
	codeMacvlanUnavailable = "macvlan_unavailable"
	codeModeUnavailable    = "network_mode_unavailable"
	codeGuardFailed        = "network_guard_failed"
)

// networkPrefix names the internal stop of a guard quarantine; its exit
// reason is EXIT_REASON_NETWORK_GUARD_FAILED (D6, D32(1)).
const networkPrefix = "internal-stop:network:"

// networkTimeout bounds the sandbox setup and verification of one start.
const networkTimeout = 45 * time.Second

func guardCode(err error) string {
	switch code := runtime.Code(err); code {
	case codeMacvlanUnavailable, codeModeUnavailable, codeGuardFailed, "allocation_in_use", string(network.ErrAllocationUnavailable):
		return code
	}
	return codeGuardFailed
}

// guarded reports that the server has a guard of its own, not the one of the
// Halvo bridge.
func (a *actor) guarded() bool { return a.sandbox != "" || a.hostNetwork != nil }

// prepareNetwork puts the guard of a server that is not on the Halvo bridge in
// place and verifies it, before its container exists (D4, D22; SPEC-0017 D3,
// D4). ports are the validated allocations of the server.
func (a *actor) prepareNetwork(ports []runtime.PortBinding) error {
	o := a.manager.options
	ctx, cancel := context.WithTimeout(a.ctx(), networkTimeout)
	defer cancel()
	var err error
	switch {
	case runtime.IsHost(a.spec):
		if o.HostNetwork == nil {
			return runtime.Failure(codeModeUnavailable)
		}
		a.hostNetwork, err = o.HostNetwork.Prepare(ctx, a.record.ID, ports)
	case o.Macvlan == nil && runtime.IsCustom(a.spec):
		return runtime.Failure(codeModeUnavailable)
	case o.Macvlan == nil:
		return runtime.Failure(codeMacvlanUnavailable)
	default:
		a.sandbox, err = o.Macvlan.Prepare(ctx, a.record.ID, a.spec.GetNetwork(), ports)
	}
	if err != nil {
		o.Logger.Warn("the network of the server is not prepared", "server_id", a.record.ID, "error", err.Error())
		return runtime.Failure(guardCode(err))
	}
	if !a.guarded() {
		return runtime.Failure(codeGuardFailed)
	}
	a.guardedPorts = ports
	return nil
}

// networkCreated is D22 between create and start: the container joins the
// guarded sandbox, whose netns is unchanged, or is in the guarded slice.
func (a *actor) networkCreated(c *runtime.Container) error {
	o := a.manager.options
	ctx, cancel := context.WithTimeout(a.ctx(), networkTimeout)
	defer cancel()
	err := errors.New("another network than the prepared one")
	switch {
	case a.hostNetwork != nil && o.HostNetwork != nil && c.HostNetwork:
		err = o.HostNetwork.Created(ctx, a.record.ID, c.CgroupParent)
	case a.sandbox != "" && o.Macvlan != nil && !c.HostNetwork:
		err = o.Macvlan.Created(ctx, a.record.ID, c.NetworkContainer)
	}
	if err != nil {
		o.Logger.Error("the server container is not behind its guard", "server_id", a.record.ID, "error", err.Error())
		return runtime.Failure(codeGuardFailed)
	}
	return nil
}

// networkStarted is D22 after the start: the server process is in the guarded
// netns or slice; otherwise the caller kills it.
func (a *actor) networkStarted(c *runtime.Container) error {
	o := a.manager.options
	ctx, cancel := context.WithTimeout(a.ctx(), networkTimeout)
	defer cancel()
	err := errors.New("another network than the prepared one")
	switch {
	case c.Pid <= 1:
		err = errors.New("no process")
	case a.hostNetwork != nil && o.HostNetwork != nil && c.HostNetwork && c.CgroupParent == a.hostNetwork.Slice:
		err = o.HostNetwork.Confirm(ctx, a.record.ID, c.Pid)
	case a.sandbox != "" && o.Macvlan != nil && c.NetworkContainer == a.sandbox:
		err = o.Macvlan.Confirm(ctx, a.record.ID, c.Pid)
	}
	if err != nil {
		o.Logger.Error("the server process is not behind its guard; killing it", "server_id", a.record.ID, "error", err.Error())
		return runtime.Failure(codeGuardFailed)
	}
	return nil
}

// killUnguarded is D22's "kill on mismatch": the started process is killed
// and waited for (bounded), then removed with its sandbox; the server is
// journaled offline and the start fails with network_guard_failed.
func (a *actor) killUnguarded(c *store.Command, fresh bool, id string, attachment runtime.Attachment) error {
	_ = attachment.Close()
	a.attachment = nil
	ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
	_ = a.manager.options.Runtime.Kill(ctx, id)
	_, _ = a.manager.options.Runtime.Wait(ctx, id)
	cancel()
	return a.startRefused(c, fresh, codeGuardFailed)
}

// releaseNetwork removes the sandbox and the guard after the server container
// (D7).
func (a *actor) releaseNetwork() {
	if m := a.manager.options.Macvlan; m != nil {
		m.Release(a.record.ID)
	}
	if h := a.manager.options.HostNetwork; h != nil {
		h.Release(a.record.ID)
	}
	a.sandbox, a.hostNetwork, a.guardedPorts = "", nil, nil
}

// reattachNetwork is D7 at resume, before the server is reported up: a
// running container that is not on the Halvo bridge is re-verified, by the
// network it has and not by the one its spec asks for now; on failure it is
// killed (bounded) and the caller reports network_guard_failed.
func (a *actor) reattachNetwork(observed *runtime.Container) (*runtime.Container, error) {
	if observed == nil || !observed.Running || observed.NetworkContainer == "" && !observed.HostNetwork {
		return observed, nil
	}
	o := a.manager.options
	err := errors.New("the daemon does not support the network of the container")
	ctx, cancel := context.WithTimeout(a.ctx(), networkTimeout)
	defer cancel()
	switch {
	case observed.HostNetwork && o.HostNetwork != nil:
		var ports []runtime.PortBinding
		if ports, err = runtime.ValidateBindings(protoBindings(a.record.Ports), nil, true); err == nil {
			err = o.HostNetwork.Reattach(ctx, a.record.ID, ports, observed.CgroupParent, observed.Pid)
		}
		if err == nil {
			a.hostNetwork = &runtime.HostNetwork{Slice: observed.CgroupParent}
			return observed, nil
		}
	case !observed.HostNetwork && o.Macvlan != nil:
		if err = o.Macvlan.Reattach(ctx, a.record.ID, a.spec.GetNetwork(), observed.NetworkContainer, observed.Pid); err == nil {
			a.sandbox = observed.NetworkContainer
			return observed, nil
		}
	}
	o.Logger.Error("guard not verified after a daemon restart; killing the server", "server_id", a.record.ID, "error", err.Error())
	a.guardFailed = true
	kctx, stop := context.WithTimeout(a.ctx(), containerWriteTimeout)
	defer stop()
	if kerr := o.Runtime.Kill(kctx, observed.ID); kerr != nil {
		return nil, kerr
	}
	if _, werr := o.Runtime.Wait(kctx, observed.ID); werr != nil {
		return nil, werr
	}
	return a.observe()
}

// networkQuarantine is D6/D8 for one server: open starts in their
// pre-phases fail network_guard_failed and a running server is stopped
// (safetyStop); the exit reports EXIT_REASON_NETWORK_GUARD_FAILED.
func (a *actor) networkQuarantine() error {
	for _, c := range a.open("start") {
		if prePhases[c.Phase] {
			a.cancelWork(c.ID)
			if err := a.finishStart(c, codeGuardFailed); err != nil {
				return err
			}
		}
	}
	if a.spec == nil || a.record.State == daemonv1.ServerState_SERVER_STATE_OFFLINE || a.record.State == daemonv1.ServerState_SERVER_STATE_UNSPECIFIED {
		a.releaseNetwork()
		return nil
	}
	// Review F12: the exit reports the guard even when a user stop or kill
	// is already open (exitReason checks guardFailed first).
	a.guardFailed = true
	if a.networkOpen.Swap(false) {
		return a.stopWithin(networkPrefix, 0)
	}
	return a.safetyStop(networkPrefix)
}

// QuarantineNetwork stops one server whose guard failed (D6, D8; the callback
// of the macvlan manager). It never blocks.
func (m *Manager) QuarantineNetwork(serverID string) { m.QuarantineHostNetwork(serverID, true) }

// QuarantineHostNetwork is the same for the host network manager. A server that
// could not be cut off from the network gets no time to end: until then, no rule
// may guard the node from it.
func (m *Manager) QuarantineHostNetwork(serverID string, cutOff bool) {
	m.mu.Lock()
	a := m.actors[serverID]
	m.mu.Unlock()
	if a == nil {
		return
	}
	if !cutOff {
		a.networkOpen.Store(true)
	}
	select {
	case a.networkCh <- struct{}{}:
	default:
	}
}
