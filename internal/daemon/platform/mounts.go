package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// newMounts sets up the SPEC-0011 mount stager: the --mount-root values
// against the daemon's directories and Docker's data root (D33), the
// staging directory --mount-staging-dir (D31), the container identity of
// the parent checks (D16) and, with roots, the host mount namespace
// (D38: dockerd must see the staging mounts). Staging points of servers
// without a running container are released.
func newMounts(ctx context.Context, c config.Config, rt runtime.Runtime, dockerRoot string, mapping idmap.Mapping, logger *slog.Logger) (*mounts.Stager, error) {
	same, err := mounts.SameMountNamespace()
	status := namespaceHost
	if err != nil || !same {
		status = namespacePrivate
	}
	// The doctor reads what the running daemon saw (D38).
	if err = persistStateFile(c.StateDir, mountNamespaceFile, status); err != nil {
		logger.Warn("mount namespace status not recorded", "error", err.Error())
	}
	if len(c.MountRoots) > 0 && status != namespaceHost {
		return nil, errors.New("halvod: --mount-root needs halvod in the host mount namespace (no PrivateMounts=, ProtectSystem= or ReadWritePaths= in its unit); run halvod doctor")
	}
	stager, err := mounts.New(mounts.Config{
		Roots:      c.MountRoots,
		StagingDir: c.MountStagingDir,
		Forbidden:  append(c.OwnDirs(), dockerRoot),
		// D34 and review L4: Docker's data root is a Halvo filesystem too.
		SharedFS:  []string{c.ServersDir, c.BackupsDir, c.StateDir, dockerRoot},
		Container: mounts.ContainerIdentity(idmap.IDs{UID: int(c.UID), GID: int(c.GID)}, mapping),
		Owners:    c.MountOwners,
		// SPEC-0017 D6: the operator's consent, never the panel's.
		DataTargets: c.DataMountTargets,
		Logger:      logger,
	})
	if err != nil {
		return nil, fmt.Errorf("halvod: %w", err)
	}
	containers, err := rt.List(ctx)
	if err != nil {
		return nil, err
	}
	running := map[string]bool{}
	for _, ct := range containers {
		running[ct.ServerID] = running[ct.ServerID] || ct.Running || ct.ObservationFailed
	}
	if err = stager.Reconcile(func(id string) bool { return running[id] }); err != nil {
		logger.Warn("stale staging mounts not released", "error", err.Error())
	}
	return stager, nil
}

// The mount namespace status halvod run records in its state directory.
const (
	mountNamespaceFile = "mount-namespace.status"
	namespaceHost      = "host"
	namespacePrivate   = "private"
)

// mountNamespaceCheck is the doctor's D38 check: halvod (the doctor
// process itself and the running daemon, as recorded at its start) runs in
// PID 1's mount namespace, so dockerd sees the staging mounts. A private
// namespace fails with --mount-root and warns without (mounts unused); a
// comparison that cannot run (no root) fails only with --mount-root.
func mountNamespaceCheck(stateDir string, roots []string, same func() (bool, error)) doctor.Check {
	c := doctor.Check{ID: "mount_namespace", Status: doctor.OK}
	own, err := same()
	recorded, _ := os.ReadFile(filepath.Join(stateDir, mountNamespaceFile)) //nolint:gosec // the daemon's own state file
	switch {
	case err != nil && len(roots) == 0:
		c.Detail = "not checked (run halvod doctor as root): " + err.Error()
		return c
	case err != nil:
		c.Detail = "the mount namespace could not be compared with PID 1's: " + err.Error()
	case !own:
		c.Detail = "halvod doctor runs in a private mount namespace"
	case string(recorded) == namespacePrivate:
		c.Detail = "the running halvod started in a private mount namespace"
	default:
		return c
	}
	c.Status, c.Fix = doctor.Warning, "run halvod in the host mount namespace: remove PrivateMounts=, ProtectSystem= and ReadWritePaths= from its systemd unit (SPEC-0011 D38)"
	if len(roots) > 0 {
		c.Status = doctor.Failed
	}
	return c
}
