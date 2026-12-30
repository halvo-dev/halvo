package runtime

import (
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func validSpec() *daemonv1.ServerSpec {
	return &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Image: "halvo/test-server:m1", StartupArgv: []string{"/halvo-test-server"}, Environment: map[string]string{"HALVO_TEST_GREETING": "Halvo test server"}, Limits: &daemonv1.ServerLimits{MemoryBytes: 128 << 20, CpuPercent: 100, DiskBytes: 256 << 20, Pids: 512}, Stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, StopTimeoutSeconds: 30, StartupTimeoutSeconds: 30, Started: &daemonv1.StartedDetection{Substrings: []string{"Halvo test server ready"}}, ContainerPort: 25565}
}

// The filter behind UnsupportedNodeSettings (TASK-0508): it clears exactly the
// named fields, in a copy. This build supports every field (TASK-0560 AC-01),
// so the list is given here.
func TestUnsupportedNodeSettingsAreCleared(t *testing.T) {
	settings := &daemonv1.NodeSettings{SettingsRevision: 7, PullDisabled: true, ConsoleLinesPerSecond: 1000, ConsoleBacklogLines: 1000}
	original := proto.CloneOf(settings)
	got := withoutNodeSettings(settings, []string{"console_lines_per_second", "pids"})
	want := &daemonv1.NodeSettings{SettingsRevision: 7, PullDisabled: true, ConsoleBacklogLines: 1000}
	if !proto.Equal(got, want) || !proto.Equal(settings, original) {
		t.Fatalf("filtered = %v, want %v; snapshot = %v", got, want, settings)
	}
	if withoutNodeSettings(settings, []string{"pids"}) != settings || withoutNodeSettings(nil, []string{"pids"}) != nil {
		t.Fatal("an unaffected snapshot was copied")
	}
	if names := UnsupportedNodeSettings(); len(names) != 0 || SupportedNodeSettings(settings) != settings {
		t.Fatalf("unsupported = %v", names)
	}
	fields := settings.ProtoReflect().Descriptor().Fields()
	for _, name := range unsupportedNodeSettings {
		if fields.ByName(protoreflect.Name(name)) == nil {
			t.Errorf("unknown field %s", name)
		}
	}
}

func TestServerContainerKnobValidation(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	for _, tc := range []struct {
		name string
		set  func(*daemonv1.ServerSpec)
		want string
	}{
		{"omitted defaults", func(*daemonv1.ServerSpec) {}, ""},
		{"explicit defaults", func(s *daemonv1.ServerSpec) {
			s.TmpfsSizeMib, s.TmpfsExec = proto.Uint32(100), proto.Bool(false)
		}, ""},
		{"unlimited swap", func(s *daemonv1.ServerSpec) { s.Limits.SwapMib = -1 }, ""},
		{"positive swap", func(s *daemonv1.ServerSpec) { s.Limits.SwapMib = 1024 }, ""},
		{"negative swap", func(s *daemonv1.ServerSpec) { s.Limits.SwapMib = -2 }, "validation_failed"},
		{"64 GiB and more", func(s *daemonv1.ServerSpec) { s.Limits.MemoryBytes, s.Limits.SwapMib = 65537<<20, 65537 }, ""},
		{"1 TiB", func(s *daemonv1.ServerSpec) { s.Limits.MemoryBytes, s.Limits.SwapMib = 1<<40, 1<<20 }, ""},
		{"oversized memory", func(s *daemonv1.ServerSpec) { s.Limits.MemoryBytes = 1<<40 + 1 }, "validation_failed"},
		{"oversized swap", func(s *daemonv1.ServerSpec) { s.Limits.SwapMib = 1048577 }, "validation_failed"},
		{"inherited pids", func(s *daemonv1.ServerSpec) { s.Limits.Pids = 0 }, ""},
		{"pids override", func(s *daemonv1.ServerSpec) { s.Limits.Pids = 256 }, ""},
		{"labels", func(s *daemonv1.ServerSpec) { s.DockerLabels = map[string]string{"app": "game"} }, ""},
		{"Halvo label", func(s *daemonv1.ServerSpec) {
			s.DockerLabels = map[string]string{"halvo.server_id": s.GetServerId()}
		}, "validation_failed"},
		{"Docker label", func(s *daemonv1.ServerSpec) {
			s.DockerLabels = map[string]string{"com.docker.test": "game"}
		}, "validation_failed"},
		{"containerd label", func(s *daemonv1.ServerSpec) {
			s.DockerLabels = map[string]string{"io.containerd.test": "game"}
		}, "validation_failed"},
		{"OCI label", func(s *daemonv1.ServerSpec) {
			s.DockerLabels = map[string]string{"org.opencontainers.test": "game"}
		}, "validation_failed"},
		{"tmpfs size", func(s *daemonv1.ServerSpec) { s.TmpfsSizeMib = proto.Uint32(200) }, ""},
		{"tmpfs size zero", func(s *daemonv1.ServerSpec) { s.TmpfsSizeMib = proto.Uint32(0) }, "validation_failed"},
		{"tmpfs size too large", func(s *daemonv1.ServerSpec) { s.TmpfsSizeMib = proto.Uint32(4097) }, "validation_failed"},
		{"tmpfs exec", func(s *daemonv1.ServerSpec) { s.TmpfsExec = proto.Bool(true) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := validSpec()
			tc.set(spec)
			code := ""
			if err := policy.Validate(spec); err != nil {
				code = Code(err)
			}
			if code != tc.want {
				t.Fatalf("policy error = %q, want %q", code, tc.want)
			}
		})
	}
}

func TestAttackHostileSpecs(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	base := validSpec()
	if err := policy.Validate(base); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*daemonv1.ServerSpec){"image": func(s *daemonv1.ServerSpec) { s.Image = "attacker/image" }, "path ID": func(s *daemonv1.ServerSpec) { s.ServerId = "../../docker.sock" }, "zero generation": func(s *daemonv1.ServerSpec) { s.Generation = 0 }, "shell": func(s *daemonv1.ServerSpec) { s.StartupArgv = []string{"sh", "-c", "evil"} }, "unknown environment": func(s *daemonv1.ServerSpec) { s.Environment["LD_PRELOAD"] = "evil" }, "nul environment": func(s *daemonv1.ServerSpec) { s.Environment["HALVO_TEST_GREETING"] = "a\x00b" }, "memory lower": func(s *daemonv1.ServerSpec) { s.Limits.MemoryBytes = (128 << 20) - 1 }, "memory upper": func(s *daemonv1.ServerSpec) { s.Limits.MemoryBytes = (1048576 << 20) + 1 }, "cpu lower": func(s *daemonv1.ServerSpec) { s.Limits.CpuPercent = 9 }, "cpu upper": func(s *daemonv1.ServerSpec) { s.Limits.CpuPercent = 6401 }, "disk lower": func(s *daemonv1.ServerSpec) { s.Limits.DiskBytes = 0 }, "pids": func(s *daemonv1.ServerSpec) { s.Limits.Pids = 32769 }, "no stop": func(s *daemonv1.ServerSpec) { s.Stop = nil }, "unspecified stop": func(s *daemonv1.ServerSpec) {
		s.Stop = &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: 0}}
	}, "unknown stop": func(s *daemonv1.ServerSpec) {
		s.Stop = &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: 99}}
	}, "control stop": func(s *daemonv1.ServerSpec) {
		s.Stop = &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop\nkill"}}
	}, "startup deadline": func(s *daemonv1.ServerSpec) { s.StartupTimeoutSeconds = 601 }, "stop deadline": func(s *daemonv1.ServerSpec) { s.StopTimeoutSeconds = 0 }, "empty ready": func(s *daemonv1.ServerSpec) { s.Started = &daemonv1.StartedDetection{} }}
	cases["empty stop"] = func(s *daemonv1.ServerSpec) { s.Stop = &daemonv1.StopMethod{} }
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := proto.Clone(base).(*daemonv1.ServerSpec)
			mutate(s)
			if policy.Validate(s) == nil {
				t.Fatal("hostile spec accepted")
			}
		})
	}
	for _, line := range []string{"", "stop\n", "a\t", "a\x7f", "\xff"} {
		if ValidLine(line) {
			t.Fatalf("accepted %q", line)
		}
	}
}

// Every stop method of the contract is accepted, with every signal of it.
//
// Task: TASK-0556 AC-01
func TestStopMethods(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	stops := map[string]*daemonv1.StopMethod{
		"native":  {Method: &daemonv1.StopMethod_Native{Native: &daemonv1.NativeStop{}}},
		"command": {Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}},
	}
	for number, name := range daemonv1.StopSignal_name {
		if number != 0 {
			stops[name] = &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: daemonv1.StopSignal(number)}}
		}
	}
	for name, stop := range stops {
		s := validSpec()
		s.Stop = stop
		if err := policy.Validate(s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
