package server

import (
	"context"
	"errors"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Macvlan is the macvlan network mode of SPEC-0013 (implemented by
// network/macvlan.Manager). Nil: every macvlan start is
// macvlan_unavailable (D1, T-P04).
type Macvlan interface {
	// Prepare starts the server's sandbox and installs and verifies its
	// guard (D4, D22); it returns the sandbox ID the container joins.
	Prepare(ctx context.Context, serverID string, n *daemonv1.ServerNetwork) (string, error)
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

// Catalog codes of SPEC-0013 (D1, D6, D28).
const (
	codeMacvlanUnavailable = "macvlan_unavailable"
	codeGuardFailed        = "network_guard_failed"
)

// networkPrefix names the internal stop of a guard quarantine; its exit
// reason is EXIT_REASON_NETWORK_GUARD_FAILED (D6, D32(1)).
const networkPrefix = "internal-stop:network:"

// networkTimeout bounds the sandbox setup and verification of one start.
const networkTimeout = 45 * time.Second

func guardCode(err error) string {
	if code := runtime.Code(err); code == codeMacvlanUnavailable || code == codeGuardFailed {
		return code
	}
	return codeGuardFailed
}

// prepareNetwork is the sandbox part of a macvlan start: guard verified
// before the server container exists (D4, D22).
func (a *actor) prepareNetwork() error {
	m := a.manager.options.Macvlan
	if m == nil {
		return runtime.Failure(codeMacvlanUnavailable)
	}
	ctx, cancel := context.WithTimeout(a.ctx(), networkTimeout)
	defer cancel()
	id, err := m.Prepare(ctx, a.record.ID, a.spec.GetNetwork())
	if err != nil {
		a.manager.options.Logger.Warn("macvlan sandbox not prepared", "server_id", a.record.ID, "error", err.Error())
		return runtime.Failure(guardCode(err))
	}
	a.sandbox = id
	return nil
}

// networkCreated is D22 between create and start: the container joins the
// guarded sandbox and the sandbox's netns is unchanged.
func (a *actor) networkCreated(c *runtime.Container) error {
	m := a.manager.options.Macvlan
	if m == nil || a.sandbox == "" {
		return runtime.Failure(codeGuardFailed)
	}
	ctx, cancel := context.WithTimeout(a.ctx(), networkTimeout)
	defer cancel()
	if err := m.Created(ctx, a.record.ID, c.NetworkContainer); err != nil {
		a.manager.options.Logger.Error("macvlan server container does not join its guarded sandbox", "server_id", a.record.ID, "error", err.Error())
		return runtime.Failure(codeGuardFailed)
	}
	return nil
}

// networkStarted is D22 after the start: the server process's netns is the
// guarded one; otherwise the caller kills it.
func (a *actor) networkStarted(c *runtime.Container) error {
	m := a.manager.options.Macvlan
	if m == nil || a.sandbox == "" || c.NetworkContainer != a.sandbox || c.Pid <= 1 {
		return runtime.Failure(codeGuardFailed)
	}
	ctx, cancel := context.WithTimeout(a.ctx(), networkTimeout)
	defer cancel()
	if err := m.Confirm(ctx, a.record.ID, c.Pid); err != nil {
		a.manager.options.Logger.Error("macvlan server process is not in its guarded netns; killing it", "server_id", a.record.ID, "error", err.Error())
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

// releaseNetwork removes the sandbox after the server container (D7).
func (a *actor) releaseNetwork() {
	if m := a.manager.options.Macvlan; m != nil {
		m.Release(a.record.ID)
	}
	a.sandbox = ""
}

// reattachNetwork is D7 at resume, before the server is reported up: a
// running container in a sandbox netns is re-verified; on failure it is
// killed (bounded) and the caller reports network_guard_failed.
func (a *actor) reattachNetwork(observed *runtime.Container) (*runtime.Container, error) {
	if observed == nil || !observed.Running || observed.NetworkContainer == "" {
		return observed, nil
	}
	m := a.manager.options.Macvlan
	err := errors.New("no macvlan support")
	if m != nil {
		ctx, cancel := context.WithTimeout(a.ctx(), networkTimeout)
		err = m.Reattach(ctx, a.record.ID, a.spec.GetNetwork(), observed.NetworkContainer, observed.Pid)
		cancel()
	}
	if err == nil {
		a.sandbox = observed.NetworkContainer
		return observed, nil
	}
	a.manager.options.Logger.Error("macvlan guard not verified after a daemon restart; killing the server", "server_id", a.record.ID, "error", err.Error())
	a.guardFailed = true
	ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
	defer cancel()
	if kerr := a.manager.options.Runtime.Kill(ctx, observed.ID); kerr != nil {
		return nil, kerr
	}
	if _, werr := a.manager.options.Runtime.Wait(ctx, observed.ID); werr != nil {
		return nil, werr
	}
	return a.observe()
}

// networkQuarantine is D6/D8 for one server: open starts in their
// pre-phases fail network_guard_failed and a running server is stopped
// with its stop method and kill deadline; the exit reports
// EXIT_REASON_NETWORK_GUARD_FAILED.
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
	if a.record.State == daemonv1.ServerState_SERVER_STATE_STOPPING {
		return nil
	}
	stop := &store.Command{ID: networkPrefix + a.record.ID + "-" + time.Now().UTC().Format("20060102T150405.000000000"), ServerID: a.record.ID, Action: "stop", Phase: "accepted", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Duration(a.spec.GetStopTimeoutSeconds())*time.Second + stopGrace)}
	if err := a.commit([]*store.Command{stop}, nil); err != nil {
		return err
	}
	a.pending = append(a.pending, stop)
	return a.stop(stop, false)
}

// QuarantineNetwork stops one macvlan server whose guard failed (D6, D8;
// the macvlan manager's callback). It never blocks.
func (m *Manager) QuarantineNetwork(serverID string) {
	m.mu.Lock()
	a := m.actors[serverID]
	m.mu.Unlock()
	if a == nil {
		return
	}
	select {
	case a.networkCh <- struct{}{}:
	default:
	}
}
