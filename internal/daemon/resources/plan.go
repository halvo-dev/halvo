// Package resources holds the daemon's resource model of SPEC-0004: the start
// plan of a server (heap, JVM flags, CPU and memory values; D13–D24, D40), the
// policy checks a manipulated panel cannot pass (T-P04), the cgroup, proc and
// sysfs readers with their bounds (S-07), the running plans (D73) and the
// resource reports (D15).
//
// The JVM numbers come only from internal/shared/jvm (D22); this package maps
// a ServerSpec and the node facts onto its Input and checks the fully
// rendered argv (D59).
package resources

import (
	"slices"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/jvm"
)

// Failure is a catalog code (contracts/errors.yaml).
type Failure string

func (f Failure) Error() string { return string(f) }
func (f Failure) Code() string  { return string(f) }

// Catalog codes used by this package.
const (
	ErrValidation       Failure = "validation_failed"
	ErrCoresUnavailable Failure = "cpu_cores_unavailable"
)

// Policy bounds (SPEC-0004 § Limits, D53).
const (
	MinCPUPercent     = 10
	MaxCPUPercent     = 6400
	MaxDedicatedCores = 64
	MaxCpuset         = 512
	MaxJVMExtraFlags  = 32
	// MaxMemoryMiB and MaxSwapMiB are 1 TiB (TASK-0745).
	MaxMemoryMiB = 1 << 20
	MaxSwapMiB   = 1 << 20
)

// JVMEnvironment are the environment names that make a JVM read flags past
// the planner (JDK_JAVA_OPTIONS for the launcher, JAVA_TOOL_OPTIONS and
// _JAVA_OPTIONS for the VM). No egg variable may set them, for any egg
// (TASK-0031 review, D59).
var JVMEnvironment = []string{"JDK_JAVA_OPTIONS", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS"}

// Facts are the node facts the planner needs at start (D21).
type Facts struct {
	// THPMadvise is the node's transparent huge page mode madvise.
	THPMadvise bool
	// PoolCPUs is the current shared pool size (0 = unknown, no cap).
	PoolCPUs uint32
}

// Plan is the start plan of one server: the heap (SERVER_MEMORY,
// server.heap_mib) and, for runtime jvm, the planner's JVM plan whose Flags
// are the splice output.
type Plan struct {
	HeapMiB uint32
	JVM     *jvm.Plan
}

// IsJVM reports whether the spec's egg has runtime jvm.
func IsJVM(s *daemonv1.ServerSpec) bool { return s.GetRuntime() == daemonv1.EggRuntime_EGG_RUNTIME_JVM }

// Dedicated reports whether the spec asks for dedicated cores.
func Dedicated(s *daemonv1.ServerSpec) bool {
	return s.GetCpu().GetMode() == daemonv1.CpuMode_CPU_MODE_DEDICATED
}

func jvmMode(m daemonv1.JvmMode) (jvm.Mode, bool) {
	switch m {
	case daemonv1.JvmMode_JVM_MODE_AUTO:
		return jvm.ModeAuto, true
	case daemonv1.JvmMode_JVM_MODE_PROFILE:
		return jvm.ModeProfile, true
	case daemonv1.JvmMode_JVM_MODE_OFF:
		return jvm.ModeOff, true
	}
	return 0, false
}

// input maps the spec and facts onto the planner input.
func input(s *daemonv1.ServerSpec, f Facts) (jvm.Input, error) {
	l := s.GetLimits()
	mib := l.GetMemoryBytes() >> 20
	if mib == 0 || mib > MaxMemoryMiB {
		return jvm.Input{}, ErrValidation
	}
	in := jvm.Input{LimitMiB: uint32(mib), CPUPercent: l.GetCpuPercent(), UnlimitedCPU: l.GetUnlimitedCpu(), THPMadvise: f.THPMadvise}
	if Dedicated(s) {
		in.DedicatedCPUs = uint32(len(s.GetCpu().GetDedicatedCpus())) //nolint:gosec // the policy bounds it to 512
	} else {
		in.PoolCPUs = f.PoolCPUs
	}
	if !IsJVM(s) {
		return in, nil
	}
	j := s.GetJvm()
	mode, ok := jvmMode(j.GetMode())
	if !ok {
		return jvm.Input{}, ErrValidation
	}
	in.Runtime, in.JavaMajor, in.Mode, in.ExtraFlags = true, j.GetJavaMajor(), mode, slices.Clone(j.GetExtraFlags())
	if mode == jvm.ModeProfile {
		in.Profile = j.GetProfile()
	}
	return in, nil
}

// Compute is the start plan with the node facts. Every planner error is
// validation_failed (D23: the daemon policy refuses what the panel refuses).
func Compute(s *daemonv1.ServerSpec, f Facts) (Plan, error) {
	in, err := input(s, f)
	if err != nil {
		return Plan{}, err
	}
	p, err := jvm.Compute(in)
	if err != nil {
		return Plan{}, ErrValidation
	}
	out := Plan{HeapMiB: p.HeapMiB}
	if in.Runtime {
		out.JVM = &p
	}
	return out, nil
}

// HeapMiB is the heap of a spec without node facts (installer and fixup
// SERVER_MEMORY, D18); 0 when the spec does not plan.
func HeapMiB(s *daemonv1.ServerSpec) uint32 {
	p, err := Compute(s, Facts{})
	if err != nil {
		return 0
	}
	return p.HeapMiB
}

// ValidateSpec is the SPEC-0004 part of the daemon policy (D14, D20, D23,
// D40, D53, D59): runtime, JVM settings, CPU placement and unlimited flags
// of a v1.3 spec, the planner at its static facts, the literal planner-owned
// check of every startup element and the JVM environment names. It never
// reads node state; the start re-checks with the node facts.
func ValidateSpec(s *daemonv1.ServerSpec) error {
	l := s.GetLimits()
	if l.GetCpuPercent() < MinCPUPercent || l.GetCpuPercent() > MaxCPUPercent {
		return ErrValidation
	}
	for key := range s.GetEnvironment() {
		if slices.Contains(JVMEnvironment, key) {
			return ErrValidation
		}
	}
	switch s.GetRuntime() {
	case daemonv1.EggRuntime_EGG_RUNTIME_NONE:
		if s.GetJvm() != nil {
			return ErrValidation
		}
	case daemonv1.EggRuntime_EGG_RUNTIME_JVM:
		j := s.GetJvm()
		if j == nil || len(j.GetExtraFlags()) > MaxJVMExtraFlags || j.GetJavaMajor() < 8 || j.GetJavaMajor() > 99 {
			return ErrValidation
		}
		if _, ok := jvmMode(j.GetMode()); !ok {
			return ErrValidation
		}
		if j.GetMode() != daemonv1.JvmMode_JVM_MODE_PROFILE && j.GetProfile() != "" {
			return ErrValidation
		}
		for _, t := range s.GetStartupArgv() {
			if jvm.PlannerOwned(t) || jvm.OptionFile(t) {
				return ErrValidation
			}
		}
	default:
		return ErrValidation
	}
	if err := validateCPU(s); err != nil {
		return err
	}
	if _, err := Compute(s, Facts{}); err != nil {
		return err
	}
	return nil
}

func validateCPU(s *daemonv1.ServerSpec) error {
	c, l := s.GetCpu(), s.GetLimits()
	switch c.GetMode() {
	case daemonv1.CpuMode_CPU_MODE_SHARED:
		if len(c.GetDedicatedCpus()) != 0 {
			return ErrValidation
		}
	case daemonv1.CpuMode_CPU_MODE_DEDICATED:
		// An empty list is the stale allocation of § 8: the start fails
		// cpu_cores_unavailable, the spec itself is well-formed.
		cpus := c.GetDedicatedCpus()
		if l.GetUnlimitedCpu() || len(cpus) > MaxCpuset || l.GetCpuPercent()%100 != 0 || l.GetCpuPercent()/100 > MaxDedicatedCores {
			return ErrValidation
		}
		seen := map[uint32]bool{}
		for _, cpu := range cpus {
			if seen[cpu] || cpu >= 4096 {
				return ErrValidation
			}
			seen[cpu] = true
		}
		if len(cpus) != 0 && int(l.GetCpuPercent()/100) > len(cpus) {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

// CheckRenderedArgv is D59 on the fully rendered argv of a JVM egg: outside
// the splice output [start, start+n) no element is planner-owned (a variable
// cannot add -Xmx99G), and inside it every planner-owned option appears at
// most once. Option files are refused everywhere. Eggs without runtime keep
// their own flags (D26) and are not checked here.
func CheckRenderedArgv(argv []string, start, n int) error {
	if start < 0 || n < 0 || start+n > len(argv) {
		return ErrValidation
	}
	seen := map[string]bool{}
	for i, a := range argv {
		inSplice := i >= start && i < start+n
		if !jvm.PlannerOwned(a) {
			continue
		}
		if !inSplice || jvm.OptionFile(a) {
			return ErrValidation
		}
		key := ownedKey(a)
		if seen[key] {
			return ErrValidation
		}
		seen[key] = true
	}
	return nil
}

// ownedKey names a planner-owned option independent of its value and sign.
func ownedKey(f string) string {
	switch {
	case strings.HasPrefix(f, "-Xms"):
		return "Xms"
	case strings.HasPrefix(f, "-Xmx"):
		return "Xmx"
	}
	name := strings.TrimLeft(strings.TrimPrefix(f, "-XX:"), "+-")
	name, _, _ = strings.Cut(name, "=")
	if strings.HasPrefix(name, "Use") && strings.HasSuffix(name, "GC") {
		return "GC"
	}
	return name
}

// UnlimitedDisk is the disk limit of an unlimited-disk server (quota.Unlimited).
const UnlimitedDisk int64 = -1

// DiskLimit is a spec's disk limit: UnlimitedDisk for unlimited disk (D40),
// else disk_bytes; 0 for an out-of-range value (the policy refuses it).
func DiskLimit(s *daemonv1.ServerSpec) int64 {
	if s.GetLimits().GetUnlimitedDisk() {
		return UnlimitedDisk
	}
	d := s.GetLimits().GetDiskBytes()
	if d == 0 || d > 1048576<<20 {
		return 0
	}
	return int64(d)
}

// ValidNodeSettings checks the ranges of NodeSettings (D42, D46, D50, D60)
// before the daemon stores them: overallocations 0–1000, reserved shared
// cores 1–256, memory reserve 512–1048576 MiB.
func ValidNodeSettings(n *daemonv1.NodeSettings) bool {
	return n.GetDiskOverallocationPercent() <= 1000 && n.GetMemoryOverallocationPercent() <= 1000 &&
		n.GetReservedSharedCores() >= 1 && n.GetReservedSharedCores() <= 256 &&
		n.GetMemoryReserveMib() >= 512 && n.GetMemoryReserveMib() <= 1048576
}
