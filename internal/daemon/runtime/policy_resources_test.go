package runtime

import (
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

// jvmSpec is a valid runtime-jvm spec (Java 21, 8 GiB, 400 %).
func jvmSpec() *daemonv1.ServerSpec {
	s := validSpec()
	s.Runtime = daemonv1.EggRuntime_EGG_RUNTIME_JVM
	s.Jvm = &daemonv1.JvmSettings{Mode: daemonv1.JvmMode_JVM_MODE_AUTO, JavaMajor: 21}
	s.StartupArgv = []string{"java", "{{JVM_OPTS}}", "-jar", "server.jar", "nogui"}
	s.Limits.MemoryBytes = 8192 << 20
	s.Limits.CpuPercent = 400
	return s
}

// SPEC-0004 AC-18, AC-25, AC-48 (policy part), T-P04: a manipulated panel
// cannot get a splice, flags, CPUs or unlimited CPU past the daemon policy.
// AC: SPEC-0004 AC-18
// AC: SPEC-0004 AC-25
// AC: SPEC-0004 AC-48
func TestAttackResourceSpecs(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	if err := policy.Validate(jvmSpec()); err != nil {
		t.Fatal(err)
	}
	accepted := map[string]func(*daemonv1.ServerSpec){
		"cpu 6400": func(s *daemonv1.ServerSpec) { s.Limits.CpuPercent = 6400 },
		"profile g1": func(s *daemonv1.ServerSpec) {
			s.Jvm.Mode, s.Jvm.Profile = daemonv1.JvmMode_JVM_MODE_PROFILE, "g1-aikar"
		},
		"mode off owned": func(s *daemonv1.ServerSpec) {
			s.Jvm.Mode, s.Jvm.ExtraFlags = daemonv1.JvmMode_JVM_MODE_OFF, []string{"-Xmx2G", "-XX:+UseZGC"}
		},
		"extra flag":     func(s *daemonv1.ServerSpec) { s.Jvm.ExtraFlags = []string{"-Dpaper.x=1"} },
		"unlimited cpu":  func(s *daemonv1.ServerSpec) { s.Limits.UnlimitedCpu = true },
		"unlimited disk": func(s *daemonv1.ServerSpec) { s.Limits.UnlimitedDisk = true },
		"dedicated": func(s *daemonv1.ServerSpec) {
			s.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{2, 3, 4, 5}}
		},
		"dedicated smt": func(s *daemonv1.ServerSpec) {
			s.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{0, 1, 2, 3, 4, 5, 6, 7}}
		},
		"dedicated stale": func(s *daemonv1.ServerSpec) {
			s.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED}
		},
		"flags before jvm": func(s *daemonv1.ServerSpec) {
			s.StartupArgv = []string{"java", "-Dfoo=1", "{{JVM_OPTS}}", "-jar", "x.jar"}
		},
	}
	for name, mutate := range accepted {
		s := proto.Clone(jvmSpec()).(*daemonv1.ServerSpec)
		mutate(s)
		if err := policy.Validate(s); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	hostile := map[string]func(*daemonv1.ServerSpec){
		"cpu 6401":             func(s *daemonv1.ServerSpec) { s.Limits.CpuPercent = 6401 },
		"runtime unspecified":  func(s *daemonv1.ServerSpec) { s.Runtime = 0 },
		"runtime unknown":      func(s *daemonv1.ServerSpec) { s.Runtime = 9 },
		"jvm settings missing": func(s *daemonv1.ServerSpec) { s.Jvm = nil },
		"jvm settings without": func(s *daemonv1.ServerSpec) { s.Runtime = daemonv1.EggRuntime_EGG_RUNTIME_NONE },
		"jvm mode unspecified": func(s *daemonv1.ServerSpec) { s.Jvm.Mode = 0 },
		"java major":           func(s *daemonv1.ServerSpec) { s.Jvm.JavaMajor = 7 },
		"profile in auto":      func(s *daemonv1.ServerSpec) { s.Jvm.Profile = "zgc" },
		"profile unknown":      func(s *daemonv1.ServerSpec) { s.Jvm.Mode, s.Jvm.Profile = daemonv1.JvmMode_JVM_MODE_PROFILE, "evil" },
		"zgc on java 17": func(s *daemonv1.ServerSpec) {
			s.Jvm.Mode, s.Jvm.Profile, s.Jvm.JavaMajor = daemonv1.JvmMode_JVM_MODE_PROFILE, "zgc", 17
		},
		"memory below 1024": func(s *daemonv1.ServerSpec) { s.Limits.MemoryBytes = 1023 << 20 },
		"no splice":         func(s *daemonv1.ServerSpec) { s.StartupArgv = []string{"java", "-jar", "x.jar"} },
		"two splices":       func(s *daemonv1.ServerSpec) { s.StartupArgv = []string{"java", "{{JVM_OPTS}}", "{{JVM_OPTS}}", "-jar"} },
		"splice after jar":  func(s *daemonv1.ServerSpec) { s.StartupArgv = []string{"java", "-jar", "x.jar", "{{JVM_OPTS}}"} },
		"embedded splice":   func(s *daemonv1.ServerSpec) { s.StartupArgv = []string{"java", "-x{{JVM_OPTS}}"} },
		"owned flag in egg": func(s *daemonv1.ServerSpec) {
			s.StartupArgv = []string{"java", "-Xmx4G", "{{JVM_OPTS}}", "-jar", "x.jar"}
		},
		"owned template": func(s *daemonv1.ServerSpec) {
			s.StartupArgv = []string{"java", "{{JVM_OPTS}}", "-XX:MaxRAMPercentage={{var.HALVO_TEST_GREETING}}"}
		},
		"option file in egg": func(s *daemonv1.ServerSpec) { s.StartupArgv = []string{"java", "{{JVM_OPTS}}", "@args.txt"} },
		"owned extra flag":   func(s *daemonv1.ServerSpec) { s.Jvm.ExtraFlags = []string{"-Xmx99G"} },
		"error command":      func(s *daemonv1.ServerSpec) { s.Jvm.ExtraFlags = []string{"-XX:OnOutOfMemoryError=kill"} },
		"option file extra": func(s *daemonv1.ServerSpec) {
			s.Jvm.Mode, s.Jvm.ExtraFlags = daemonv1.JvmMode_JVM_MODE_OFF, []string{"-XX:VMOptionsFile=/home/container/x"}
		},
		"extra flag whitespace":  func(s *daemonv1.ServerSpec) { s.Jvm.ExtraFlags = []string{"-Dx= y"} },
		"too many flags":         func(s *daemonv1.ServerSpec) { s.Jvm.ExtraFlags = make([]string, 33) },
		"splice without runtime": func(s *daemonv1.ServerSpec) { s.Runtime, s.Jvm = daemonv1.EggRuntime_EGG_RUNTIME_NONE, nil },
		"JAVA_TOOL_OPTIONS":      func(s *daemonv1.ServerSpec) { s.Environment["JAVA_TOOL_OPTIONS"] = "-Xmx99G" },
		"JDK_JAVA_OPTIONS":       func(s *daemonv1.ServerSpec) { s.Environment["JDK_JAVA_OPTIONS"] = "-Xmx99G" },
		"_JAVA_OPTIONS":          func(s *daemonv1.ServerSpec) { s.Environment["_JAVA_OPTIONS"] = "-Xmx99G" },
		"cpu unspecified":        func(s *daemonv1.ServerSpec) { s.Cpu = nil },
		"shared with cpus":       func(s *daemonv1.ServerSpec) { s.Cpu.DedicatedCpus = []uint32{1} },
		"dedicated unlimited": func(s *daemonv1.ServerSpec) {
			s.Limits.UnlimitedCpu = true
			s.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{0, 1, 2, 3}}
		},
		"dedicated percent": func(s *daemonv1.ServerSpec) {
			s.Limits.CpuPercent = 350
			s.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{0, 1, 2, 3}}
		},
		"dedicated too few cpus": func(s *daemonv1.ServerSpec) {
			s.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{0, 1}}
		},
		"dedicated duplicate cpu": func(s *daemonv1.ServerSpec) {
			s.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{0, 0, 1, 2}}
		},
		"cpu mode unknown": func(s *daemonv1.ServerSpec) { s.Cpu.Mode = 7 },
	}
	for name, mutate := range hostile {
		s := proto.Clone(jvmSpec()).(*daemonv1.ServerSpec)
		mutate(s)
		if policy.Validate(s) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// The JVM environment names are refused for eggs without runtime too.
	s := validSpec()
	s.Environment["JAVA_TOOL_OPTIONS"] = "-javaagent:/home/container/x.jar"
	if policy.Validate(s) == nil {
		t.Error("JAVA_TOOL_OPTIONS accepted for an egg without runtime")
	}
}
