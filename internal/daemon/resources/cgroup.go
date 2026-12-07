package resources

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Cgroups reads and writes the cgroup files of one container. The production
// implementation works below /sys/fs/cgroup; tests use a fake cgroupfs.
type Cgroups interface {
	// Path resolves the container's cgroup from /proc/<pid>/cgroup (§ 7.2).
	Path(pid int, containerID string) (string, error)
	Read(dir, file string) ([]byte, error)
	Write(dir, file, value string) error
}

// Writable cgroup files: the daemon writes only these (S-12).
var writable = map[string]bool{"cpu.weight": true, "cpu.max.burst": true, "cpu.max": true}

// ErrFileMissing is a cgroup interface file the kernel does not provide
// (cpu.max.burst before Linux 5.14, D67).
var ErrFileMissing = errors.New("resources: cgroup file missing")

// HostCgroups is the production Cgroups.
type HostCgroups struct {
	// Proc is /proc; tests may point it elsewhere.
	Proc string
}

// Path implements Cgroups.
func (h HostCgroups) Path(pid int, containerID string) (string, error) {
	if pid <= 0 {
		return "", ErrCgroupPath
	}
	proc := h.Proc
	if proc == "" {
		proc = "/proc"
	}
	b, err := ReadBounded(os.DirFS(proc), strconv.Itoa(pid)+"/cgroup")
	if err != nil {
		return "", err
	}
	return ContainerCgroup(b, containerID)
}

func checkDir(dir, file string) error {
	if !strings.HasPrefix(filepath.Clean(dir), CgroupRoot+"/") || strings.Contains(file, "/") || file == "" {
		return ErrCgroupPath
	}
	return nil
}

// Read implements Cgroups (≤ 64 KiB).
func (HostCgroups) Read(dir, file string) ([]byte, error) {
	if err := checkDir(dir, file); err != nil {
		return nil, err
	}
	b, err := ReadBounded(os.DirFS(dir), file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrFileMissing
	}
	return b, err
}

// Write implements Cgroups for the allowlisted files only.
func (HostCgroups) Write(dir, file, value string) error {
	if err := checkDir(dir, file); err != nil || !writable[file] {
		return ErrCgroupPath
	}
	f, err := os.OpenFile(filepath.Join(dir, file), os.O_WRONLY|os.O_TRUNC, 0) //nolint:gosec // validated cgroup directory and allowlisted file
	if errors.Is(err, fs.ErrNotExist) {
		return ErrFileMissing
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	return errors.Join(err, f.Close())
}

// Weight is cpu.weight of a cpu_percent (D13): clamp(cpu_percent, 1, 10 000).
func Weight(cpuPercent uint32) uint64 { return uint64(min(max(cpuPercent, 1), 10000)) }

// QuotaUs is the cpu.max quota in µs per 100 000 µs of a cpu_percent.
func QuotaUs(cpuPercent uint32) int64 { return int64(cpuPercent) * 1000 }

// BurstState is the per-server burst state (D67).
type BurstState int

// Burst states.
const (
	BurstDisabled BurstState = iota
	BurstEnabled
	BurstUnsupported
)

// CPUValues are the cgroup values of a running plan the daemon writes.
type CPUValues struct {
	Weight uint64
	// BurstUs is the desired cpu.max.burst (0 = none: unlimited, dedicated
	// or --cpu-burst=false).
	BurstUs int64
}

// ApplyCPU writes cpu.weight and reads it back, then the burst (when wanted
// and supported) and reads it back (§ 7.2). A weight failure is an error
// (the start fails runtime_failed); a missing cpu.max.burst is unsupported,
// not an error (D67).
func ApplyCPU(cg Cgroups, dir string, v CPUValues) (BurstState, error) {
	if err := writeChecked(cg, dir, "cpu.weight", v.Weight); err != nil {
		return BurstDisabled, err
	}
	return applyBurst(cg, dir, v.BurstUs)
}

func applyBurst(cg Cgroups, dir string, burst int64) (BurstState, error) {
	if _, err := cg.Read(dir, "cpu.max.burst"); errors.Is(err, ErrFileMissing) {
		return BurstUnsupported, nil
	} else if err != nil {
		return BurstDisabled, err
	}
	if err := writeChecked(cg, dir, "cpu.max.burst", uint64(max(burst, 0))); err != nil {
		return BurstDisabled, err
	}
	if burst > 0 {
		return BurstEnabled, nil
	}
	return BurstDisabled, nil
}

func writeChecked(cg Cgroups, dir, file string, value uint64) error {
	text := strconv.FormatUint(value, 10)
	if err := cg.Write(dir, file, text); err != nil {
		return err
	}
	b, err := cg.Read(dir, file)
	if err != nil {
		return err
	}
	got, ok, err := ParseUintValue(b)
	if err != nil || !ok || got != value {
		return errors.New("resources: cgroup read-back differs")
	}
	return nil
}

// Observed reads the current weight and burst (burst −1 when unsupported).
func Observed(cg Cgroups, dir string) (weight uint64, burst int64, err error) {
	b, err := cg.Read(dir, "cpu.weight")
	if err != nil {
		return 0, 0, err
	}
	w, ok, err := ParseUintValue(b)
	if err != nil || !ok {
		return 0, 0, ErrMalformed
	}
	b, err = cg.Read(dir, "cpu.max.burst")
	if errors.Is(err, ErrFileMissing) {
		return w, -1, nil
	}
	if err != nil {
		return 0, 0, err
	}
	v, ok, err := ParseUintValue(b)
	if err != nil || !ok {
		return 0, 0, ErrMalformed
	}
	return w, int64(min(v, 1<<62)), nil
}

// Reconcile rewrites a deviating weight or burst to the running plan's
// values (§ 7.3); it returns whether anything was rewritten.
func Reconcile(cg Cgroups, dir string, v CPUValues) (bool, error) {
	w, burst, err := Observed(cg, dir)
	if err != nil {
		return false, err
	}
	changed := false
	if w != v.Weight {
		if err = writeChecked(cg, dir, "cpu.weight", v.Weight); err != nil {
			return false, err
		}
		changed = true
	}
	if burst >= 0 && burst != max(v.BurstUs, 0) {
		if _, err = applyBurst(cg, dir, v.BurstUs); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// SetBurst writes the burst alone (D63 steps burst_lower and the final
// burst of a raise); a missing file is unsupported, not an error.
func SetBurst(cg Cgroups, dir string, burst int64) (BurstState, error) {
	return applyBurst(cg, dir, burst)
}

// SetWeight writes the weight alone with read-back.
func SetWeight(cg Cgroups, dir string, weight uint64) error {
	return writeChecked(cg, dir, "cpu.weight", weight)
}

// SetNoCeiling writes cpu.max = "max 100000" (unlimited CPU set live, D40:
// Docker's update cannot clear a NanoCPUs ceiling).
func SetNoCeiling(cg Cgroups, dir string) error {
	if err := cg.Write(dir, "cpu.max", "max 100000"); err != nil {
		return err
	}
	b, err := cg.Read(dir, "cpu.max")
	if err != nil {
		return err
	}
	m, err := ParseCPUMax(b)
	if err != nil || m.Quota != -1 {
		return errors.New("resources: cpu.max read-back differs")
	}
	return nil
}
