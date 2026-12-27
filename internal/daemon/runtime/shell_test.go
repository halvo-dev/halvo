package runtime

import (
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

// shellSpec is a shell-mode server with a writable installer.
func shellSpec() *daemonv1.ServerSpec {
	s := validSpec()
	s.StartupMode = daemonv1.StartupMode_STARTUP_MODE_SHELL
	s.StartupArgv = []string{`./RustDedicated +server.port {{server.container_port}} "{{var.HALVO_TEST_GREETING}}" && echo $(date) ${HALVO_TEST_GREETING}`}
	s.Install = &daemonv1.InstallSpec{Image: s.GetImage(), Shell: daemonv1.InstallShell_INSTALL_SHELL_BASH, Script: "apt-get update\n", TimeoutSeconds: 600, Rootfs: daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE}
	return s
}

// D72: the daemon checks the startup mode and the installer rootfs itself,
// whatever the panel sends. No value reads as argv and read-only, a value it
// does not know is refused, and no mode falls back to the other.
//
// Task: TASK-0555 AC-02
// Task: TASK-0555 AC-03
// AC: SPEC-0002 AC-56
func TestAttackStartupModePolicy(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	type mutation = func(*daemonv1.ServerSpec)
	line := func(argv ...string) mutation { return func(s *daemonv1.ServerSpec) { s.StartupArgv = argv } }
	for name, c := range map[string]struct {
		mutate mutation
		code   string
	}{
		"shell mode":                      {func(*daemonv1.ServerSpec) {}, ""},
		"shell with tab":                  {line("a\tb"), ""},
		"a program the argv rule refuses": {line("bash -c 'exec ./start'"), ""},

		"two templates":            {line("./start", "--port"), "validation_failed"},
		"no template":              {line(), "validation_failed"},
		"empty line":               {line(""), "validation_failed"},
		"blank line":               {line(" \t"), "validation_failed"},
		"newline":                  {line("./start\nid"), "validation_failed"},
		"carriage return":          {line("./start\rid"), "validation_failed"},
		"NUL":                      {line("./start\x00PATH=/x"), "validation_failed"},
		"escape":                   {line("./start \x1b[2J"), "validation_failed"},
		"line over the limit":      {line(strings.Repeat("a", egg.MaxTemplateBytes+1)), "template_invalid"},
		"daemon configuration":     {line("./start {{config.token}}"), "template_invalid"},
		"environment form":         {line("./start {{HALVO_TEST_GREETING}}"), "template_invalid"},
		"undeclared variable":      {line("./start {{var.MISSING}}"), "template_invalid"},
		"planner splice":           {line("java {{JVM_OPTS}} -jar x"), "template_invalid"},
		"nested placeholder":       {line("{{var.{{var.HALVO_TEST_GREETING}}}}"), "template_invalid"},
		"untrusted image":          {func(s *daemonv1.ServerSpec) { s.Image = "attacker/image" }, "image_not_allowed"},
		"startup line as variable": {func(s *daemonv1.ServerSpec) { s.Environment["STARTUP"] = "id" }, "validation_failed"},
		"a runtime": {func(s *daemonv1.ServerSpec) {
			s.Runtime, s.Jvm = daemonv1.EggRuntime_EGG_RUNTIME_JVM, &daemonv1.JvmSettings{Mode: daemonv1.JvmMode_JVM_MODE_PROFILE, JavaMajor: 21}
		}, "validation_failed"},
		"unknown mode":        {func(s *daemonv1.ServerSpec) { s.StartupMode = 3 }, "validation_failed"},
		"unknown mode, argv":  {func(s *daemonv1.ServerSpec) { s.StartupMode, s.StartupArgv = 3, []string{"/halvo-test-server"} }, "validation_failed"},
		"shell line, no mode": {func(s *daemonv1.ServerSpec) { s.StartupMode = 0 }, "validation_failed"},
		"shell line, argv":    {func(s *daemonv1.ServerSpec) { s.StartupMode = daemonv1.StartupMode_STARTUP_MODE_ARGV }, "validation_failed"},
		"unknown rootfs":      {func(s *daemonv1.ServerSpec) { s.Install.Rootfs = 3 }, "validation_failed"},

		"no mode":   {func(s *daemonv1.ServerSpec) { s.StartupMode, s.StartupArgv = 0, []string{"/halvo-test-server"} }, ""},
		"no rootfs": {func(s *daemonv1.ServerSpec) { s.Install.Rootfs = 0 }, ""},
		"read-only": {func(s *daemonv1.ServerSpec) { s.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY }, ""},
	} {
		s := shellSpec()
		c.mutate(s)
		code := ""
		if err := policy.Validate(s); err != nil {
			code = Code(err)
		}
		if code != c.code {
			t.Errorf("%s: %q, want %q", name, code, c.code)
		}
	}
}

// D66: a variable that changes how a shell starts or expands is refused in
// shell mode and with a writable installer. Eggs with neither keep it, so no
// stored egg becomes invalid.
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-56
func TestAttackShellSensitiveVariables(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	reserved := map[string]bool{}
	for _, name := range egg.ReservedEnv() {
		reserved[name] = true // refused for every egg
	}
	names := egg.ShellReservedEnv()
	if len(names) < 13 {
		t.Fatalf("shell_reserved_env = %q", names)
	}
	argv := func(s *daemonv1.ServerSpec) { s.StartupMode, s.StartupArgv = 0, []string{"/halvo-test-server"} }
	for _, name := range names {
		for _, c := range []struct {
			what    string
			mutate  func(*daemonv1.ServerSpec)
			refused bool
		}{
			{"shell mode", func(s *daemonv1.ServerSpec) { s.Install = nil }, true},
			{"writable installer", argv, true},
			{"argv mode", func(s *daemonv1.ServerSpec) { argv(s); s.Install.Rootfs = 0 }, reserved[name]},
		} {
			s := shellSpec()
			c.mutate(s)
			if err := policy.Validate(s); err != nil {
				t.Fatalf("%s without the variable: %v", c.what, err)
			}
			s.Environment[name] = "$(id)"
			err := policy.Validate(s)
			if (err != nil) != c.refused || err != nil && Code(err) != "validation_failed" {
				t.Errorf("%s with %s: %v, refused should be %v", c.what, name, err, c.refused)
			}
		}
	}
}

// A shell-mode spec passes only with one line, no runtime and none of the
// reserved names, whatever a panel puts into the other fields.
func checkShellSpec(t *testing.T, policy Policy, s *daemonv1.ServerSpec, line string) {
	t.Helper()
	s = proto.CloneOf(s)
	s.StartupMode, s.StartupArgv = daemonv1.StartupMode_STARTUP_MODE_SHELL, []string{line}
	if policy.Validate(s) != nil {
		return
	}
	if strings.ContainsAny(line, "\x00\r\n") || strings.TrimSpace(line) == "" || s.GetRuntime() != daemonv1.EggRuntime_EGG_RUNTIME_NONE || !policy.Images.Allowed(s.GetImage()) {
		t.Fatalf("accepted the line %q, runtime %v, image %q", line, s.GetRuntime(), s.GetImage())
	}
	for _, name := range append(egg.ReservedEnv(), egg.ShellReservedEnv()...) {
		if _, ok := s.GetEnvironment()[name]; ok {
			t.Fatalf("accepted the reserved name %s in shell mode", name)
		}
	}
}
