package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// chownSettingsTimeout bounds the local read of the node settings.
const chownSettingsTimeout = 5 * time.Second

// chownOnStart reports NodeSettings.chown_on_start (F2-ER-12, contract
// default false). Only the stored, validated node settings decide it.
func (a *actor) chownOnStart() (bool, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), chownSettingsTimeout)
	defer cancel()
	settings, err := a.manager.options.Store.NodeSettings(ctx)
	if err != nil {
		return false, err
	}
	return settings.GetChownOnStart(), nil
}

// chownStart repairs the ownership of the stopped server's root before its
// container starts, through the confined fs operation (fs.RepairOwnership:
// the root's owner is the container user's mapped host IDs, no link is
// followed, no mount entered). It never fails the start: the pass is
// bounded by the root's scan budget and by half of the configuring step's
// remaining time, so config planning keeps the rest. The bound is
// cooperative (checked between entries and before every change); a
// filesystem call in progress is not interrupted. A limit,
// timeout or failure, and every entry left untouched (symlinks, hard links,
// mounts, special files, raced swaps), is logged as one warning naming the
// server. It runs in the configuring step's goroutine, so it takes the
// server ID and the logger instead of reading the actor.
func chownStart(ctx context.Context, logger *slog.Logger, id string, root *fs.Root) {
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	report, err := root.RepairOwnership(ctx, fs.OwnershipLimits{})
	logChown(logger, id, report, err)
}

// logChown logs one chown-on-start pass: a warning when it stopped early or
// left entries unrepaired, otherwise an info line when something changed.
// fs errors carry only a sanitized cause, never a host path.
func logChown(logger *slog.Logger, id string, report fs.OwnershipReport, err error) {
	cause := ""
	if err != nil {
		cause = err.Error()
	}
	switch {
	case err != nil || report.Untouched() > 0:
		logger.Warn("chown on start incomplete", "server_id", id, "entries", report.Entries, "changed", report.Changed,
			"symlinks", report.Symlinks, "hardlinks", report.Hardlinks, "mounts", report.Mounts, "special", report.Special,
			"raced", report.Raced, "deep", report.Deep, "failed", report.Failed, "error", cause)
	case report.Changed > 0:
		logger.Info("chown on start repaired ownership", "server_id", id, "entries", report.Entries, "changed", report.Changed)
	}
}
