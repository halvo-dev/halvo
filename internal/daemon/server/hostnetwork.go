package server

import (
	"context"
	"net/netip"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// portPrefix names the internal stop of a server in network mode HOST that
// holds a port one of the daemon's listeners needs; its exit reason is
// EXIT_REASON_PORT_CONFLICT (SPEC-0017 D3).
const portPrefix = "internal-stop:port:"

// StopForPort stops a server that holds a port the daemon needs, and locks it
// like a server that keeps crashing: only a person starts it again. It is a
// safety stop, and returns when the stop is accepted.
func (m *Manager) StopForPort(ctx context.Context, id string) error {
	return m.InternalStop(ctx, id, portPrefix)
}

// lockPortConflict locks the server after a stop for a port conflict. The
// caller commits the record.
func (a *actor) lockPortConflict(reason daemonv1.ExitReason, code int32) {
	if reason != daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT {
		return
	}
	a.record.Crash = &store.Crash{At: time.Now(), ExitCode: code, Decision: activity.DecisionCrashLocked, Locked: true}
	a.pipeline.DaemonLine("[halvo] stopped: this server held a port that Halvo needs on this node. Change its ports, then start it again")
}

// Allocations are the ports of all servers of the node: those of their specs,
// and those that running containers still hold from an earlier one.
func Allocations(ctx context.Context, db *store.Store) ([]netip.AddrPort, error) {
	servers, err := db.Servers(ctx)
	if err != nil {
		return nil, err
	}
	var out []netip.AddrPort
	add := func(ports []*daemonv1.PortBinding) {
		// What the start of the server refuses opens nothing here.
		valid, err := runtime.ValidateBindings(ports, nil, true)
		if err != nil {
			return
		}
		for _, p := range valid {
			out = append(out, netip.AddrPortFrom(p.HostIP, p.HostPort))
		}
	}
	for _, s := range servers {
		if len(s.Spec) == 0 {
			continue
		}
		spec, err := s.ServerSpec()
		if err != nil {
			return nil, err
		}
		add(spec.GetPorts())
		if holdsPorts(s) {
			add(protoBindings(s.Ports))
		}
	}
	return out, nil
}
