package platform

import (
	"context"
	"log/slog"
	"math"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/link"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
)

// maxPruneLogged bounds what the log says about the images of one prune: the
// lines about kept ones and the names of removed ones.
const maxPruneLogged = 20

// nodeOperator runs the node operations of the panel (link.NodeOperator,
// TASK-0581).
type nodeOperator struct {
	usage  func(context.Context) (docker.DiskUsage, error)
	pruner imagePruner
	bundle *diagnostics
	logger *slog.Logger
}

func (o nodeOperator) DiskUsage(ctx context.Context) (*daemonv1.ReadDockerDiskUsageOutcome, error) {
	u, err := o.usage(ctx)
	if err != nil {
		return nil, err
	}
	return &daemonv1.ReadDockerDiskUsageOutcome{
		ContainersBytes: atLeastZero(u.Containers), ImagesBytes: atLeastZero(u.Images), BuildCacheBytes: atLeastZero(u.BuildCache),
		ImagesTotal: count32(u.ImagesTotal), ImagesActive: count32(u.ImagesActive),
	}, nil
}

// PruneImages is halvod maintenance image-prune for the panel. The contract
// has no place for the images it had to keep, nor for what a prune that failed
// midway removed until then: both are in the node's log only, and with it in
// the diagnostics bundle.
func (o nodeOperator) PruneImages(ctx context.Context, dryRun bool) (*daemonv1.PruneImagesOutcome, error) {
	res, err := o.pruner.run(ctx, dryRun, link.PruneBudget)
	for _, kept := range res.kept[:min(len(res.kept), maxPruneLogged)] {
		o.logger.Warn("unused image not removed", "image", kept)
	}
	log := o.logger.With("dry_run", dryRun, "removed", res.removed, "reclaimed_bytes", res.reclaimed, "kept", len(res.kept))
	if err != nil {
		log.Warn("image prune failed midway", "removed_images", res.images[:min(len(res.images), maxPruneLogged)], "error", err.Error())
		return nil, err
	}
	log.Info("image prune")
	return &daemonv1.PruneImagesOutcome{DryRun: dryRun, ImagesRemoved: count32(res.removed), ReclaimedBytes: atLeastZero(res.reclaimed), Images: res.images}, nil
}

func (o nodeOperator) Diagnostics(ctx context.Context, options *daemonv1.CollectDiagnostics) (string, []string, error) {
	text, redacted := o.bundle.collect(ctx, options)
	return text, redacted, ctx.Err()
}

// atLeastZero converts a size; Docker reports an unknown one as -1.
func atLeastZero(n int64) uint64 { return uint64(max(n, 0)) }

func count32(n int64) uint32 { return uint32(min(max(n, 0), math.MaxUint32)) }
