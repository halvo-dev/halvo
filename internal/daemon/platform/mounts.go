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
// (D38: dockerd must see the staging mounts). In the Docker image, which has a
// mount namespace of its own, the staging directory must be shared with
// dockerPID instead (dockerProcess, 0 outside the image; requireImageDirs).
// Staging points of servers without a running container are released.
func newMounts(ctx context.Context, c config.Config, dockerPID int, rt runtime.Runtime, dockerRoot string, mapping idmap.Mapping, logger *slog.Logger) (*mounts.Stager, error) {
	if dockerPID == 0 {
		if err := requireHostMounts(c, logger); err != nil {
			return nil, err
		}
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
		DockerPID:   dockerPID,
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

// requireHostMounts records for the doctor what the running daemon saw (D38) and
// refuses mount roots in a private mount namespace.
func requireHostMounts(c config.Config, logger *slog.Logger) error {
	same, err := mounts.SameMountNamespace()
	status := namespaceHost
	if err != nil || !same {
		status = namespacePrivate
	}
	if err = persistStateFile(c.StateDir, mountNamespaceFile, status); err != nil {
		logger.Warn("mount namespace status not recorded", "error", err.Error())
	}
	if len(c.MountRoots) > 0 && status != namespaceHost {
		return errors.New("halvod: --mount-root needs halvod in the host mount namespace (no PrivateMounts=, ProtectSystem= or ReadWritePaths= in its unit); run halvod doctor")
	}
	return nil
}

// hostViews compares a directory in the container of the Docker image with the
// one of the host: mounts.Shared and mounts.Receives with Docker's process.
type hostViews struct{ shared, receives func(dir string) error }

func viewsOf(dockerPID int) hostViews {
	return hostViews{
		shared:   func(dir string) error { return mounts.Shared(dir, dockerPID) },
		receives: func(dir string) error { return mounts.Receives(dir, dockerPID) },
	}
}

// imageDirs checks how the container of the Docker image binds the directories
// that hold mounts (SPEC-0017 D14). It returns the first wrong one and its fix.
//
// Docker must see the mounts that halvod makes for the data directories
// (nosuid,nodev, T-C08) and for the admin mounts. halvod must see a disk that is
// mounted on the host later, or it reads and writes below its mount point.
func imageDirs(c config.Config, v hostViews) (fix string, err error) {
	type bind struct {
		flag, dir, mode string
		check           func(string) error
	}
	binds := []bind{{"--servers-dir", c.ServersDir, "rshared", v.shared}, {"--backups-dir", c.BackupsDir, "rslave", v.receives}}
	if len(c.MountRoots) > 0 {
		binds = append(binds, bind{"--mount-staging-dir", c.MountStagingDir, "rshared", v.shared})
	}
	for _, root := range c.MountRoots {
		binds = append(binds, bind{"--mount-root", root, "rslave", v.receives})
	}
	for _, b := range binds {
		if err := b.check(b.dir); err != nil {
			return "bind it, or a directory above it, at the same path with " + b.mode + " (docker run -v " + b.dir + ":" + b.dir + ":" + b.mode + ")",
				fmt.Errorf("%s %s: %w", b.flag, b.dir, err)
		}
	}
	return "", nil
}

// requireImageDirs is imageDirs at the start. halvod does not start in a
// container that fails it.
func requireImageDirs(c config.Config, dockerPID int) error {
	if dockerPID == 0 {
		return nil
	}
	if err := ensureDir(c.BackupsDir); err != nil {
		return err
	}
	if fix, err := imageDirs(c, viewsOf(dockerPID)); err != nil {
		return fmt.Errorf("halvod: the container does not bind its directories as the Docker image needs them: %w; %s", err, fix)
	}
	return nil
}

// imageDirsCheck is mountNamespaceCheck in the Docker image. The doctor runs in
// the container of the daemon, so it sees what the daemon sees.
func imageDirsCheck(c config.Config, v hostViews) doctor.Check {
	check := doctor.Check{ID: "mount_namespace", Status: doctor.OK}
	if fix, err := imageDirs(c, v); err != nil {
		check.Status, check.Detail, check.Fix = doctor.Failed, err.Error(), fix
	}
	return check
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
