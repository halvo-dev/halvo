package platform

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/resources"
)

// hostFacts are the node facts of SPEC-0004 § 5, § 8, § 12 and § 13, read
// with the bounds of § Limits; anything unreadable is unknown.
type hostFacts struct {
	THP                resources.THP
	Cores              []resources.Core
	Burst              bool
	Controllers        []string
	ControllersKnown   bool
	MemTotal           uint64
	Userland           resources.Userland
	DockerSettings     string // see doctor.Facts
	DockerRootSeparate *bool
	ServersDirSeparate *bool
	Kernel             string
}

// hostRoot is the root directory of the host: "/" for its service, the one of
// Docker's process in the Docker image, whose own is of the container (SPEC-0017
// D14), and "" if the image does not know the process.
func hostRoot(image bool, dockerPID int) string {
	switch {
	case !image:
		return "/"
	case dockerPID == 0:
		return ""
	}
	return "/proc/" + strconv.Itoa(dockerPID) + "/root"
}

// gatherHost reads the host facts; root is hostRoot, dockerRoot may be empty
// (unreachable).
func gatherHost(root, dockerRoot, serversDir string) hostFacts {
	sys := os.DirFS("/sys")
	proc := os.DirFS("/proc")
	var h hostFacts
	if b, err := resources.ReadBounded(sys, "kernel/mm/transparent_hugepage/enabled"); err == nil {
		h.THP = resources.ParseTHP(b)
	}
	if cores, err := resources.ReadTopology(sys); err == nil {
		h.Cores = cores
	}
	if b, err := resources.ReadBounded(sys, "fs/cgroup/cgroup.controllers"); err == nil {
		h.Controllers, h.ControllersKnown = strings.Fields(string(b)), true
	}
	for _, candidate := range []string{"fs/cgroup/system.slice/cpu.max.burst", "fs/cgroup/init.scope/cpu.max.burst", "fs/cgroup/user.slice/cpu.max.burst"} {
		if _, err := resources.ReadBounded(sys, candidate); err == nil {
			h.Burst = true
			break
		}
	}
	if b, err := resources.ReadBounded(proc, "meminfo"); err == nil {
		if total, _, err := resources.ParseMeminfo(b); err == nil {
			h.MemTotal = total
		}
	}
	if b, err := resources.ReadBounded(proc, "sys/kernel/osrelease"); err == nil {
		h.Kernel = strings.TrimSpace(string(b))
	}
	daemonJSON, jsonErr := readDaemonJSON(filepath.Join(root, "/etc/docker/daemon.json"))
	h.Userland = resources.EffectiveUserlandProxy(scanDockerd(), daemonJSON, jsonErr)
	if dockerRoot != "" {
		h.DockerRootSeparate = separate(root, dockerRoot)
	}
	h.ServersDirSeparate = separate(root, serversDir)
	return h
}

func readDaemonJSON(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // fixed Docker configuration path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, resources.MaxDaemonJSON+1))
	if err != nil {
		return nil, err
	}
	if len(b) > resources.MaxDaemonJSON {
		return nil, errors.New("daemon.json too large")
	}
	return b, nil
}

// scanDockerd finds the dockerd process by scanning /proc (≤ 65 536
// entries) and returns its command line (≤ 4 KiB), or nil.
func scanDockerd() []byte {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for i, e := range entries {
		if i > 65536 {
			return nil
		}
		if !e.IsDir() || strings.Trim(e.Name(), "0123456789") != "" {
			continue
		}
		comm, err := resources.ReadBounded(os.DirFS("/proc"), filepath.Join(e.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "dockerd" {
			continue
		}
		f, err := os.Open(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			return nil
		}
		b, err := io.ReadAll(io.LimitReader(f, resources.MaxCmdline+1))
		_ = f.Close()
		if err != nil {
			return nil
		}
		return b
	}
	return nil
}

// separate reports whether path lies on another device than the root directory
// of the host (hostRoot); nil is unknown.
func separate(root, path string) *bool {
	var a, b syscall.Stat_t
	if syscall.Stat(path, &a) != nil || syscall.Stat(root, &b) != nil {
		return nil
	}
	v := a.Dev != b.Dev
	return &v
}

// systemInfo is SystemInfo with every SPEC-0004 field (§ Contract delta).
func systemInfo(h hostFacts, mode string, checks []doctor.Check, dockerVersion string, legacy uint32) *daemonv1.SystemInfo {
	s := enroll.System()
	s.Kernel = h.Kernel
	s.DockerVersion = dockerVersion
	s.MemoryBytes = h.MemTotal
	switch mode {
	case "project_quota":
		s.DiskQuotaMode = daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA
	case "project_quota_without_userns":
		s.DiskQuotaMode = daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA_WITHOUT_USERNS
	default:
		s.DiskQuotaMode = daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_MEASURED
	}
	switch h.Userland {
	case resources.UserlandEnabled:
		s.UserlandProxy = daemonv1.UserlandProxy_USERLAND_PROXY_ENABLED
	case resources.UserlandDisabled:
		s.UserlandProxy = daemonv1.UserlandProxy_USERLAND_PROXY_DISABLED
	default:
		s.UserlandProxy = daemonv1.UserlandProxy_USERLAND_PROXY_UNKNOWN
	}
	switch h.THP {
	case resources.THPAlways:
		s.TransparentHugePages = daemonv1.ThpMode_THP_MODE_ALWAYS
	case resources.THPMadvise:
		s.TransparentHugePages = daemonv1.ThpMode_THP_MODE_MADVISE
	case resources.THPNever:
		s.TransparentHugePages = daemonv1.ThpMode_THP_MODE_NEVER
	default:
		s.TransparentHugePages = daemonv1.ThpMode_THP_MODE_UNKNOWN
	}
	for _, c := range h.Cores {
		s.CpuCores = append(s.CpuCores, &daemonv1.CpuCore{Index: c.Index, LogicalCpus: append([]uint32{}, c.Logical...)})
	}
	s.CpuBurstSupported = h.Burst
	s.DockerDataRootSeparate = h.DockerRootSeparate
	s.ServersDirSeparate = h.ServersDirSeparate
	s.Checks = doctor.Proto(checks)
	s.LegacyVolumeCount = legacy
	return s
}
