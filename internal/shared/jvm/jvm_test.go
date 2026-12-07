package jvm

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func input() Input {
	return Input{LimitMiB: 8192, Runtime: true, JavaMajor: 21, CPUPercent: 800, PoolCPUs: 8}
}

// AC: SPEC-0004 AC-05
func TestNormativeTable(t *testing.T) {
	for _, tt := range []struct {
		limit, heap uint32
		profile     string
	}{{512, 128, ""}, {1024, 256, "g1-aikar"}, {2048, 1280, "g1-aikar"}, {4096, 3328, "g1-aikar"}, {8192, 6963, "g1-aikar"}, {16384, 13926, "g1-aikar-large"}, {21845, 18568, "g1-aikar-large"}, {21846, 16384, "zgc"}, {65536, 49152, "zgc"}} {
		in := input()
		in.LimitMiB = tt.limit
		in.Runtime = tt.limit >= 1024
		got, err := Compute(in)
		if err != nil || got.HeapMiB != tt.heap || got.Profile != tt.profile {
			t.Fatalf("%d: %+v, %v", tt.limit, got, err)
		}
		again, err := Compute(in)
		if err != nil || !reflect.DeepEqual(got, again) {
			t.Fatal("nondeterministic plan")
		}
	}
}

// AC: SPEC-0004 AC-05
func TestSelectionBoundaries(t *testing.T) {
	for _, tt := range []struct {
		limit, cpus, java uint32
		profile           string
	}{{21845, 4, 21, "g1-aikar-large"}, {21846, 4, 21, "zgc"}, {21846, 3, 21, "g1-aikar-large"}, {21846, 4, 20, "g1-aikar-large"}, {14456, 8, 21, "g1-aikar"}, {14457, 8, 21, "g1-aikar-large"}} {
		in := input()
		in.LimitMiB = tt.limit
		in.PoolCPUs = tt.cpus
		in.JavaMajor = tt.java
		p, e := Compute(in)
		if e != nil || p.Profile != tt.profile {
			t.Fatalf("%+v: %+v %v", tt, p, e)
		}
	}
	in := input()
	in.LimitMiB = 1023
	if _, e := Compute(in); !errors.Is(e, ErrMemoryTooSmall) {
		t.Fatal(e)
	}
	in.Runtime = false
	p, e := Compute(in)
	if e != nil || p.HeapMiB != 255 {
		t.Fatal(p, e)
	}
}

// AC: SPEC-0004 AC-05
func TestModesCPUAndOrder(t *testing.T) {
	in := input()
	in.CPUPercent = 201
	in.PoolCPUs = 2
	in.THPMadvise = true
	in.ExtraFlags = []string{"-Dadmin=true"}
	p, e := Compute(in)
	if e != nil || p.ActiveProcessorCount != 2 || !p.THP {
		t.Fatal(p, e)
	}
	want := []string{"-Xms6963M", "-Xmx6963M", "-XX:ActiveProcessorCount=2", "-XX:+UseTransparentHugePages", "-Dadmin=true"}
	if !reflect.DeepEqual(p.Flags[len(p.Flags)-5:], want) {
		t.Fatal(p.Flags)
	}
	in.DedicatedCPUs = 6
	p, e = Compute(in)
	if e != nil || p.ActiveProcessorCount != 6 {
		t.Fatal(p, e)
	}
	in.DedicatedCPUs = 0
	in.UnlimitedCPU = true
	for _, percent := range []uint32{100, 1600} {
		in.CPUPercent = percent
		p, e = Compute(in)
		if e != nil || p.ActiveProcessorCount != 2 {
			t.Fatal(p, e)
		}
	}
	in.PoolCPUs = 0
	p, e = Compute(in)
	if e != nil || p.ActiveProcessorCount < 1 {
		t.Fatal(p, e)
	}
	in = input()
	in.Mode = ModeOff
	in.ExtraFlags = []string{"-Xmx1M", "-XX:MaxRAM=1M"}
	p, e = Compute(in)
	if e != nil || p.HeapMiB != 6963 || p.Profile != "" || p.THP || !reflect.DeepEqual(p.Flags, in.ExtraFlags) {
		t.Fatal(p, e)
	}
	in = input()
	in.Mode = ModeProfile
	in.Profile = "zgc"
	p, e = Compute(in)
	if e != nil || p.HeapMiB != 6144 {
		t.Fatal(p, e)
	}
	in.JavaMajor = 20
	if _, e = Compute(in); !errors.Is(e, ErrProfileUnsupported) {
		t.Fatal(e)
	}
	in.JavaMajor = 21
	in.PoolCPUs = 3
	if _, e = Compute(in); !errors.Is(e, ErrProfileUnsupported) {
		t.Fatal(e)
	}
	in = input()
	in.Mode = ModeProfile
	in.Profile = "g1-aikar-large"
	if _, e = Compute(in); !errors.Is(e, ErrProfileUnsupported) {
		t.Fatal(e)
	}
	in.LimitMiB = 14457
	if _, e = Compute(in); e != nil {
		t.Fatal(e)
	}
	in = input()
	in.LimitMiB = 21846
	in.JavaMajor = 23
	p, e = Compute(in)
	if e != nil || strings.Contains(strings.Join(p.Flags, " "), "ZGenerational") {
		t.Fatal(p, e)
	}
}

// AC: SPEC-0004 AC-05
func TestExtraFlagRules(t *testing.T) {
	for _, f := range []string{"-D", "-X", "-Afoo", "-Da=b c", "-Da=\t", "-Da=\x00", "-XX:OnError=exit", "-XX:OnOutOfMemoryError=exit", "-XX:OnError", "-XX:+OnOutOfMemoryError", "-XX:VMOptionsFile=/srv/opts", "-XX:Flags=.hotspotrc", "-XX:+ReadVMOptionsFile", "-XX:-ReadVMOptionsFile", "@args.txt", "-D" + strings.Repeat("x", 255)} {
		err := ValidateExtraFlags([]string{"-Dok=1", f})
		var fe *FlagError
		if !errors.As(err, &fe) || fe.Index != 1 || !errors.Is(err, ErrInvalidInput) {
			t.Fatal(f, err)
		}
	}
	flags := make([]string, 32)
	for i := range flags {
		flags[i] = "-D" + strings.Repeat("x", 254)
	}
	if e := ValidateExtraFlags(flags); e != nil {
		t.Fatal(e)
	}
	if e := ValidateExtraFlags(append(flags, "-Da")); e == nil {
		t.Fatal("33 flags accepted")
	}
	for _, f := range []string{"-Xmx1G", "-Xms1G", "-XX:MaxHeapSize=1G", "-XX:MinHeapSize=1G", "-XX:InitialHeapSize=1G", "-XX:MaxRAM=1G", "-XX:MaxRAMPercentage=90", "-XX:InitialRAMPercentage=90", "-XX:MinRAMPercentage=1", "-XX:MaxRAMFraction=2", "-XX:ActiveProcessorCount=2", "-XX:+UseZGC", "-XX:-UseG1GC", "-XX:-UseTransparentHugePages"} {
		in := input()
		in.ExtraFlags = []string{f}
		if _, e := Compute(in); e == nil {
			t.Fatal("accepted", f)
		}
		in.Mode = ModeOff
		if _, e := Compute(in); e != nil {
			t.Fatal(f, e)
		}
	}
}

// M2 of the TASK-0031 review: option files would load unchecked flags from a
// possibly tenant-writable file. They are refused in every mode, and the
// rendered-argv predicate treats them (and launcher @argfiles) as planner-owned.
func TestOptionFilesRefused(t *testing.T) {
	for _, f := range []string{"-XX:VMOptionsFile=/home/container/jvm.opts", "-XX:Flags=/home/container/.hotspotrc", "-XX:+ReadVMOptionsFile", "@/home/container/args"} {
		if !OptionFile(f) || !PlannerOwned(f) {
			t.Fatal("not recognized", f)
		}
		for _, mode := range []Mode{ModeAuto, ModeProfile, ModeOff} {
			in := input()
			in.Mode = mode
			in.ExtraFlags = []string{f}
			var fe *FlagError
			if _, e := Compute(in); !errors.As(e, &fe) {
				t.Fatal("accepted", f, mode, e)
			}
		}
	}
	for _, f := range []string{"-Dflags=1", "-XX:+FlagsFinal", "-Dfile=@x", "-XX:+PrintFlagsFinal"} {
		if OptionFile(f) {
			t.Fatal("false positive", f)
		}
	}
}

func FuzzJVMInput(f *testing.F) {
	f.Add(uint32(8192), uint32(400), uint32(21), uint32(4), byte(0), "-Dfoo=bar")
	f.Add(uint32(0), uint32(0), uint32(0), uint32(0), byte(255), "\x00")
	for _, flag := range []string{"-XX:VMOptionsFile=/home/container/jvm.opts", "-XX:Flags=.hotspotrc", "-XX:+ReadVMOptionsFile", "@args", "-XX:OnOutOfMemoryError=kill"} {
		f.Add(uint32(8192), uint32(400), uint32(21), uint32(4), byte(2), flag)
	}
	f.Fuzz(func(t *testing.T, mem, cpu, java, pool uint32, mode byte, flag string) {
		_, err := Compute(Input{LimitMiB: mem, Runtime: true, JavaMajor: java, CPUPercent: cpu, PoolCPUs: pool, Mode: Mode(mode), ExtraFlags: []string{flag}})
		if err != nil && !errors.Is(err, ErrInvalidInput) && !errors.Is(err, ErrMemoryTooSmall) && !errors.Is(err, ErrProfileUnsupported) {
			t.Fatal("untyped error", err)
		}
	})
}
