package server

import (
	"context"

	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/store"
)

// FileServer is what the root registry needs to know about a server
// (SPEC-0003 § 1): whether the node has it, whether it is provisioned (S8:
// a labeled container or a ready volume record), and its quota.
type FileServer struct {
	Known        bool
	Provisioned  bool
	VolumeReady  bool
	VolumeFailed bool
	// DiskBytes and Generation come from the server's journaled spec; 0
	// when the node holds no spec (an M1 server whose journal was pruned).
	// DiskBytes is -1 for unlimited disk (SPEC-0004 D40).
	DiskBytes  int64
	Generation uint64
	// Denylist is the spec's file denylist (SPEC-0014 D36), nil without a
	// spec.
	Denylist []string
}

// FileServer reads a server's record on its actor.
func (m *Manager) FileServer(ctx context.Context, id string) (FileServer, error) {
	m.mu.Lock()
	a := m.actors[id]
	if a != nil {
		a.references++
	}
	m.mu.Unlock()
	if a == nil {
		return FileServer{}, nil
	}
	defer m.releaseActor(a)
	var out FileServer
	err := a.call(ctx, func() error {
		out.Known = a.record.ContainerID != "" || a.record.VolumeReady || len(a.record.Spec) > 0
		out.VolumeReady = a.record.VolumeReady
		out.VolumeFailed = a.volumeFailed || a.restoreBlocked
		out.Provisioned = a.record.ContainerID != "" || a.record.VolumeReady
		if len(a.record.Spec) > 0 {
			if spec, e := a.record.ServerSpec(); e == nil {
				out.DiskBytes = a.record.RestoredDiskLimit(resources.DiskLimit(spec))
				out.Generation = spec.GetGeneration()
				out.Denylist = spec.GetFileDenylist()
			}
		}
		return nil
	})
	return out, err
}

// Commitment is a disk hold that an open command had taken before a
// restart (SPEC-0003 S1, § Setup order). Disk names the admission: "state"
// (state directory) or "log" (install log directory).
type Commitment struct {
	Disk, Key string
	Bytes     uint64
}

// Commitments lists the holds of open commands, so the daemon restores them
// on the shared ledger before any root opens or file write happens; the
// command's resume then resizes its own hold without a new admission.
func Commitments(commands []*store.Command) []Commitment {
	var out []Commitment
	for _, c := range commands {
		if c.Phase == "done" || c.Phase == "" {
			continue
		}
		switch c.Action {
		case "install":
			out = append(out, Commitment{Disk: "state", Key: "install:" + c.ID, Bytes: installHeadroom}, Commitment{Disk: "log", Key: "install-log:" + c.ID, Bytes: logHeadroom})
		case "start":
			if len(c.ConfigPlan) > 0 {
				out = append(out, Commitment{Disk: "state", Key: "staging:" + c.ID, Bytes: uint64(len(c.ConfigPlan)) * stagingPerFile})
			}
		}
	}
	return out
}
