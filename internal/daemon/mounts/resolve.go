package mounts

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/mounttarget"
)

// The target of a mount is a path in the container, and runc follows every
// symlink that the image has on the way to it. So the rules for a target hold
// for the place where it ends up: Resolve finds that place in the image before
// the container exists, Prepare applies the rules to it, and Docker gets it
// instead of the target as configured (SPEC-0017 D6).

// Resolve returns for each mount that passes the rules for its configured
// target where that target ends up in a container of the image, by mount ID. A
// target without such a place is missing in the result. open is called when
// there is something to look up. An error says that the image could not be
// looked at, which says nothing about a mount.
func (s *Stager) Resolve(ctx context.Context, serverID string, specs []*daemonv1.Mount, open func(context.Context) (runtime.ImageView, error)) (map[string]string, error) {
	if s == nil {
		return nil, nil
	}
	var wanted []*daemonv1.Mount
	reasons := s.refusals(specs)
	for i, m := range specs {
		if reasons[i] == nil {
			wanted = append(wanted, m)
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	view, err := open(ctx)
	if err != nil {
		return nil, err
	}
	defer view.Close(ctx)
	// The server's own files are mounted over what the image has below the data
	// directory.
	w := &runtime.ImageWalk{View: view, Covered: []string{mounttarget.DataDir}}
	out := map[string]string{}
	for _, m := range wanted {
		at, dir, err := w.Follow(ctx, m.GetTargetPath())
		if err == nil && !dir {
			err = fmt.Errorf("%w: it is no directory", runtime.ErrUnresolved)
		}
		if errors.Is(err, runtime.ErrUnresolved) {
			s.unresolved(serverID, m, err)
			continue
		}
		if err != nil {
			return nil, err
		}
		if at != m.GetTargetPath() {
			s.cfg.Logger.Info("the image leads a mount target to another path", "server_id", serverID, "mount_id", m.GetMountId(), "path", at)
		}
		out[m.GetMountId()] = at
	}
	for {
		taken, err := s.taken(ctx, serverID, w, wanted, out)
		if errors.Is(err, runtime.ErrUnresolved) {
			s.cfg.Logger.Warn("no mount for this image", "server_id", serverID, "detail", err.Error())
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !taken {
			return out, nil
		}
	}
}

// taken removes the places from out that touch one to which the image leads a
// path of the daemon, and reports whether there was one. A mount of the admin
// can itself be on the way to such a place, so the paths are followed with the
// mounts in place. Without a removed one they can lead on, into another mount:
// the caller asks again.
func (s *Stager) taken(ctx context.Context, serverID string, w *runtime.ImageWalk, wanted []*daemonv1.Mount, out map[string]string) (bool, error) {
	w.Covered = append([]string{mounttarget.DataDir}, slices.Collect(maps.Values(out))...)
	before := len(out)
	for _, own := range mounttarget.Reserved() {
		at, _, err := w.Follow(ctx, own)
		if err == nil && at == "/" {
			err = fmt.Errorf("%w: the image leads it to /", runtime.ErrUnresolved)
		}
		if err != nil {
			return false, fmt.Errorf("%s: %w", own, err)
		}
		if at == own {
			continue // the rules for a target cover it
		}
		for _, m := range wanted {
			if place, ok := out[m.GetMountId()]; ok && mounttarget.Overlap(place, at) {
				s.unresolved(serverID, m, fmt.Errorf("%w: the image leads %s to it", runtime.ErrUnresolved, own))
				delete(out, m.GetMountId())
			}
		}
	}
	return len(out) < before, nil
}

func (s *Stager) unresolved(serverID string, m *daemonv1.Mount, err error) {
	s.cfg.Logger.Warn("mount target not resolved", "server_id", serverID, "mount_id", m.GetMountId(), "detail", err.Error())
}
