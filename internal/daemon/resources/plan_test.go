package resources

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func jvmSpec(memoryMiB uint64, cpu uint32) *daemonv1.ServerSpec {
	return &daemonv1.ServerSpec{Runtime: daemonv1.EggRuntime_EGG_RUNTIME_JVM, Jvm: &daemonv1.JvmSettings{Mode: daemonv1.JvmMode_JVM_MODE_AUTO, JavaMajor: 21},
		Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Limits: &daemonv1.ServerLimits{MemoryBytes: memoryMiB << 20, CpuPercent: cpu}}
}

// § Behavior 10 example: Java 21, L = 8192, 400 %, shared pool 6, THP madvise.
func TestComputeExampleRender(t *testing.T) {
	p, err := Compute(jvmSpec(8192, 400), Facts{THPMadvise: true, PoolCPUs: 6})
	if err != nil || p.JVM == nil || p.HeapMiB != 6963 || p.JVM.Profile != "g1-aikar" {
		t.Fatalf("plan %+v, %v", p, err)
	}
	tail := p.JVM.Flags[len(p.JVM.Flags)-4:]
	if !slices.Equal(tail, []string{"-Xms6963M", "-Xmx6963M", "-XX:ActiveProcessorCount=4", "-XX:+UseTransparentHugePages"}) {
		t.Fatalf("flags %q", tail)
	}
	// THP only with madvise; the pool caps ActiveProcessorCount.
	p, _ = Compute(jvmSpec(8192, 400), Facts{PoolCPUs: 2})
	if slices.Contains(p.JVM.Flags, "-XX:+UseTransparentHugePages") || !slices.Contains(p.JVM.Flags, "-XX:ActiveProcessorCount=2") {
		t.Fatalf("flags %q", p.JVM.Flags)
	}
}

// D18: the heap is SERVER_MEMORY for eggs without runtime too (G1 heap).
func TestHeapWithoutRuntime(t *testing.T) {
	s := &daemonv1.ServerSpec{Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Limits: &daemonv1.ServerLimits{MemoryBytes: 512 << 20, CpuPercent: 100}}
	p, err := Compute(s, Facts{})
	if err != nil || p.JVM != nil || p.HeapMiB != 128 || HeapMiB(s) != 128 {
		t.Fatalf("plan %+v, %v", p, err)
	}
	s.Limits.MemoryBytes = 4096 << 20
	if HeapMiB(s) != 3328 {
		t.Fatalf("heap %d", HeapMiB(s))
	}
}

// A server with 128 GiB: Java 21 with four CPUs gets ZGC with a quarter of the
// memory in reserve, anything else G1 with 15 percent in reserve.
// The planner takes up to 1 TiB.
//
// Task: TASK-0745 AC-03
func TestPlanOf128GiB(t *testing.T) {
	for _, c := range []struct {
		name          string
		java, cpu     uint32
		profile, flag string
		heap          uint32
	}{
		{"Java 21", 21, 400, "zgc", "-XX:+UseZGC", 98304},
		{"Java 17", 17, 400, "g1-aikar-large", "-XX:+UseG1GC", 111411},
		{"two CPUs", 21, 200, "g1-aikar-large", "-XX:+UseG1GC", 111411},
	} {
		s := jvmSpec(131072, c.cpu)
		s.Jvm.JavaMajor = c.java
		p, err := Compute(s, Facts{PoolCPUs: 8})
		if err != nil || p.JVM == nil {
			t.Fatalf("%s: %+v, %v", c.name, p, err)
		}
		xmx := fmt.Sprintf("-Xmx%dM", c.heap)
		if p.HeapMiB != c.heap || p.JVM.Profile != c.profile || !slices.Contains(p.JVM.Flags, c.flag) || !slices.Contains(p.JVM.Flags, xmx) {
			t.Errorf("%s: %s with %d MiB, want %s with %d MiB (%q)", c.name, p.JVM.Profile, p.HeapMiB, c.profile, c.heap, p.JVM.Flags)
		}
	}
	if _, err := Compute(jvmSpec(MaxMemoryMiB, 400), Facts{PoolCPUs: 8}); err != nil {
		t.Errorf("1 TiB: %v", err)
	}
	if _, err := Compute(jvmSpec(MaxMemoryMiB+1, 400), Facts{PoolCPUs: 8}); !errors.Is(err, ErrValidation) {
		t.Errorf("more than 1 TiB: %v", err)
	}
}

// D40, AC-48: unlimited CPU plans ActiveProcessorCount from the pool; the
// dedicated count comes from the cpuset.
// AC: SPEC-0004 AC-48
func TestActiveProcessorCount(t *testing.T) {
	s := jvmSpec(4096, 100)
	s.Limits.UnlimitedCpu = true
	p, err := Compute(s, Facts{PoolCPUs: 6})
	if err != nil || p.JVM.ActiveProcessorCount != 6 {
		t.Fatalf("unlimited: %+v, %v", p.JVM, err)
	}
	s = jvmSpec(4096, 200)
	s.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{4, 5, 6, 7}}
	p, err = Compute(s, Facts{PoolCPUs: 2})
	if err != nil || p.JVM.ActiveProcessorCount != 4 {
		t.Fatalf("dedicated: %+v, %v", p.JVM, err)
	}
}

// D59, AC-18: a planner-owned flag outside the splice output is refused on
// the fully rendered argv (a variable whose value is -Xmx99G); inside the
// splice each owned option appears at most once.
// AC: SPEC-0004 AC-18
func TestCheckRenderedArgv(t *testing.T) {
	flags := []string{"-XX:+UseG1GC", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=1"}
	argv := append(append([]string{"java"}, flags...), "-jar", "server.jar")
	if err := CheckRenderedArgv(argv, 1, len(flags)); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string][]string{
		"variable -Xmx": append(append([]string{"java"}, flags...), "-Xmx99G", "-jar"),
		"option file":   append(append([]string{"java"}, flags...), "@/home/container/args"),
		"gc twice":      append(append([]string{"java"}, flags...), "-XX:+UseZGC"),
	} {
		if err := CheckRenderedArgv(bad, 1, len(flags)); !errors.Is(err, ErrValidation) {
			t.Errorf("%s accepted", name)
		}
	}
	twice := []string{"java", "-Xmx1G", "-Xmx2G"}
	if CheckRenderedArgv(twice, 1, 2) == nil {
		t.Error("an owned option twice in the splice accepted")
	}
	before := append([]string{"java", "-XX:MaxRAM=1G"}, flags...)
	if CheckRenderedArgv(before, 2, len(flags)) == nil {
		t.Error("owned flag before the splice accepted")
	}
	if CheckRenderedArgv([]string{"java"}, 1, 2) == nil {
		t.Error("splice range outside the argv accepted")
	}
}

// Review minor 8: NodeSettings ranges before storing.
func TestValidNodeSettings(t *testing.T) {
	ok := &daemonv1.NodeSettings{DiskOverallocationPercent: 1000, MemoryOverallocationPercent: 0, ReservedSharedCores: 1, MemoryReserveMib: 1024}
	if !ValidNodeSettings(ok) {
		t.Fatal("valid settings refused")
	}
	for name, bad := range map[string]*daemonv1.NodeSettings{
		"disk 1001":   {DiskOverallocationPercent: 1001, ReservedSharedCores: 1, MemoryReserveMib: 1024},
		"memory 1001": {MemoryOverallocationPercent: 1001, ReservedSharedCores: 1, MemoryReserveMib: 1024},
		"cores 0":     {ReservedSharedCores: 0, MemoryReserveMib: 1024},
		"cores 257":   {ReservedSharedCores: 257, MemoryReserveMib: 1024},
		"reserve 511": {ReservedSharedCores: 1, MemoryReserveMib: 511},
	} {
		if ValidNodeSettings(bad) {
			t.Errorf("%s accepted", name)
		}
	}
}
