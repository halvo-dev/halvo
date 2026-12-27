package nodelink

import (
	"context"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// BackupsDir applies one BackupsDirUsage as the stream's receive loop does.
func (h *Handler) BackupsDir(ctx context.Context, nodeID string, epoch int64, u *daemonv1.BackupsDirUsage) error {
	return h.backupsDir(ctx, nodeID, epoch, u)
}
