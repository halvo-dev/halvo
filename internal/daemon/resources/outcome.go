package resources

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/install"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Start outcome bounds (D24, § Limits).
const (
	MaxOutcomeArgv      = 128
	MaxOutcomeArgvBytes = 16 << 10
	// MaxHelloOutcomes is SPEC-0005 D60 (64 KiB, down from SPEC-0004's
	// 128 KiB).
	MaxHelloOutcomes = 64 << 10
)

// EffectiveArgv is D24: the rendered argv with every non-empty hidden
// variable value redacted (SPEC-0002 D41, longest first, never matched
// twice), at most 128 elements and 16 KiB; truncated reports a cut.
func EffectiveArgv(argv []string, hidden []string) ([]string, bool) {
	r := install.NewRedactor(hidden)
	out := make([]string, 0, min(len(argv), MaxOutcomeArgv))
	total := 0
	for i, a := range argv {
		if i >= MaxOutcomeArgv {
			return out, true
		}
		red := r.Redact(a)
		if total+len(red) > MaxOutcomeArgvBytes {
			return out, true
		}
		total += len(red)
		out = append(out, red)
	}
	return out, false
}

// HiddenValues are the spec's values of its redacted variables.
func HiddenValues(s *daemonv1.ServerSpec) []string {
	out := make([]string, 0, len(s.GetRedactedVariables()))
	for _, k := range s.GetRedactedVariables() {
		if v := s.GetEnvironment()[k]; v != "" {
			out = append(out, v)
		}
	}
	return out
}

// JVMPlan maps a start plan's JVM part onto the contract.
func JVMPlan(p Plan, javaMajor uint32) *daemonv1.JvmPlan {
	if p.JVM == nil {
		return nil
	}
	return &daemonv1.JvmPlan{Profile: p.JVM.Profile, HeapMib: p.JVM.HeapMiB, ActiveProcessorCount: p.JVM.ActiveProcessorCount, TransparentHugePages: p.JVM.THP, JavaMajor: javaMajor, ProfilesVersion: p.JVM.ProfilesVersion}
}

// Applied is what one server currently runs with (D54, D73, D74).
type Applied struct {
	ServerID         string
	Generation       uint64
	Running          bool
	ContainerID      string
	StartedAt        time.Time
	Dedicated        bool
	Cpuset           []uint32
	MemoryBytes      uint64
	CPUPercent       uint32
	UnlimitedCPU     bool
	DiskBytes        int64 // −1 = unlimited
	QuotaGeneration  uint64
	CPUGeneration    uint64
	MemoryGeneration uint64
	UpdateOpen       bool
	QuotaMode        daemonv1.DiskQuotaMode
	MigrationPhase   daemonv1.MigrationPhase
}

// Proto renders AppliedResources with the config hash of the applied set.
func (a Applied) Proto() *daemonv1.AppliedResources {
	out := &daemonv1.AppliedResources{ServerId: a.ServerID, DiskQuotaMode: a.QuotaMode, MigrationPhase: a.MigrationPhase, UpdateOpen: a.UpdateOpen, QuotaGeneration: a.QuotaGeneration, CpuMode: daemonv1.CpuMode_CPU_MODE_SHARED}
	if a.DiskBytes == UnlimitedDisk {
		out.UnlimitedDisk = true
	} else if a.DiskBytes > 0 {
		out.DiskBytes = uint64(a.DiskBytes)
	}
	if a.Dedicated {
		out.CpuMode = daemonv1.CpuMode_CPU_MODE_DEDICATED
	}
	if a.Running {
		out.ContainerRunning = true
		out.Generation = a.Generation
		out.MemoryBytes = a.MemoryBytes
		out.CpuPercent = a.CPUPercent
		out.UnlimitedCpu = a.UnlimitedCPU
		out.Cpuset = append([]uint32{}, a.Cpuset...)
		out.ContainerId = a.ContainerID
		out.ContainerStartedAt = timestamppb.New(a.StartedAt)
		out.CpuGeneration = a.CPUGeneration
		out.MemoryGeneration = a.MemoryGeneration
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%d|%d|%d|%t|%v|%d|%t|%t|%s|%d|%d|%d", out.GetMemoryBytes(), out.GetCpuPercent(), out.GetDiskBytes(), out.GetUnlimitedCpu(), out.GetCpuset(), out.GetCpuMode(), out.GetUnlimitedDisk(), out.GetContainerRunning(), out.GetContainerId(), out.GetQuotaGeneration(), out.GetCpuGeneration(), out.GetMemoryGeneration()))
	out.ConfigHash = hex.EncodeToString(sum[:])
	return out
}
