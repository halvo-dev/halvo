package runtime

import (
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

// programRuleTable is the program part of AC-46 / AC-52 as amended by D56:
// the same cases the importer and the panel validator test, with the daemon
// policy's result.
var programRuleTable = []struct {
	argv  []string
	allow bool
}{
	{[]string{"{{var.JAVA}}", "-jar"}, false},
	{[]string{"java{{var.X}}"}, false},
	{[]string{"java -jar"}, false},
	{[]string{"../java"}, false},
	{[]string{"/usr/../bin/java"}, false},
	{[]string{"/usr/./bin/java"}, false},
	{[]string{"./"}, false},
	{[]string{"/"}, false},
	{[]string{"//bin/java"}, false},
	{[]string{"/bin/java/"}, false},
	{[]string{"ja\x00va"}, false},
	{[]string{"ja\tva"}, false},
	{[]string{"java$"}, false},
	{[]string{""}, false},
	{[]string{"sh", "-c", "x"}, false},
	{[]string{"bash"}, false},
	{[]string{"dash"}, false},
	{[]string{"ash"}, false},
	{[]string{"zsh"}, false},
	{[]string{"ksh"}, false},
	{[]string{"mksh"}, false},
	{[]string{"csh"}, false},
	{[]string{"tcsh"}, false},
	{[]string{"fish"}, false},
	{[]string{"/bin/sh", "-c", "…"}, false},
	{[]string{"/bin/bash"}, false},
	{[]string{"/usr/bin/dash"}, false},
	{[]string{"/bin/ash"}, false},
	{[]string{"/usr/bin/zsh"}, false},
	{[]string{"/bin/ksh"}, false},
	{[]string{"/bin/mksh"}, false},
	{[]string{"/bin/csh"}, false},
	{[]string{"/bin/tcsh"}, false},
	{[]string{"/usr/bin/fish"}, false},
	{[]string{"./sh"}, false},
	{[]string{"busybox", "sh"}, false},
	{[]string{"/bin/busybox", "ash", "-c", "x"}, false},
	{[]string{"busybox", "/bin/sh"}, false},
	{[]string{"env", "sh"}, false},
	{[]string{"env", "-i", "FOO=1", "bash"}, false},
	{[]string{"env", "busybox", "ash"}, false},
	{[]string{"env", "-S", "sh -c x"}, false},
	{[]string{"env", "--split-string=sh -c x"}, false},
	{[]string{"env", "-iS", "sh -c x"}, false},
	{[]string{"env", "env", "java"}, false},
	{[]string{"/usr/bin/env", "/bin/sh"}, false},
	// D56: env and busybox are rejected outright; wrappers are not parsed.
	{[]string{"busybox", "env", "sh"}, false},
	{[]string{"env", "-u", "UNUSED", "sh", "-c", "x"}, false},
	{[]string{"env", "{{var.X}}", "-c", "x"}, false},
	{[]string{"busybox", "{{var.X}}", "-c", "x"}, false},
	{[]string{"env", "--chdir", "/tmp", "bash"}, false},
	{[]string{"env", "--", "sh"}, false},
	{[]string{"env", "-i", "java"}, false},
	{[]string{"env", "A=1", "java"}, false},
	{[]string{"env"}, false},
	{[]string{"/usr/bin/env", "java"}, false},
	{[]string{"busybox", "httpd"}, false},
	{[]string{"/bin/busybox"}, false},
	// D57: wrappers anywhere, code-evaluation options with a placeholder.
	{[]string{"timeout", "10", "sh", "-c", "x"}, false},
	{[]string{"nohup", "bash", "-c", "x"}, false},
	{[]string{"/usr/bin/nice", "/bin/dash", "-c", "x"}, false},
	{[]string{"setsid", "/usr/bin/env", "java"}, false},
	{[]string{"stdbuf", "-o0", "busybox", "ash"}, false},
	{[]string{"xargs", "-0", "zsh"}, false},
	{[]string{"chroot", "/", "fish"}, false},
	{[]string{"python3", "-c", "{{var.X}}"}, false},
	{[]string{"node", "-e", "{{var.X}}"}, false},
	{[]string{"perl", "-E", "say {{var.X}}"}, false},
	{[]string{"node", "--eval", "{{var.X}}"}, false},
	{[]string{"pwsh", "--command", "{{var.X}}"}, false},
	{[]string{"php", "-r", "{{var.X}}"}, false},
	{[]string{"tool", "--exec", "{{var.X}}"}, false},
	{[]string{"java", "-jar", "{{var.X}}"}, true},
	{[]string{"python3", "-c", "print(1)"}, true},
	{[]string{"python3", "-c", "print(1)", "{{var.X}}"}, true},
	{[]string{"java", "-Dshell=sh", "-jar", "server.jar"}, true},
	// Accepted.
	{[]string{"java", "-jar", "server.jar"}, true},
	{[]string{"./bedrock_server"}, true},
	{[]string{"/usr/bin/java"}, true},
	{[]string{"/halvo-test-server"}, true},
	{[]string{"Sh"}, true},          // names compare exactly (rule 5)
	{[]string{"java", "sh"}, false}, // D57 a: an interpreter anywhere
	{[]string{"java", "{{var.X}}"}, true},
	{[]string{"python3.12"}, true},
	{[]string{"g++"}, true},
}

// AC-52, AC-46 (daemon policy part), D56, D57.
// AC: SPEC-0002 AC-46
// AC: SPEC-0002 AC-52
func TestProgramRule(t *testing.T) {
	for _, c := range programRuleTable {
		if got := ProgramAllowed(c.argv); got != c.allow {
			t.Errorf("ProgramAllowed(%q) = %v, want %v", c.argv, got, c.allow)
		}
	}
}

// AC-52: a manipulated panel's shell argv never passes the policy, so it
// never reaches Docker (docker.Create validates first, see docker tests).
// AC: SPEC-0002 AC-52
func TestPolicyRejectsShellArgv(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	for _, c := range programRuleTable {
		s := validSpec()
		s.StartupArgv = c.argv
		err := policy.Validate(s)
		if c.allow {
			if err != nil && Code(err) != "template_invalid" {
				t.Errorf("%q: %v", c.argv, err)
			}
			continue
		}
		if Code(err) != "validation_failed" {
			t.Errorf("%q: %v, want validation_failed", c.argv, err)
		}
	}
}

// AC-32: reserved environment keys, empty argv, bad regexes, oversized
// environments, UNSPECIFIED enums, config paths and install specs.
// AC: SPEC-0002 AC-32
func TestPolicyEggRules(t *testing.T) {
	policy, err := NewPolicy([]string{"halvo/test-server:m1", "halvo/test-installer:m2"}, []string{"ghcr.io/pterodactyl/yolks:"})
	if err != nil {
		t.Fatal(err)
	}
	egg := func() *daemonv1.ServerSpec {
		s := validSpec()
		s.ConfigFiles = []*daemonv1.ConfigFile{{Path: "server.properties", Parser: daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES, Create: true, Edits: []*daemonv1.ConfigEdit{{Key: "server-port", Value: "{{server.container_port}}", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO}}}}
		s.Install = &daemonv1.InstallSpec{Image: "halvo/test-installer:m2", Shell: daemonv1.InstallShell_INSTALL_SHELL_ASH, Script: "echo hi\n", TimeoutSeconds: 60}
		s.Environment["HIDDEN"] = "x"
		s.RedactedVariables = []string{"HIDDEN"}
		return s
	}
	if err = policy.Validate(egg()); err != nil {
		t.Fatal(err)
	}
	pulled := egg()
	pulled.Image = "ghcr.io/pterodactyl/yolks:java_21"
	if err = policy.Validate(pulled); err != nil {
		t.Fatal(err)
	}
	for _, w := range []uint32{0, 10, 500, 1000} {
		weighted := egg()
		weighted.IoWeight = w
		if err = policy.Validate(weighted); err != nil {
			t.Fatal("io_weight", w, err)
		}
	}
	cases := map[string]struct {
		mutate func(*daemonv1.ServerSpec)
		code   string
	}{
		"reserved env":        {func(s *daemonv1.ServerSpec) { s.Environment["SERVER_PORT"] = "1" }, "validation_failed"},
		"reserved LD_PRELOAD": {func(s *daemonv1.ServerSpec) { s.Environment["LD_PRELOAD"] = "/x.so" }, "validation_failed"},
		"lowercase env":       {func(s *daemonv1.ServerSpec) { s.Environment["path"] = "x" }, "validation_failed"},
		"control char value":  {func(s *daemonv1.ServerSpec) { s.Environment["A"] = "a\nb" }, "validation_failed"},
		"value over 4 KiB":    {func(s *daemonv1.ServerSpec) { s.Environment["A"] = strings.Repeat("a", 4097) }, "validation_failed"},
		"65 keys": {func(s *daemonv1.ServerSpec) {
			for i := 0; i < 65; i++ {
				s.Environment["K"+strings.Repeat("A", i)] = "v"
			}
		}, "validation_failed"},
		"oversized environment": {func(s *daemonv1.ServerSpec) {
			for i := 0; i < 40; i++ {
				s.Environment["K"+strings.Repeat("A", i)] = strings.Repeat("v", 4000)
			}
		}, "validation_failed"},
		"empty argv":            {func(s *daemonv1.ServerSpec) { s.StartupArgv = nil }, "validation_failed"},
		"65 argv":               {func(s *daemonv1.ServerSpec) { s.StartupArgv = append([]string{"java"}, make([]string, 64)...) }, "validation_failed"},
		"undeclared var":        {func(s *daemonv1.ServerSpec) { s.StartupArgv = []string{"java", "{{var.NOPE}}"} }, "template_invalid"},
		"template syntax":       {func(s *daemonv1.ServerSpec) { s.StartupArgv = []string{"java", "{{server.id"} }, "template_invalid"},
		"bad regex":             {func(s *daemonv1.ServerSpec) { s.Started.Regexes = []string{"(("} }, "validation_failed"},
		"no started":            {func(s *daemonv1.ServerSpec) { s.Started = nil }, "validation_failed"},
		"pattern with started":  {func(s *daemonv1.ServerSpec) { s.StartedPattern = "x" }, "validation_failed"},
		"9 substrings":          {func(s *daemonv1.ServerSpec) { s.Started.Substrings = make([]string, 9) }, "validation_failed"},
		"port below 1024":       {func(s *daemonv1.ServerSpec) { s.ContainerPort = 80 }, "validation_failed"},
		"unspecified parser":    {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Parser = 0 }, "validation_failed"},
		"unspecified type":      {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].Type = 0 }, "validation_failed"},
		"unknown type":          {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].Type = 9 }, "validation_failed"},
		"absolute config path":  {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Path = "/etc/passwd" }, "validation_failed"},
		"dotdot config path":    {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Path = "a/../../x" }, "validation_failed"},
		"templated config path": {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Path = "{{var.A}}.yml" }, "validation_failed"},
		"shell var config path": {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Path = "${A}.yml" }, "validation_failed"},
		"backslash config path": {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Path = "a\\b" }, "validation_failed"},
		"duplicate config path": {func(s *daemonv1.ServerSpec) { s.ConfigFiles = append(s.ConfigFiles, s.ConfigFiles[0]) }, "validation_failed"},
		"invalid dot path": {func(s *daemonv1.ServerSpec) {
			s.ConfigFiles[0].Parser = daemonv1.ConfigParser_CONFIG_PARSER_JSON
			s.ConfigFiles[0].Edits[0].Key = `a\b`
		}, "validation_failed"},
		"edit template invalid":   {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].Value = "{{config.token}}" }, "template_invalid"},
		"no edits":                {func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits = nil }, "validation_failed"},
		"untrusted install image": {func(s *daemonv1.ServerSpec) { s.Install.Image = "evil/installer:1" }, "image_not_allowed"},
		"unspecified shell":       {func(s *daemonv1.ServerSpec) { s.Install.Shell = 0 }, "validation_failed"},
		"script with CR":          {func(s *daemonv1.ServerSpec) { s.Install.Script = "echo\r\n" }, "validation_failed"},
		"empty script":            {func(s *daemonv1.ServerSpec) { s.Install.Script = "" }, "validation_failed"},
		"install timeout":         {func(s *daemonv1.ServerSpec) { s.Install.TimeoutSeconds = 59 }, "validation_failed"},
		"redacted unknown":        {func(s *daemonv1.ServerSpec) { s.RedactedVariables = []string{"NOPE"} }, "validation_failed"},
		"prefix-lookalike image":  {func(s *daemonv1.ServerSpec) { s.Image = "ghcr.io/pterodactyl/yolks-evil:x" }, "image_not_allowed"},
		"io weight below 10":      {func(s *daemonv1.ServerSpec) { s.IoWeight = 9 }, "validation_failed"},
		"io weight above 1000":    {func(s *daemonv1.ServerSpec) { s.IoWeight = 1001 }, "validation_failed"},
	}
	for name, c := range cases {
		s := proto.Clone(egg()).(*daemonv1.ServerSpec)
		c.mutate(s)
		if got := Code(policy.Validate(s)); got != c.code {
			t.Errorf("%s: %s, want %s", name, got, c.code)
		}
	}
	// SPEC-0014 D56: a parser value this daemon has no editor for is
	// accepted (the start skips the file with config_patch_failed); the rest
	// of the entry stays bounded.
	for _, parser := range []daemonv1.ConfigParser{daemonv1.ConfigParser_CONFIG_PARSER_INI, daemonv1.ConfigParser_CONFIG_PARSER_XML, daemonv1.ConfigParser_CONFIG_PARSER_TOML, 99} {
		if _, known := ConfigParser(parser); known {
			continue // mapped by TASK-0133; then it is no longer unknown
		}
		if !UnknownConfigParser(parser) {
			t.Errorf("%v: not unknown", parser)
		}
		s := egg()
		s.ConfigFiles[0].Parser = parser
		s.ConfigFiles[0].Edits[0].Key = "section.key"
		if err := policy.Validate(s); err != nil {
			t.Errorf("unknown parser %v refused: %v", parser, err)
		}
		for name, mutate := range map[string]func(*daemonv1.ServerSpec){
			"bad path":    func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Path = "/etc/passwd" },
			"empty key":   func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].Key = "" },
			"long key":    func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].Key = strings.Repeat("k", 256) },
			"no edits":    func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits = nil },
			"bad type":    func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].Type = 0 },
			"bad value":   func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].Value = "{{config.token}}" },
			"invalid key": func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].Key = "\xff" },
		} {
			bad := proto.Clone(s).(*daemonv1.ServerSpec)
			mutate(bad)
			if policy.Validate(bad) == nil {
				t.Errorf("unknown parser %v, %s: accepted", parser, name)
			}
		}
	}
	if UnknownConfigParser(daemonv1.ConfigParser_CONFIG_PARSER_UNSPECIFIED) || UnknownConfigParser(daemonv1.ConfigParser_CONFIG_PARSER_YAML) {
		t.Error("UNSPECIFIED or a mapped parser counted as unknown")
	}
}

// AC-34: FuzzServerSpecPolicy never panics, and every accepted spec has a
// trusted image, a program that passes the rule, renderable templates and no
// reserved environment key.
// AC: SPEC-0002 AC-34
func FuzzServerSpecPolicy(f *testing.F) {
	policy, err := NewPolicy([]string{"halvo/test-server:m1"}, []string{"ghcr.io/pterodactyl/yolks:"})
	if err != nil {
		f.Fatal(err)
	}
	seed, err := proto.Marshal(validSpec())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed, "/bin/sh", "{{var.HALVO_TEST_GREETING}}", "LD_PRELOAD", "x")
	f.Add(seed, "java", "{{server.id}}", "A", "{{")
	f.Add(seed, "env", "-S", "SERVER_PORT", "busybox")
	f.Add(seed, "exec ./start {{var.A}} && id", "", "BASH_ENV", "$(id)")
	f.Fuzz(func(t *testing.T, raw []byte, argv0, argv1, key, value string) {
		var s daemonv1.ServerSpec
		if proto.Unmarshal(raw, &s) != nil {
			return
		}
		s.StartupArgv = append([]string{argv0, argv1}, s.StartupArgv...)
		if s.Environment == nil {
			s.Environment = map[string]string{}
		}
		s.Environment[key] = value
		checkShellSpec(t, policy, &s, argv0) // SPEC-0002 AC-56
		if policy.Validate(&s) != nil {
			return
		}
		if !policy.Images.Allowed(s.GetImage()) || !ProgramAllowed(s.GetStartupArgv()) {
			t.Fatal("accepted an untrusted image or program")
		}
		for k := range s.GetEnvironment() {
			for _, r := range []string{"PATH", "LD_PRELOAD", "SERVER_PORT", "HOME"} {
				if k == r {
					t.Fatalf("accepted reserved key %s", k)
				}
			}
		}
	})
}
