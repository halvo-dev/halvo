package nodelink

import (
	"context"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// BackupsDir applies one BackupsDirUsage as the stream's receive loop does.
func (h *Handler) BackupsDir(ctx context.Context, nodeID string, epoch int64, u *daemonv1.BackupsDirUsage) error {
	return h.backupsDir(ctx, nodeID, epoch, u)
}

// WaitForSlots makes the calls of nodes wait for as long as d for a slot.
func (h *Handler) WaitForSlots(d time.Duration) { h.preauth.wait = d }

// WaitingCalls are the calls that wait for a slot, those on connections that a
// node has used and all others.
func (h *Handler) WaitingCalls() (known, others int) {
	h.preauth.mu.Lock()
	defer h.preauth.mu.Unlock()
	for _, l := range h.preauth.lines {
		known, others = known+len(l.known), others+len(l.others)
	}
	return known, others
}
