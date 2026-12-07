// Package jvm computes the single JVM resource plan shared by panel and daemon.
package jvm

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/egg"
)

type Mode int

const (
	ModeAuto Mode = iota
	ModeProfile
	ModeOff
)

type Input struct {
	LimitMiB      uint32
	Runtime       bool
	JavaMajor     uint32
	CPUPercent    uint32
	UnlimitedCPU  bool
	DedicatedCPUs uint32
	PoolCPUs      uint32
	THPMadvise    bool
	Mode          Mode
	Profile       string
	ExtraFlags    []string
}

type Plan struct {
	HeapMiB              uint32
	Profile              string
	ActiveProcessorCount uint32
	THP                  bool
	Flags                []string
	ProfilesVersion      uint32
}

var (
	ErrMemoryTooSmall     = errors.New("JVM container memory below minimum")
	ErrProfileUnsupported = errors.New("JVM profile unsupported")
	ErrInvalidInput       = errors.New("invalid JVM input")
)

// FlagError identifies the first invalid extra flag without echoing its value.
type FlagError struct {
	Index  int
	Reason string
}

func (e *FlagError) Error() string { return fmt.Sprintf("extra flag %d: %s", e.Index, e.Reason) }
func (e *FlagError) Unwrap() error { return ErrInvalidInput }

// ValidateExtraFlags validates the mode-independent D23 rules. Compute also
// refuses planner-owned flags in modes auto and profile (D85).
func ValidateExtraFlags(flags []string) error {
	if len(flags) > 32 {
		return &FlagError{32, "at most 32 flags"}
	}
	for i, f := range flags {
		if len(f) < 2 || len(f) > 256 || !utf8.ValidString(f) || (!strings.HasPrefix(f, "-X") && !strings.HasPrefix(f, "-D")) || len(f) == 2 || strings.ContainsFunc(f, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return &FlagError{i, "expected a 2–256 byte -X or -D flag without whitespace or controls"}
		}
		switch xxName(f) {
		case "OnError", "OnOutOfMemoryError":
			return &FlagError{i, "error commands are forbidden"}
		}
		if OptionFile(f) {
			return &FlagError{i, "option files are forbidden"}
		}
	}
	return nil
}

// xxName returns the HotSpot option name of a -XX: flag ("" otherwise),
// without its +/- prefix and =value.
func xxName(f string) string {
	if !strings.HasPrefix(f, "-XX:") {
		return ""
	}
	name := strings.TrimLeft(strings.TrimPrefix(f, "-XX:"), "+-")
	name, _, _ = strings.Cut(name, "=")
	return name
}

// OptionFile recognizes argv elements that make the JVM or its launcher read
// further options from a file (-XX:VMOptionsFile=, -XX:Flags=,
// -XX:±ReadVMOptionsFile, @argfile). Such a file may be tenant-writable and
// would reintroduce planner-owned flags or error commands after rendering
// (D23, D85), so these are refused in every mode.
func OptionFile(f string) bool {
	if strings.HasPrefix(f, "@") {
		return true
	}
	switch xxName(f) {
	case "VMOptionsFile", "Flags", "ReadVMOptionsFile":
		return true
	}
	return false
}

// PlannerOwned recognizes the D20/D85 conflict list, including HotSpot heap
// aliases. Consumers use the same predicate for rendered egg argv.
// Option files (OptionFile) count as planner-owned, because their content is
// unchecked.
func PlannerOwned(f string) bool {
	if strings.HasPrefix(f, "-Xms") || strings.HasPrefix(f, "-Xmx") || OptionFile(f) {
		return true
	}
	name := xxName(f)
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, "Use") && strings.HasSuffix(name, "GC") {
		return true
	}
	switch name {
	case "MaxHeapSize", "InitialHeapSize", "MinHeapSize", "SoftMaxHeapSize", "MaxRAM", "MaxRAMPercentage", "InitialRAMPercentage", "MinRAMPercentage", "MaxRAMFraction", "InitialRAMFraction", "MinRAMFraction", "ActiveProcessorCount", "UseTransparentHugePages":
		return true
	}
	return false
}

func number(n int) uint32 {
	if n < 0 || n > math.MaxUint32 {
		panic("invalid generated JVM profile number")
	}
	return uint32(n)
}
func heap(limit uint32, reserve egg.HeapReserve, data egg.JVMProfileData) uint32 {
	if limit < number(data.Heap.SmallLimit.BelowMiB) {
		return limit / number(data.Heap.SmallLimit.HeapDivisor)
	}
	r := max(int64(number(reserve.ReserveMinMiB)), (int64(limit)*int64(number(reserve.ReservePercent))+99)/100)
	result := int64(limit) - r
	if result < 0 || result > math.MaxUint32 {
		panic("invalid generated JVM heap reserve")
	}
	return uint32(result)
}

// Compute is deterministic for supplied node facts; with unknown unlimited
// CPU capacity it uses this node's logical CPU count, per ADR-0036.
func Compute(in Input) (Plan, error) {
	data := egg.JVMProfiles()
	if in.LimitMiB == 0 || in.LimitMiB > 1048576 || in.CPUPercent < 10 || in.CPUPercent > 6400 || in.PoolCPUs > 2048 || in.DedicatedCPUs > 512 || (in.UnlimitedCPU && in.DedicatedCPUs != 0) || in.Mode < ModeAuto || in.Mode > ModeOff || len(in.Profile) > 64 || (in.Mode != ModeProfile && in.Profile != "") {
		return Plan{}, ErrInvalidInput
	}
	if err := ValidateExtraFlags(in.ExtraFlags); err != nil {
		return Plan{}, err
	}
	if in.Mode != ModeOff {
		for i, flag := range in.ExtraFlags {
			if PlannerOwned(flag) {
				return Plan{}, &FlagError{i, "flag is owned by the planner"}
			}
		}
	}
	p := Plan{HeapMiB: heap(in.LimitMiB, data.Heap.G1, data), ProfilesVersion: number(data.Version), ActiveProcessorCount: (in.CPUPercent + 99) / 100}
	if in.DedicatedCPUs != 0 {
		p.ActiveProcessorCount = in.DedicatedCPUs
	} else if in.PoolCPUs != 0 {
		p.ActiveProcessorCount = min(p.ActiveProcessorCount, in.PoolCPUs)
	}
	if in.UnlimitedCPU {
		p.ActiveProcessorCount = in.PoolCPUs
		if p.ActiveProcessorCount == 0 {
			p.ActiveProcessorCount = number(runtime.NumCPU())
		}
	}
	if !in.Runtime {
		return p, nil
	}
	if in.JavaMajor < 8 || in.JavaMajor > 99 {
		return Plan{}, ErrInvalidInput
	}
	if in.LimitMiB < number(data.Heap.JVMMinLimitMiB) {
		return Plan{}, ErrMemoryTooSmall
	}
	if in.Mode == ModeOff {
		p.Flags = append([]string(nil), in.ExtraFlags...)
		return p, nil
	}
	profile := in.Profile
	zheap := heap(in.LimitMiB, data.Heap.ZGC, data)
	if in.Mode == ModeAuto {
		switch {
		case in.JavaMajor >= number(data.Selection.ZGC.MinJavaMajor) && p.ActiveProcessorCount >= number(data.Selection.ZGC.MinProcessors) && zheap >= number(data.Selection.ZGC.MinHeapMiB):
			profile = "zgc"
		case p.HeapMiB >= number(data.Selection.G1Large.MinHeapMiB):
			profile = "g1-aikar-large"
		default:
			profile = "g1-aikar"
		}
	}
	if profile == "zgc" && (in.JavaMajor < number(data.Selection.ZGC.MinJavaMajor) || p.ActiveProcessorCount < number(data.Selection.ZGC.MinProcessors)) {
		return Plan{}, ErrProfileUnsupported
	}
	if profile == "g1-aikar-large" && p.HeapMiB < number(data.Selection.G1Large.MinHeapMiB) {
		return Plan{}, ErrProfileUnsupported
	}
	for _, candidate := range data.Profiles {
		if candidate.ID != profile {
			continue
		}
		for _, variant := range candidate.Variants {
			if in.JavaMajor < number(variant.JavaMajor.Min) || in.JavaMajor > number(variant.JavaMajor.Max) {
				continue
			}
			p.Profile = profile
			p.Flags = append(p.Flags, variant.Flags...)
			if candidate.GC == "zgc" {
				p.HeapMiB = zheap
			}
		}
	}
	if p.Profile == "" {
		return Plan{}, ErrProfileUnsupported
	}
	for _, flag := range data.Generated.Heap {
		p.Flags = append(p.Flags, strings.ReplaceAll(flag, "{heap}", strconv.FormatUint(uint64(p.HeapMiB), 10)))
	}
	p.Flags = append(p.Flags, strings.ReplaceAll(data.Generated.ActiveProcessorCount, "{n}", strconv.FormatUint(uint64(p.ActiveProcessorCount), 10)))
	p.THP = in.THPMadvise
	if p.THP {
		p.Flags = append(p.Flags, data.Generated.THP)
	}
	p.Flags = append(p.Flags, in.ExtraFlags...)
	return p, nil
}
