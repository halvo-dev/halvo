package platform

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"strconv"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/roots"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
)

// listenPort is the port of --listen (SystemInfo.api_port, SPEC-0005 D3);
// 0 when it cannot be read.
func listenPort(listen string) uint16 {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return 0
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return 0
	}
	return uint16(p)
}

// ownPorts are the daemon's API and SFTP ports, never published (D12).
func ownPorts(api, sftp uint16) []uint16 {
	var out []uint16
	for _, p := range []uint16{api, sftp} {
		if p != 0 {
			out = append(out, p)
		}
	}
	return out
}

// egressRecorder persists the firewall state after every egress change, so
// the next start compares against the table that includes the egress chain
// (D48).
type egressRecorder struct {
	guard *network.Guard
}

func (e egressRecorder) SetEgress(serverID string, container, egress netip.Addr) error {
	if err := e.guard.SetEgress(serverID, container, egress); err != nil {
		return err
	}
	return nil
}

func (e egressRecorder) ClearEgress(serverID string) error {
	err := e.guard.ClearEgress(serverID)
	return err
}

// deriveEgress records the egress rules of the running containers before
// guard.Start (SPEC-0005 D48: the set is derived from the running plan); a
// container without its bridge address gets no rule and is handled by the
// actor's resume.
func deriveEgress(ctx context.Context, db *store.Store, rt runtime.Addresser, guard *network.Guard, logger *slog.Logger) {
	servers, err := db.Servers(ctx)
	if err != nil {
		return
	}
	for _, s := range servers {
		if s.ContainerID == "" || (s.State != daemonv1.ServerState_SERVER_STATE_RUNNING && s.State != daemonv1.ServerState_SERVER_STATE_STARTING && s.State != daemonv1.ServerState_SERVER_STATE_STOPPING) {
			continue
		}
		spec, e := s.ServerSpec()
		if e != nil || spec.GetEgressIp() == "" {
			continue
		}
		egress, ok := runtime.EgressAddr(spec.GetEgressIp())
		if !ok || !egress.IsValid() {
			continue
		}
		v4, v6, e := rt.BridgeAddrs(ctx, s.ContainerID)
		if e != nil {
			continue
		}
		container := v4
		if egress.Is6() {
			container = v6
		}
		if !container.IsValid() {
			continue
		}
		if e = guard.SetEgress(s.ID, container, egress); e != nil {
			logger.Warn("egress rule of a running server not derived", "server_id", s.ID, "error", e.Error())
		}
	}
}

// fenceDeleted fences every server with a deletion record (any phase)
// before the API starts: its sessions fail every check, its root refuses
// acquisitions and its file operations are refused (S-03, D47, D63).
func fenceDeleted(ctx context.Context, m *server.Manager, a *revocation.Authority, ops *fileops.Manager, r *roots.Registry) error {
	deleted, err := m.Deleted(ctx)
	if err != nil {
		return err
	}
	for _, id := range deleted {
		a.CloseServer(id)
		if err = ops.CancelServer(ctx, id); err != nil {
			return err
		}
		if err = r.Retire(ctx, id); err != nil {
			return err
		}
	}
	return nil
}
