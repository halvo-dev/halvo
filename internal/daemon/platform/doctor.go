package platform

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/daemon/dockerconfig"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Doctor is `halvod doctor` (§ 13): the same checks as halvod run. Without
// --probe it writes nothing: the quota mode comes from the data
// filesystem's mount options and is reported as not probed; with --probe it
// runs the enforcement probe of § 1.2. It returns the exit code.
func Doctor(ctx context.Context, c config.Config, w io.Writer) int {
	// SPEC-0017 D13: the checks look at the real directories, as halvod run
	// does. Symlinks it would refuse are the "directories" check's finding.
	configured := c
	resolved, dirs, dirErr := ResolveDirs(c)
	if dirErr == nil {
		defer dirs.Close()
		c = resolved
		if c.Quick {
			dirErr = requireDirs(c, dirs) // what else would stop the start
		}
	}
	if c.Quick {
		var extra []doctor.Check
		if dirErr != nil {
			extra = append(extra, directoryCheck(configured))
		}
		return quickDoctor(ctx, c, w, extra...)
	}
	c = withStoredRemote(contractVersion, c) // SPEC-0017 D9
	f := doctor.Facts{Probed: c.Probe}
	dockerRoot, remapped := "", false
	var mappingErr error
	var components componentVersions
	var cgroupChecks, imageChecks []doctor.Check
	rootless, rootlessErr := newRootless(c, false)
	// SPEC-0017 D14: in the Docker image the facts of the host come from the
	// process of Docker.
	var dockerPID int
	var deployment doctor.Check
	if c.ImageMode {
		dockerPID, deployment = deploymentCheck(ctx, c)
	}
	root := hostRoot(c.ImageMode, dockerPID)
	if rt, err := openDoctorRuntime(ctx, c); err == nil && rootlessErr == nil {
		f.DockerReachable, dockerRoot, components = true, rt.Root(), rt
		// SPEC-0002 D33: read now, like the daemon does at every pull.
		images := &imageStorage{docker: rt, dataRoot: cmp.Or(c.DockerRootDir, dockerRoot), host: localHost()}
		store, dirs, err := images.find(ctx)
		imageChecks = append(imageChecks, imageStorageCheck(store, dirs, err, images.host.ContainerdConfig))
		if err != nil {
			dirs.Doubt = err
		}
		f.ImageDirs, f.ImageDoubt = imageFacts(root, images.dataRoot, dirs)
		mapping, err := rootless.mapping(ctx, rt, c)
		remapped, mappingErr = mapping.Remapped, err
		cgroupChecks = append(cgroupChecks, containerCgroupsCheck(ctx, rt.Unsealed))
		if c.ImageMode && deployment.Status == doctor.OK {
			if err = refuseRootless(ctx, rt); err != nil {
				deployment = failedDeployment(err)
			}
		}
		if !c.ImageMode { // there it is part of the deployment
			cgroupChecks = append(cgroupChecks, rootless.check(ctx, rt))
		}
		if check, ok := rootless.clientAddressCheck(ctx, rt); ok {
			cgroupChecks = append(cgroupChecks, check)
		}
		defer func() { _ = rt.Close() }()
	}
	h, _ := rootless.facts(ctx, gatherHost(root, dockerRoot, c.ServersDir)) // unknown facts are findings below
	f.MemoryBytes, f.Userland, f.THP, f.Controllers, f.ControllersKnown, f.Burst = h.MemTotal, h.Userland, h.THP, h.Controllers, h.ControllersKnown, h.Burst
	f.DockerSettings = h.DockerSettings
	if c.Probe {
		f.QuotaMode = probeMode(ctx, c, remapped, &f)
	} else {
		f.QuotaMode = mountMode(c.ServersDir, remapped)
	}
	f.Migrations = legacyImages(c.VolumeDir)
	checks := append(doctor.Checks(f), imageChecks...)
	if f.DockerReachable && !remapped {
		if _, err := os.Stat(filepath.Join(c.StateDir, dockerConfiguredMarker)); err == nil {
			check := doctor.Check{
				ID: "docker_userns_remap", Status: doctor.Failed,
				Detail: "userns-remap is disabled on Docker configured by Halvo",
				Fix:    `set "userns-remap": "default" in /etc/docker/daemon.json and restart Docker`,
			}
			if mappingErr != nil {
				check.Detail = "cannot verify Docker userns-remap: " + mappingErr.Error()
				check.Fix = "check Docker security options and the remap user's ranges in /etc/subuid and /etc/subgid"
			}
			checks = append(checks, check)
		}
	}
	checks = append(checks, cgroupChecks...)
	checks = append(checks, quotaDirectoryCheck(c))
	if status, err := os.ReadFile(filepath.Join(c.StateDir, "container-access.status")); err == nil && (string(status) == "container_access_protected" || string(status) == "network_unavailable") {
		checks = append(checks, doctor.Check{ID: "container_access", Status: doctor.Warning, Detail: string(status), Fix: "correct the DNS servers and the database host access in the node settings and save them again"})
	}
	for _, check := range []func(string) (doctor.Check, bool){bridgeCheck, subnetCheck} {
		if check, ok := check(c.StateDir); ok {
			checks = append(checks, check)
		}
	}
	// SPEC-0002 D69: as the running daemon found it out.
	scratch, err := os.ReadFile(filepath.Join(c.StateDir, doctor.ScratchStateFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		scratch = []byte(err.Error())
	}
	checks = append(checks, doctor.InstallerScratch(scratch))
	if c.ImageMode {
		checks = append(checks, deployment)
		if dockerPID == 0 {
			checks = append(checks, doctor.Check{ID: "mount_namespace", Status: doctor.Failed, Detail: "not checked, because the deployment check failed", Fix: deployment.Fix})
		} else {
			checks = append(checks, imageDirsCheck(c, viewsOf(dockerPID)))
		}
	} else {
		if err := requireHost(c); err != nil {
			checks = append(checks, failedDeployment(err))
		}
		checks = append(checks, mountNamespaceCheck(c.StateDir, c.MountRoots, mounts.SameMountNamespace))
	}
	// Audit J-10: read only; the fix prints the allow commands.
	checks = append(checks, firewallCheck(ctx, c, hostFirewall))
	if check, ok := acmeHTTPCheck(c, time.Now()); ok {
		checks = append(checks, check)
	}
	// SPEC-0014 D3, D7, D8, D9.
	checks = append(checks, runtimeChecks(configured)...)
	// SPEC-0014 D2, D49.
	checks = append(checks, lifecycleChecks(c)...)
	// SPEC-0012 D54 (S-14): the cached advisory list, warn only.
	checks = append(checks, advisoryDoctorCheck(ctx, c, components, h.Kernel).Check())
	if err := doctor.Print(w, checks, c.JSON); err != nil {
		return 2
	}
	return doctor.ExitCode(checks)
}

// doctorRuntime is what both doctors read from Docker.
type doctorRuntime interface {
	idmap.DockerInfo
	componentVersions
	componentReader
	ImageStore(ctx context.Context) (docker.ImageStore, error)
	Root() string
	Version() string
	// Unsealed counts the running containers whose cgroup is not root's.
	Unsealed(ctx context.Context) (int, error)
	Close() error
}

type dockerDoctorRuntime struct{ *docker.Runtime }

func (r dockerDoctorRuntime) Root() string    { return r.RootDir }
func (r dockerDoctorRuntime) Version() string { return r.ServerVersion }

// doctorPolicy is the image policy the doctors build their Docker client
// with: the default pull prefixes (the doctors pull nothing). An invalid
// policy would make Docker look unreachable.
func doctorPolicy() (runtime.Policy, error) { return runtime.NewPolicy(nil, image.DefaultPrefixes()) }

// openDoctorRuntime connects to Docker for the doctors; tests replace it.
var openDoctorRuntime = func(ctx context.Context, c config.Config) (doctorRuntime, error) {
	policy, err := doctorPolicy()
	if err != nil {
		return nil, err
	}
	rt, err := docker.New(ctx, docker.Config{Host: c.DockerHost, UID: c.UID, GID: c.GID, Policy: policy, LogMaxSize: "10m", LogMaxFile: 1})
	if err != nil {
		return nil, err
	}
	return dockerDoctorRuntime{rt}, nil
}

// quickDoctor is `halvod doctor --quick` (SPEC-0012 D16, D45(2)): the
// updater runs it against the freshly installed daemon. extra are findings
// that would stop its start.
func quickDoctor(ctx context.Context, c config.Config, w io.Writer, extra ...doctor.Check) int {
	q := doctor.QuickFacts{}
	_, _, q.Enrollment = enroll.Load(c.StateDir)
	rootless, rootlessErr := newRootless(c, false)
	if rt, err := openDoctorRuntime(ctx, c); err == nil && rootlessErr == nil {
		q.Docker = RequireDocker(rt.Version())
		extra = append(extra, rootless.check(ctx, rt))
		_ = rt.Close()
	} else {
		q.Docker = errors.Join(err, rootlessErr)
	}
	h, _ := rootless.facts(ctx, gatherHost("/", "", c.ServersDir))
	q.Controllers, q.ControllersKnown, q.Burst = h.Controllers, h.ControllersKnown, h.Burst
	checks := append(doctor.QuickChecks(q), extra...)
	checks = append(checks, quotaDirectoryCheck(c))
	if err := doctor.Print(w, checks, c.JSON); err != nil {
		return 2
	}
	return doctor.ExitCode(checks)
}

// quotaDirectoryCheck reads the same metadata as quota startup. Missing
// roots are created 0700 by startup; doctor never creates or repairs them.
func quotaDirectoryCheck(c config.Config) doctor.Check {
	check := doctor.Check{ID: "quota_directories", Status: doctor.OK}
	var problems, fixes []string
	for _, path := range []string{c.ServersDir, c.BackupsDir} {
		if err := quota.CheckDirectory(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, err.Error())
			fixes = append(fixes, fmt.Sprintf("%q: %s", path, quotaDirectoryFix(err)))
		}
	}
	if len(problems) > 0 {
		check.Status = doctor.Failed
		check.Detail = strings.Join(problems, "; ")
		check.Fix = strings.Join(fixes, "; ") + "; then restart halvod.service"
	}
	return check
}

func quotaDirectoryFix(err error) string {
	switch {
	case errors.Is(err, syscall.ELOOP):
		return "halvod refuses this symlink (halvod doctor names the reason in its directories check); correct it or replace the symlink with a real directory"
	case errors.Is(err, syscall.EACCES):
		return "run halvod doctor as root to inspect the directory"
	case errors.Is(err, syscall.ENOTDIR):
		return "the path is not a directory or is a symlink; replace it with a real directory"
	case errors.Is(err, quota.ErrInvalidConfig):
		return "verify this is the intended data directory and apply the repair command in the diagnostic"
	default:
		return "check the configured path and filesystem for the reported error"
	}
}

// probeMode runs quota.Detect (writes the probe directory and the probe ID
// reservation in the state directory's store).
func probeMode(ctx context.Context, c config.Config, remapped bool, f *doctor.Facts) string {
	db, err := store.OpenBeside(ctx, c.StateDir)
	if err != nil {
		f.ProbeFailed, f.ProbeReason = true, "the daemon store cannot be opened"
		return "measured"
	}
	defer func() { _ = db.Close() }()
	owner := idmap.IDs{UID: int(c.UID), GID: int(c.GID)}
	q, report, err := quota.Detect(ctx, quota.Config{ServersDir: c.ServersDir, FirstID: c.ProjectFirstID, LastID: c.ProjectLastID, ProjidPath: "/etc/projid", Owner: owner, UsernsRemap: remapped, Store: db, MinFreeBytes: int64(c.DiskReserve)}) //nolint:gosec // bounded
	if err != nil {
		f.ProbeFailed, f.ProbeReason = true, err.Error()
		return "measured"
	}
	defer func() { _ = q.Close() }()
	if report.ProbeError == quota.ErrProbeIDConflict.Error() {
		f.ProbeConflict = true
	}
	return modeName(q.Mode())
}

// mountMode derives the would-be quota mode from the mount options of the
// data filesystem without writing anything.
func mountMode(dir string, remapped bool) string {
	m, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return "measured"
	}
	defer func() { _ = m.Close() }()
	mounts, err := resources.ParseMountinfo(m)
	if err != nil {
		return "measured"
	}
	best := resources.Mount{}
	for _, mt := range mounts {
		if (dir == mt.MountPoint || strings.HasPrefix(dir, strings.TrimSuffix(mt.MountPoint, "/")+"/")) && len(mt.MountPoint) >= len(best.MountPoint) {
			best = mt
		}
	}
	quotaOn := (best.FSType == "xfs" && (resources.HasOption(best.Super, "prjquota") || resources.HasOption(best.Super, "pquota"))) || (best.FSType == "ext4" && resources.HasOption(best.Super, "prjquota"))
	switch {
	case !quotaOn:
		return "measured"
	case remapped:
		return "project_quota"
	}
	return "project_quota_without_userns"
}

// legacyImages lists loop images under the deprecated --volume-dir
// (read-only) as detected migrations for the doctor without a store.
func legacyImages(volumeDir string) map[string]doctor.Migration {
	out := map[string]doctor.Migration{}
	images, err := filepath.Glob(filepath.Join(volumeDir, "*.img"))
	if err != nil {
		return out
	}
	for _, img := range images {
		out[strings.TrimSuffix(filepath.Base(img), ".img")] = doctor.Migration{Phase: "detected"}
	}
	return out
}

// SetupDocker is `halvod setup-docker` (§ 5). The Docker image refuses it: the
// file it would read and write there is the container's own (SPEC-0017 D14).
func SetupDocker(c config.Config, w io.Writer) int {
	if c.ImageMode {
		sayf(w, "%v. Set up Docker on the host; the operator guide lists the keys (Nodes, User namespaces).\n", errImageMode)
		return 1
	}
	keys := []dockerconfig.Key{{Name: "userland-proxy", Value: c.UserlandProxy == "true"}, {Name: "userns-remap", Value: c.UsernsRemap}}
	return dockerconfig.Run(c.DockerConfig, keys, c.FreshInstall, w)
}
