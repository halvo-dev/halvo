package server

import (
	"context"
	"slices"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/mounttarget"
)

// Mounter stages the SPEC-0011 admin mounts of a server start (the mounts
// package): Prepare re-validates every ServerSpec.mounts entry and returns
// the staged binds and the refused entries; Release unmounts the staging
// points once the container stopped or was removed (D31).
type Mounter interface {
	// Resolve returns where the targets end up in a container of the image
	// that open opens, by mount ID (SPEC-0017 D6).
	Resolve(ctx context.Context, serverID string, mounts []*daemonv1.Mount, open func(context.Context) (runtime.ImageView, error)) (map[string]string, error)
	// DataTargets returns the places below the data directory that Prepare
	// will ask ready for: none unless the node allows them.
	DataTargets(mounts []*daemonv1.Mount, at map[string]string) []string
	Prepare(serverID string, mounts []*daemonv1.Mount, at map[string]string, ready func(place string) bool) ([]runtime.Mount, []*daemonv1.SkippedMount)
	Release(serverID string) error
	// Verify returns the staged binds the started container (pid) does not
	// see at their targets (dockerd in another mount namespace), and those of
	// the mounts staged that are not among its binds.
	Verify(serverID string, pid int, staged []string, binds []runtime.Mount) []*daemonv1.SkippedMount
}

// prepareMounts stages the mounts of the container about to be created and
// returns the binds and the skipped ones for the StartOutcome (D19). A
// missing stager skips every mount (no --mount-root, D16).
func (a *actor) prepareMounts(points *mountPoints) ([]runtime.Mount, []store.SkippedMount) {
	specs := a.spec.GetMounts()
	var binds []runtime.Mount
	var skipped []*daemonv1.SkippedMount
	if m := a.manager.options.Mounts; m != nil {
		binds, skipped = m.Prepare(a.record.ID, specs, points.at, points.ready)
	} else {
		for _, s := range specs {
			skipped = append(skipped, &daemonv1.SkippedMount{MountId: s.GetMountId(), Reason: "mount_invalid"})
		}
	}
	var out []store.SkippedMount
	for _, s := range skipped {
		out = append(out, store.SkippedMount{MountID: s.GetMountId(), Reason: s.GetReason()})
	}
	return binds, out
}

// skippedMounts is the list for the panel; it is as long as the mounts of the
// spec at most.
func skippedMounts(list []store.SkippedMount) []*daemonv1.SkippedMount {
	var out []*daemonv1.SkippedMount
	for _, m := range list {
		out = append(out, &daemonv1.SkippedMount{MountId: m.MountID, Reason: m.Reason})
	}
	return out
}

// releaseMounts drops the server's staging mounts; a failure is logged and
// retried by the next Prepare or the daemon start's reconciliation.
func (a *actor) releaseMounts() {
	if m := a.manager.options.Mounts; m != nil {
		if err := m.Release(a.record.ID); err != nil {
			a.manager.options.Logger.Warn("staging mounts not released", "server_id", a.record.ID, "error", err.Error())
		}
	}
}

// verifyMounts checks the started container's binds (review L6): a mount
// dockerd did not see is added to the record's skipped mounts, which the
// next phase commit journals for the StartOutcome.
func (a *actor) verifyMounts(observed *runtime.Container) {
	m := a.manager.options.Mounts
	if m == nil || observed == nil {
		return
	}
	var staged []string
	for _, s := range a.spec.GetMounts() {
		if !slices.ContainsFunc(a.record.SkippedMounts, func(m store.SkippedMount) bool { return m.MountID == s.GetMountId() }) {
			staged = append(staged, s.GetMountId())
		}
	}
	if len(staged) == 0 && len(observed.Mounts) == 0 {
		return
	}
	for _, s := range m.Verify(a.record.ID, observed.Pid, staged, observed.Mounts) {
		a.record.SkippedMounts = append(a.record.SkippedMounts, store.SkippedMount{MountID: s.GetMountId(), Reason: s.GetReason()})
	}
}

// reportSkippedMounts names in the console what the start left out. A path that
// the panel should not have sent is not printed; its mount ID was checked.
func (a *actor) reportSkippedMounts() {
	for _, s := range a.record.SkippedMounts {
		name := s.MountID
		for _, m := range a.spec.GetMounts() {
			if m.GetMountId() == s.MountID && mounttarget.ValidPath(m.GetTargetPath()) {
				name = m.GetTargetPath()
			}
		}
		a.pipeline.DaemonLine("[halvo] mount " + name + " skipped: " + s.Reason)
	}
}
