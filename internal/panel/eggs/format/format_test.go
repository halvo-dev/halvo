package format_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

func ptr[T any](v T) *T { return &v }

// base is a valid definition that uses every part of the format.
func base() format.Definition {
	return format.Definition{
		Format: format.FormatV1, Name: "Paper", Author: "test@example.test", Description: "A Paper server.",
		Tags: []string{"minecraft"}, Features: []string{"eula"},
		Images:             []format.Image{{Label: "Java 21", Ref: "ghcr.io/pterodactyl/yolks:java_21"}},
		Startup:            []format.StartupCommand{{Label: "Default", Argv: []string{"java", "-Xmx{{server.memory_mib}}M", "-jar", "{{var.SERVER_JARFILE}}"}}},
		DefaultPort:        25565,
		Stop:               format.Stop{Kind: "command", Command: ptr("stop")},
		StopTimeoutSeconds: 30, StartupTimeoutSeconds: 300,
		Started: format.Started{Substrings: []string{")! For help, type "}, Regexes: []string{}},
		ConfigFiles: []format.ConfigFile{{Path: "server.properties", Parser: "properties", Create: true, Edits: []format.ConfigEdit{
			{Key: "server-port", Value: "{{server.container_port}}", Type: "auto"},
			{Key: "motd", Value: "a", Type: "string", WhenCurrentEquals: ptr("b")},
		}}},
		Install: &format.Install{Image: "ghcr.io/pterodactyl/installers:alpine", Shell: "ash", Script: "#!/bin/ash\necho ok\n", TimeoutSeconds: 1800},
		Variables: []format.Variable{
			{EnvName: "SERVER_JARFILE", Name: "Server jar", Default: "server.jar", UserAccess: "read",
				Rules: format.Rules{Type: "string", Required: true, MaxLength: ptr[int64](64), Patterns: []string{`^[\w.-]+\.jar$`}}},
			{EnvName: "BUILD", Name: "Build", Default: "latest", UserAccess: "write",
				Rules: format.Rules{Type: "string", Required: false}},
			{EnvName: "PORT2", Name: "Port", Default: "25566", UserAccess: "write",
				Rules: format.Rules{Type: "integer", Required: true, Minimum: ptr[int64](1024), Maximum: ptr[int64](65535)}},
			{EnvName: "EULA", Name: "EULA", Default: "false", UserAccess: "write",
				Rules: format.Rules{Type: "boolean", Required: true, TrueValue: ptr("true"), FalseValue: ptr("false")}},
			{EnvName: "MODE", Name: "Mode", Default: "a", UserAccess: "hidden",
				Rules: format.Rules{Type: "enum", Required: true, Values: []string{"a", "b"}}},
		},
		FileDenylist: []string{"*.jar"},
	}
}

func pointers(errs []problem.FieldError) []string {
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, e.Pointer)
	}
	return out
}

func TestBaseIsValid(t *testing.T) {
	if errs := format.Validate(base()); len(errs) > 0 {
		t.Fatalf("base definition invalid: %v", pointers(errs))
	}
}

// AC-04: every schema bound of § Contract delta at its maximum is accepted
// and at maximum + 1 rejected with its JSON Pointer.
// AC: SPEC-0002 AC-04
func TestValidateBounds(t *testing.T) {
	s := strings.Repeat
	cases := []struct {
		name    string
		ok, bad func(d *format.Definition)
		pointer string
	}{
		{"name chars", func(d *format.Definition) { d.Name = s("ä", 64) }, func(d *format.Definition) { d.Name = s("ä", 65) }, "/name"},
		{"name empty", func(d *format.Definition) { d.Name = "n" }, func(d *format.Definition) { d.Name = "" }, "/name"},
		{"author bytes", func(d *format.Definition) { d.Author = s("a", 254) }, func(d *format.Definition) { d.Author = s("a", 255) }, "/author"},
		{"description bytes", func(d *format.Definition) { d.Description = s("a", 4096) }, func(d *format.Definition) { d.Description = s("a", 4097) }, "/description"},
		{"tags count", func(d *format.Definition) { d.Tags = nTags(16) }, func(d *format.Definition) { d.Tags = nTags(17) }, "/tags"},
		{"tag length", func(d *format.Definition) { d.Tags = []string{s("a", 32)} }, func(d *format.Definition) { d.Tags = []string{s("a", 33)} }, "/tags/0"},
		{"features count", func(d *format.Definition) { d.Features = slices.Clone(format.Features) }, func(d *format.Definition) { d.Features = append(slices.Clone(format.Features), "eula") }, "/features"},
		{"images count", func(d *format.Definition) { d.Images = nImages(16) }, func(d *format.Definition) { d.Images = nImages(17) }, "/images"},
		{"images empty", func(d *format.Definition) { d.Images = nImages(1) }, func(d *format.Definition) { d.Images = nil }, "/images"},
		{"image label", func(d *format.Definition) { d.Images[0].Label = s("l", 64) }, func(d *format.Definition) { d.Images[0].Label = s("l", 65) }, "/images/0/label"},
		{"image ref bytes", func(d *format.Definition) { d.Images[0].Ref = "r/" + s("a", 251) + ":1" }, func(d *format.Definition) { d.Images[0].Ref = "r/" + s("a", 252) + ":1" }, "/images/0/ref"},
		{"startup count", func(d *format.Definition) { d.Startup = nStartup(16) }, func(d *format.Definition) { d.Startup = nStartup(17) }, "/startup"},
		{"startup empty", func(d *format.Definition) { d.Startup = nStartup(1) }, func(d *format.Definition) { d.Startup = nil }, "/startup"},
		{"startup label", func(d *format.Definition) { d.Startup[0].Label = s("l", 64) }, func(d *format.Definition) { d.Startup[0].Label = s("l", 65) }, "/startup/0/label"},
		{"argv count", func(d *format.Definition) { d.Startup[0].Argv = nArgv(64) }, func(d *format.Definition) { d.Startup[0].Argv = nArgv(65) }, "/startup/0/argv"},
		{"argv empty", func(d *format.Definition) { d.Startup[0].Argv = nArgv(1) }, func(d *format.Definition) { d.Startup[0].Argv = nil }, "/startup/0/argv"},
		{"template bytes", func(d *format.Definition) { d.Startup[0].Argv[1] = s("a", 4096) }, func(d *format.Definition) { d.Startup[0].Argv[1] = s("a", 4097) }, "/startup/0/argv/1"},
		{"placeholders", func(d *format.Definition) { d.Startup[0].Argv[1] = s("{{server.id}}", 64) }, func(d *format.Definition) { d.Startup[0].Argv[1] = s("{{server.id}}", 65) }, "/startup/0/argv/1"},
		{"default_port low", func(d *format.Definition) { d.DefaultPort = 1024 }, func(d *format.Definition) { d.DefaultPort = 1023 }, "/default_port"},
		{"default_port high", func(d *format.Definition) { d.DefaultPort = 65535 }, func(d *format.Definition) { d.DefaultPort = 65536 }, "/default_port"},
		{"stop command bytes", func(d *format.Definition) { d.Stop.Command = ptr(s("a", 2048)) }, func(d *format.Definition) { d.Stop.Command = ptr(s("a", 2049)) }, "/stop/command"},
		{"stop command empty", func(d *format.Definition) { d.Stop.Command = ptr("a") }, func(d *format.Definition) { d.Stop.Command = ptr("") }, "/stop/command"},
		{"stop timeout high", func(d *format.Definition) { d.StopTimeoutSeconds = 600 }, func(d *format.Definition) { d.StopTimeoutSeconds = 601 }, "/stop_timeout_seconds"},
		{"stop timeout low", func(d *format.Definition) { d.StopTimeoutSeconds = 1 }, func(d *format.Definition) { d.StopTimeoutSeconds = 0 }, "/stop_timeout_seconds"},
		{"startup timeout high", func(d *format.Definition) { d.StartupTimeoutSeconds = 600 }, func(d *format.Definition) { d.StartupTimeoutSeconds = 601 }, "/startup_timeout_seconds"},
		{"startup timeout low", func(d *format.Definition) { d.StartupTimeoutSeconds = 1 }, func(d *format.Definition) { d.StartupTimeoutSeconds = 0 }, "/startup_timeout_seconds"},
		{"substrings count", func(d *format.Definition) { d.Started.Substrings = nStrings(8) }, func(d *format.Definition) { d.Started.Substrings = nStrings(9) }, "/started/substrings"},
		{"substring bytes", func(d *format.Definition) { d.Started.Substrings = []string{s("a", 1024)} }, func(d *format.Definition) { d.Started.Substrings = []string{s("a", 1025)} }, "/started/substrings/0"},
		{"substring empty", func(d *format.Definition) { d.Started.Substrings = []string{"a"} }, func(d *format.Definition) { d.Started.Substrings = []string{""} }, "/started/substrings/0"},
		{"regexes count", func(d *format.Definition) { d.Started.Regexes = nStrings(8) }, func(d *format.Definition) { d.Started.Regexes = nStrings(9) }, "/started/regexes"},
		{"regex bytes", func(d *format.Definition) { d.Started.Regexes = []string{s("a", 1024)} }, func(d *format.Definition) { d.Started.Regexes = []string{s("a", 1025)} }, "/started/regexes/0"},
		{"config files count", func(d *format.Definition) { d.ConfigFiles = nFiles(32, 1) }, func(d *format.Definition) { d.ConfigFiles = nFiles(33, 1) }, "/config_files"},
		{"config path bytes", func(d *format.Definition) { d.ConfigFiles[0].Path = s("p", 255) }, func(d *format.Definition) { d.ConfigFiles[0].Path = s("p", 256) }, "/config_files/0/path"},
		{"config path components", func(d *format.Definition) { d.ConfigFiles[0].Path = s("a/", 15) + "a" }, func(d *format.Definition) { d.ConfigFiles[0].Path = s("a/", 16) + "a" }, "/config_files/0/path"},
		{"edits per file", func(d *format.Definition) { d.ConfigFiles = nFiles(1, 128) }, func(d *format.Definition) { d.ConfigFiles = nFiles(1, 129) }, "/config_files/0/edits"},
		{"edits empty", func(d *format.Definition) { d.ConfigFiles = nFiles(1, 1) }, func(d *format.Definition) { d.ConfigFiles = nFiles(1, 0) }, "/config_files/0/edits"},
		{"edits total", func(d *format.Definition) { d.ConfigFiles = nFiles(4, 128) }, func(d *format.Definition) {
			d.ConfigFiles = append(nFiles(4, 128), nFiles(1, 1)[0])
			d.ConfigFiles[4].Path = "extra"
		}, "/config_files"},
		{"edit key bytes", func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Key = s("k", 255) }, func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Key = s("k", 256) }, "/config_files/0/edits/0/key"},
		{"edit value bytes", func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Value = s("v", 4096) }, func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Value = s("v", 4097) }, "/config_files/0/edits/0/value"},
		{"when bytes", func(d *format.Definition) { d.ConfigFiles[0].Edits[0].WhenCurrentEquals = ptr(s("w", 4096)) }, func(d *format.Definition) { d.ConfigFiles[0].Edits[0].WhenCurrentEquals = ptr(s("w", 4097)) }, "/config_files/0/edits/0/when_current_equals"},
		{"script bytes", func(d *format.Definition) { d.Install.Script = s("a", 256<<10) }, func(d *format.Definition) { d.Install.Script = s("a", 256<<10+1) }, "/install/script"},
		{"script empty", func(d *format.Definition) { d.Install.Script = "a" }, func(d *format.Definition) { d.Install.Script = "" }, "/install/script"},
		{"install timeout low", func(d *format.Definition) { d.Install.TimeoutSeconds = 60 }, func(d *format.Definition) { d.Install.TimeoutSeconds = 59 }, "/install/timeout_seconds"},
		{"install timeout high", func(d *format.Definition) { d.Install.TimeoutSeconds = 3600 }, func(d *format.Definition) { d.Install.TimeoutSeconds = 3601 }, "/install/timeout_seconds"},
		{"variables count", func(d *format.Definition) { d.Variables = nVars(64); d.Startup[0].Argv = nArgv(1) }, func(d *format.Definition) { d.Variables = nVars(65); d.Startup[0].Argv = nArgv(1) }, "/variables"},
		{"env_name bytes", func(d *format.Definition) {
			d.Variables = nVars(1)
			d.Variables[0].EnvName = s("A", 64)
			d.Startup[0].Argv = nArgv(1)
		}, func(d *format.Definition) {
			d.Variables = nVars(1)
			d.Variables[0].EnvName = s("A", 65)
			d.Startup[0].Argv = nArgv(1)
		}, "/variables/0/env_name"},
		{"variable name chars", func(d *format.Definition) { d.Variables[1].Name = s("n", 64) }, func(d *format.Definition) { d.Variables[1].Name = s("n", 65) }, "/variables/1/name"},
		{"variable description", func(d *format.Definition) { d.Variables[1].Description = s("d", 1024) }, func(d *format.Definition) { d.Variables[1].Description = s("d", 1025) }, "/variables/1/description"},
		{"variable default", func(d *format.Definition) { d.Variables[1].Default = s("d", 4096) }, func(d *format.Definition) { d.Variables[1].Default = s("d", 4097) }, "/variables/1/default"},
		{"min_length", func(d *format.Definition) { d.Variables[1].Rules.MinLength = ptr[int64](0) }, func(d *format.Definition) { d.Variables[1].Rules.MinLength = ptr[int64](-1) }, "/variables/1/rules/min_length"},
		{"max_length", func(d *format.Definition) { d.Variables[1].Rules.MaxLength = ptr[int64](4096) }, func(d *format.Definition) { d.Variables[1].Rules.MaxLength = ptr[int64](4097) }, "/variables/1/rules/max_length"},
		{"patterns count", func(d *format.Definition) { d.Variables[1].Rules.Patterns = []string{"t", "t", "t", "t"} }, func(d *format.Definition) { d.Variables[1].Rules.Patterns = []string{"t", "t", "t", "t", "t"} }, "/variables/1/rules/patterns"},
		{"pattern bytes", func(d *format.Definition) { d.Variables[1].Rules.Patterns = []string{"^l|" + s("a", 1021)} }, func(d *format.Definition) { d.Variables[1].Rules.Patterns = []string{"^l|" + s("a", 1022)} }, "/variables/1/rules/patterns/0"},
		{"minimum", func(d *format.Definition) { d.Variables[2].Rules.Minimum = ptr[int64](-format.MaxSafeInteger) }, func(d *format.Definition) { d.Variables[2].Rules.Minimum = ptr[int64](-format.MaxSafeInteger - 1) }, "/variables/2/rules/minimum"},
		{"maximum", func(d *format.Definition) { d.Variables[2].Rules.Maximum = ptr[int64](format.MaxSafeInteger) }, func(d *format.Definition) { d.Variables[2].Rules.Maximum = ptr[int64](format.MaxSafeInteger + 1) }, "/variables/2/rules/maximum"},
		{"true_value bytes", func(d *format.Definition) { d.Variables[3].Rules.TrueValue = ptr(s("t", 16)) }, func(d *format.Definition) { d.Variables[3].Rules.TrueValue = ptr(s("t", 17)) }, "/variables/3/rules/true_value"},
		{"false_value empty", func(d *format.Definition) { d.Variables[3].Rules.FalseValue = ptr("0"); d.Variables[3].Default = "0" }, func(d *format.Definition) { d.Variables[3].Rules.FalseValue = ptr("") }, "/variables/3/rules/false_value"},
		{"values count", func(d *format.Definition) { d.Variables[4].Rules.Values = nStrings(256); d.Variables[4].Default = "s0" }, func(d *format.Definition) { d.Variables[4].Rules.Values = nStrings(257); d.Variables[4].Default = "s0" }, "/variables/4/rules/values"},
		{"values empty", func(d *format.Definition) { d.Variables[4].Rules.Values = []string{"a"} }, func(d *format.Definition) { d.Variables[4].Rules.Values = nil }, "/variables/4/rules/values"},
		{"value bytes", func(d *format.Definition) { d.Variables[4].Rules.Values = []string{"a", s("v", 256)} }, func(d *format.Definition) { d.Variables[4].Rules.Values = []string{"a", s("v", 257)} }, "/variables/4/rules/values/1"},
		{"denylist count", func(d *format.Definition) { d.FileDenylist = nStrings(128) }, func(d *format.Definition) { d.FileDenylist = nStrings(129) }, "/file_denylist"},
		{"denylist bytes", func(d *format.Definition) { d.FileDenylist = []string{s("f", 255)} }, func(d *format.Definition) { d.FileDenylist = []string{s("f", 256)} }, "/file_denylist/0"},
		{"denylist empty", func(d *format.Definition) { d.FileDenylist = []string{"f"} }, func(d *format.Definition) { d.FileDenylist = []string{""} }, "/file_denylist/0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := base()
			c.ok(&d)
			if errs := format.Validate(d); len(errs) > 0 {
				t.Fatalf("maximum rejected: %v", pointers(errs))
			}
			d = base()
			c.bad(&d)
			if got := pointers(format.Validate(d)); !slices.Contains(got, c.pointer) {
				t.Fatalf("maximum + 1: pointers %v, want %s", got, c.pointer)
			}
		})
	}
}

func nTags(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "t" + strconv.Itoa(i)
	}
	return out
}

func nStrings(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "s" + strconv.Itoa(i)
	}
	return out
}

func nImages(n int) []format.Image {
	out := make([]format.Image, n)
	for i := range out {
		out[i] = format.Image{Label: "img" + strconv.Itoa(i), Ref: "ghcr.io/x/y:" + strconv.Itoa(i)}
	}
	return out
}

func nStartup(n int) []format.StartupCommand {
	out := make([]format.StartupCommand, n)
	for i := range out {
		out[i] = format.StartupCommand{Label: "cmd" + strconv.Itoa(i), Argv: []string{"java"}}
	}
	return out
}

func nArgv(n int) []string {
	out := []string{"java"}
	for len(out) < n {
		out = append(out, "a")
	}
	return out[:n]
}

func nFiles(n, edits int) []format.ConfigFile {
	out := make([]format.ConfigFile, n)
	for i := range out {
		f := format.ConfigFile{Path: "f" + strconv.Itoa(i) + ".properties", Parser: "properties", Create: true}
		for j := range edits {
			f.Edits = append(f.Edits, format.ConfigEdit{Key: "k" + strconv.Itoa(j), Value: "v", Type: "string"})
		}
		out[i] = f
	}
	return out
}

func nVars(n int) []format.Variable {
	out := make([]format.Variable, n)
	for i := range out {
		out[i] = format.Variable{EnvName: "V" + strconv.Itoa(i), Name: "v" + strconv.Itoa(i), UserAccess: "read",
			Rules: format.Rules{Type: "string"}}
	}
	return out
}

// AC-04: one case per rule of § Egg validation rules.
// AC: SPEC-0002 AC-04
func TestValidateRules(t *testing.T) {
	cases := []struct {
		name    string
		mut     func(d *format.Definition)
		pointer string
	}{
		// Rule 1: argv bounds, program rule, unique labels.
		{"1 program placeholder", func(d *format.Definition) { d.Startup[0].Argv[0] = "{{var.BUILD}}" }, "/startup/0/argv/0"},
		{"1 program shell", func(d *format.Definition) { d.Startup[0].Argv = []string{"/bin/sh", "-c", "java"} }, "/startup/0/argv/0"},
		{"1 image labels unique", func(d *format.Definition) { d.Images = append(d.Images, d.Images[0]) }, "/images/1/label"},
		{"1 startup labels unique", func(d *format.Definition) { d.Startup = append(d.Startup, d.Startup[0]) }, "/startup/1/label"},
		// Rule 2: stop.
		{"2 signal with command", func(d *format.Definition) {
			d.Stop = format.Stop{Kind: "signal", Signal: ptr("SIGTERM"), Command: ptr("x")}
		}, "/stop/command"},
		{"2 signal missing", func(d *format.Definition) { d.Stop = format.Stop{Kind: "signal"} }, "/stop/signal"},
		{"2 unknown signal", func(d *format.Definition) { d.Stop = format.Stop{Kind: "signal", Signal: ptr("SIGSTOP")} }, "/stop/signal"},
		{"2 native with signal", func(d *format.Definition) { d.Stop = format.Stop{Kind: "native", Signal: ptr("SIGTERM")} }, "/stop/signal"},
		{"2 native with command", func(d *format.Definition) { d.Stop = format.Stop{Kind: "native", Command: ptr("stop")} }, "/stop/command"},
		{"2 command with signal", func(d *format.Definition) { d.Stop.Signal = ptr("SIGINT") }, "/stop/signal"},
		{"2 command control char", func(d *format.Definition) { d.Stop.Command = ptr("stop\n") }, "/stop/command"},
		{"2 command DEL", func(d *format.Definition) { d.Stop.Command = ptr("stop\x7f") }, "/stop/command"},
		{"2 kind", func(d *format.Definition) { d.Stop.Kind = "kill" }, "/stop/kind"},
		// Rule 3: started.
		{"3 nothing", func(d *format.Definition) { d.Started = format.Started{} }, "/started"},
		{"3 bad regex", func(d *format.Definition) { d.Started.Regexes = []string{"(a"} }, "/started/regexes/0"},
		{"3 lookahead is not RE2", func(d *format.Definition) { d.Started.Regexes = []string{"a(?=b)"} }, "/started/regexes/0"},
		// Rule 4: config files.
		{"4 absolute", func(d *format.Definition) { d.ConfigFiles[0].Path = "/etc/passwd" }, "/config_files/0/path"},
		{"4 dot-dot", func(d *format.Definition) { d.ConfigFiles[0].Path = "a/../b" }, "/config_files/0/path"},
		{"4 dot", func(d *format.Definition) { d.ConfigFiles[0].Path = "./b" }, "/config_files/0/path"},
		{"4 empty component", func(d *format.Definition) { d.ConfigFiles[0].Path = "a//b" }, "/config_files/0/path"},
		{"4 backslash", func(d *format.Definition) { d.ConfigFiles[0].Path = `a\b` }, "/config_files/0/path"},
		{"4 NUL", func(d *format.Definition) { d.ConfigFiles[0].Path = "a\x00b" }, "/config_files/0/path"},
		{"4 control", func(d *format.Definition) { d.ConfigFiles[0].Path = "a\tb" }, "/config_files/0/path"},
		{"4 placeholder", func(d *format.Definition) { d.ConfigFiles[0].Path = "{{server.id}}.yml" }, "/config_files/0/path"},
		{"4 shell expansion", func(d *format.Definition) { d.ConfigFiles[0].Path = "${HOME}/x" }, "/config_files/0/path"},
		{"4 invalid UTF-8", func(d *format.Definition) { d.ConfigFiles[0].Path = "a\xffb" }, "/config_files/0/path"},
		{"4 duplicate path", func(d *format.Definition) { d.ConfigFiles = append(d.ConfigFiles, d.ConfigFiles[0]) }, "/config_files/1/path"},
		{"4 parser", func(d *format.Definition) { d.ConfigFiles[0].Parser = "hcl" }, "/config_files/0/parser"},
		// SPEC-0014 D17, D35: an xml element path of at most 64 levels.
		{"4 xml depth", func(d *format.Definition) {
			d.ConfigFiles[0].Parser = "xml"
			d.ConfigFiles[0].Edits[0].Key = strings.Repeat("a.", 64) + "a"
		}, "/config_files/0/edits/0/key"},
		// SPEC-0014 D15, TASK-0130 note: the daemon's 4096-segment bound.
		{"denylist segments", func(d *format.Definition) {
			d.FileDenylist = nil
			for range 128 {
				d.FileDenylist = append(d.FileDenylist, strings.Repeat("a/", 33)+"a")
			}
		}, "/file_denylist"},
		{"4 dot path bad escape", func(d *format.Definition) {
			d.ConfigFiles[0].Parser = "json"
			d.ConfigFiles[0].Edits[0].Key = `a\b`
		}, "/config_files/0/edits/0/key"},
		{"4 dot path empty segment", func(d *format.Definition) {
			d.ConfigFiles[0].Parser = "yaml"
			d.ConfigFiles[0].Edits[0].Key = "a..b"
		}, "/config_files/0/edits/0/key"},
		{"4 edit type", func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Type = "float" }, "/config_files/0/edits/0/type"},
		{"4 key control", func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Key = "a\nb" }, "/config_files/0/edits/0/key"},
		// Rule 5: variables.
		{"5 reserved", func(d *format.Definition) { d.Variables[1].EnvName = "SERVER_MEMORY" }, "/variables/1/env_name"},
		{"5 reserved PATH", func(d *format.Definition) { d.Variables[1].EnvName = "PATH" }, "/variables/1/env_name"},
		{"5 env pattern", func(d *format.Definition) { d.Variables[1].EnvName = "build" }, "/variables/1/env_name"},
		{"5 env unique", func(d *format.Definition) { d.Variables[1].EnvName = "SERVER_JARFILE" }, "/variables/1/env_name"},
		{"5 names unique", func(d *format.Definition) { d.Variables[1].Name = "Server jar" }, "/variables/1/name"},
		{"5 string min > max", func(d *format.Definition) {
			d.Variables[1].Rules.MinLength, d.Variables[1].Rules.MaxLength = ptr[int64](5), ptr[int64](4)
		}, "/variables/1/rules/min_length"},
		{"5 string with minimum", func(d *format.Definition) { d.Variables[1].Rules.Minimum = ptr[int64](1) }, "/variables/1/rules/minimum"},
		{"5 string with literal", func(d *format.Definition) { d.Variables[1].Rules.TrueValue = ptr("1") }, "/variables/1/rules/true_value"},
		{"5 string with values", func(d *format.Definition) { d.Variables[1].Rules.Values = []string{"a"} }, "/variables/1/rules/values"},
		{"5 integer min > max", func(d *format.Definition) { d.Variables[2].Rules.Minimum = ptr[int64](70000) }, "/variables/2/rules/minimum"},
		{"5 integer with length", func(d *format.Definition) { d.Variables[2].Rules.MaxLength = ptr[int64](3) }, "/variables/2/rules/max_length"},
		{"5 integer with patterns", func(d *format.Definition) { d.Variables[2].Rules.Patterns = []string{"x"} }, "/variables/2/rules/patterns"},
		{"5 boolean equal literals", func(d *format.Definition) {
			d.Variables[3].Rules.FalseValue = ptr("true")
			d.Variables[3].Default = "true"
		}, "/variables/3/rules/false_value"},
		{"5 boolean missing literal", func(d *format.Definition) { d.Variables[3].Rules.TrueValue = nil }, "/variables/3/rules/true_value"},
		{"5 boolean with values", func(d *format.Definition) { d.Variables[3].Rules.Values = []string{"x"} }, "/variables/3/rules/values"},
		{"5 enum duplicate values", func(d *format.Definition) { d.Variables[4].Rules.Values = []string{"a", "a"} }, "/variables/4/rules/values/1"},
		{"5 enum with pattern", func(d *format.Definition) { d.Variables[4].Rules.Patterns = []string{"a"} }, "/variables/4/rules/patterns"},
		{"5 bad pattern", func(d *format.Definition) { d.Variables[1].Rules.Patterns = []string{"(?<=a)b"} }, "/variables/1/rules/patterns/0"},
		{"5 type", func(d *format.Definition) { d.Variables[1].Rules.Type = "number" }, "/variables/1/rules/type"},
		{"5 access", func(d *format.Definition) { d.Variables[1].UserAccess = "admin" }, "/variables/1/user_access"},
		{"5 default control character", func(d *format.Definition) { d.Variables[0].Default = "a\nb" }, "/variables/0/default"},
		{"5 default invalid UTF-8", func(d *format.Definition) { d.Variables[0].Default = "\xc3" }, "/variables/0/default"},
		// Rule 6: templates.
		{"6 unknown key", func(d *format.Definition) { d.Startup[0].Argv[1] = "{{server.uuid}}" }, "/startup/0/argv/1"},
		{"6 undeclared variable", func(d *format.Definition) { d.Startup[0].Argv[1] = "{{var.MISSING}}" }, "/startup/0/argv/1"},
		{"6 unterminated", func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Value = "{{server.id" }, "/config_files/0/edits/0/value"},
		{"6 nested", func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Value = "{{env.{{X}}}}" }, "/config_files/0/edits/0/value"},
		// Rule 7: image references.
		{"7 no tag", func(d *format.Definition) { d.Images[0].Ref = "ghcr.io/pterodactyl/yolks" }, "/images/0/ref"},
		{"7 uppercase", func(d *format.Definition) { d.Images[0].Ref = "ghcr.io/Pterodactyl/yolks:java" }, "/images/0/ref"},
		{"7 whitespace", func(d *format.Definition) { d.Images[0].Ref = "ghcr.io/x/y: java" }, "/images/0/ref"},
		{"7 bad digest", func(d *format.Definition) { d.Images[0].Ref = "ghcr.io/x/y@sha256:abc" }, "/images/0/ref"},
		{"7 double at", func(d *format.Definition) { d.Images[0].Ref = "a@b@sha256:" + strings.Repeat("a", 64) }, "/images/0/ref"},
		{"7 install image", func(d *format.Definition) { d.Install.Image = "alpine" }, "/install/image"},
		// Rule 8: strings.
		{"8 NUL in description", func(d *format.Definition) { d.Description = "a\x00" }, "/description"},
		{"8 invalid UTF-8 author", func(d *format.Definition) { d.Author = "\xc3" }, "/author"},
		{"8 control in name", func(d *format.Definition) { d.Name = "a\tb" }, "/name"},
		{"8 control in label", func(d *format.Definition) { d.Images[0].Label = "a\nb" }, "/images/0/label"},
		{"8 control in variable name", func(d *format.Definition) { d.Variables[0].Name = "a\x01" }, "/variables/0/name"},
		{"8 CR in script", func(d *format.Definition) { d.Install.Script = "echo\r\n" }, "/install/script"},
		{"8 NUL in script", func(d *format.Definition) { d.Install.Script = "echo\x00" }, "/install/script"},
		// Enumerations and the format marker.
		{"format", func(d *format.Definition) { d.Format = "PTDL_v2" }, "/format"},
		{"feature unknown", func(d *format.Definition) { d.Features = []string{"fly"} }, "/features/0"},
		{"tag pattern", func(d *format.Definition) { d.Tags = []string{"Minecraft"} }, "/tags/0"},
		{"tag duplicate", func(d *format.Definition) { d.Tags = []string{"a", "a"} }, "/tags/1"},
		{"shell", func(d *format.Definition) { d.Install.Shell = "zsh" }, "/install/shell"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := base()
			c.mut(&d)
			if got := pointers(format.Validate(d)); !slices.Contains(got, c.pointer) {
				t.Fatalf("pointers %v, want %s", got, c.pointer)
			}
		})
	}
}

// AC-01: the stop kinds and signals of the contract are valid, and so is a
// default that breaks the rules of its own variable: the value is checked when
// a server gets it.
// Task: TASK-0565 AC-01
func TestValidateStopsAndDefaults(t *testing.T) {
	cases := map[string]func(d *format.Definition){
		"native":              func(d *format.Definition) { d.Stop = format.Stop{Kind: "native"} },
		"SIGABRT":             func(d *format.Definition) { d.Stop = format.Stop{Kind: "signal", Signal: ptr("SIGABRT")} },
		"SIGKILL":             func(d *format.Definition) { d.Stop = format.Stop{Kind: "signal", Signal: ptr("SIGKILL")} },
		"fails pattern":       func(d *format.Definition) { d.Variables[0].Default = "server.zip" },
		"empty but required":  func(d *format.Definition) { d.Variables[0].Default = "" },
		"not in enum":         func(d *format.Definition) { d.Variables[4].Default = "c" },
		"not a literal":       func(d *format.Definition) { d.Variables[3].Default = "1" },
		"not canonical":       func(d *format.Definition) { d.Variables[2].Default = "025566" },
		"placeholder as text": func(d *format.Definition) { d.Variables[2].Default = "{{server.id}}" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			d := base()
			mut(&d)
			if errs := format.Validate(d); len(errs) > 0 {
				t.Fatalf("not valid: %v", errs)
			}
		})
	}
}

// AC-04 rule 9: the canonical form is at most 512 KiB.
// AC: SPEC-0002 AC-04
func TestValidateCanonicalSize(t *testing.T) {
	big := func(n int) format.Definition {
		d := base()
		d.ConfigFiles = nil
		d.Variables = nil
		d.Startup[0].Argv = []string{"java"}
		d.Install.Script = strings.Repeat("a", 256<<10)
		b, err := format.Canonical(d)
		if err != nil {
			t.Fatal(err)
		}
		// Pad with denylist entries to exactly n bytes of canonical JSON.
		for len(b) < n {
			add := min(255, n-len(b)-3) // `,"x"` costs len+3, the first entry len+2
			if len(d.FileDenylist) == 0 {
				add = min(255, n-len(b)-2)
			}
			if add < 1 || len(d.FileDenylist) >= 128 {
				break
			}
			d.FileDenylist = append(d.FileDenylist, strings.Repeat("f", add))
			if b, err = format.Canonical(d); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	under := big(300 << 10)
	if errs := format.Validate(under); len(errs) > 0 {
		t.Fatalf("300 KiB definition rejected: %v", pointers(errs))
	}
	// Over 512 KiB: a 256 KiB script plus large descriptions on 64 variables.
	over := base()
	over.Install.Script = strings.Repeat("a", 256<<10)
	over.Variables = nVars(64)
	for i := range over.Variables {
		over.Variables[i].Description = strings.Repeat("d", 1024)
		over.Variables[i].Default = strings.Repeat("v", 4096)
	}
	over.Startup[0].Argv = []string{"java"}
	if got := pointers(format.Validate(over)); !slices.Contains(got, "") {
		t.Fatalf("definition over 512 KiB: pointers %v, want the root", got)
	}
}

// AC-05: every conformance vector of gen/egg, positive and negative.
// AC: SPEC-0002 AC-05
func TestConformanceVectors(t *testing.T) {
	// D79: the SPEC-0002/0003 set and the SPEC-0004 set, both in full.
	for _, v := range append(egg.Vectors(), egg.ResourceVectors()...) {
		t.Run(v.Name, func(t *testing.T) {
			declared := func(n string) bool { _, ok := v.Context.Vars[n]; return ok }
			location := v.Location
			if location == "" {
				location = format.ConfigValue
			}
			if format.IsSplice(v.Template, location, v.Runtime == format.RuntimeJVM) {
				// A splice renders the trusted flags as whole elements, never
				// scanned again (S-05).
				if v.Elements == nil || v.Error != "" {
					t.Fatalf("splice accepted, want %s", v.Error)
				}
				if got := v.Context.Splices["JVM_OPTS"]; !slices.Equal(got, v.Elements) {
					t.Fatalf("splice elements %q, want %q", got, v.Elements)
				}
				return
			}
			if v.Elements != nil {
				t.Fatalf("splice vector not recognized as a splice")
			}
			keys, kind := format.Placeholders(v.Template, declared)
			if v.Error == "" {
				if kind != "" {
					t.Fatalf("positive vector rejected: %s", kind)
				}
				out := render(t, v.Template, keys, v.Context)
				if out != v.Output {
					t.Fatalf("reference rendering %q, want %q", out, v.Output)
				}
				return
			}
			if kind == "" {
				// Only the rendered-size limit needs a rendering; the panel
				// never renders (D2), this reference does it for the test.
				if v.Error != egg.ErrorTooLong || len(render(t, v.Template, keys, v.Context)) <= egg.MaxRenderedBytes {
					t.Fatalf("negative vector accepted, want %s", v.Error)
				}
				return
			}
			if kind != v.Error {
				t.Fatalf("error %s, want %s", kind, v.Error)
			}
		})
	}
}

// render is a test-only single-pass reference renderer.
func render(t *testing.T, tpl string, keys []string, c egg.Context) string {
	t.Helper()
	val := func(k string) string {
		switch k {
		case "server.id":
			return *c.ServerId
		case "server.memory_mib":
			return strconv.FormatInt(*c.ServerMemoryMib, 10)
		case "server.heap_mib":
			return strconv.FormatInt(*c.ServerHeapMib, 10)
		case "server.bridge_host":
			return *c.ServerBridgeHost
		case "server.cpu_percent":
			return strconv.FormatInt(*c.ServerCpuPercent, 10)
		case "server.disk_mib":
			return strconv.FormatInt(*c.ServerDiskMib, 10)
		case "server.container_port":
			return strconv.FormatInt(*c.ServerContainerPort, 10)
		case "server.ip":
			return *c.ServerIp
		case "node.gateway_ipv4":
			return *c.NodeGatewayIpv4
		}
		return c.Vars[strings.TrimPrefix(k, "var.")]
	}
	var b strings.Builder
	rest := tpl
	for _, k := range keys {
		i := strings.Index(rest, "{{"+k+"}}")
		b.WriteString(rest[:i])
		b.WriteString(val(k))
		rest = rest[i+len(k)+4:]
	}
	b.WriteString(rest)
	return b.String()
}

// AC-05: unknown keys, undeclared variables, unterminated and nested
// placeholders.
// AC: SPEC-0002 AC-05
func TestTemplateValidation(t *testing.T) {
	declared := func(n string) bool { return n == "A" }
	cases := map[string]egg.ErrorKind{
		"{{server.uuid}}":            egg.ErrorUnknownKey,
		"{{env.SERVER_MEMORY}}":      egg.ErrorUnknownKey,
		"{{SERVER_PORT}}":            egg.ErrorUnknownKey,
		"{{var.B}}":                  egg.ErrorUndeclaredVariable,
		"x {{var.A}} {{var.B}}":      egg.ErrorUndeclaredVariable,
		"{{var.A":                    egg.ErrorSyntax,
		"a {{":                       egg.ErrorSyntax,
		"{{var.{{var.A}}}}":          egg.ErrorSyntax,
		"{{}}":                       egg.ErrorSyntax,
		"{{var.A}}":                  "",
		"}} {var.A} {{var.A}}}":      "",
		"-Xmx{{server.memory_mib}}M": "",
	}
	for tpl, want := range cases {
		if _, got := format.Placeholders(tpl, declared); got != want {
			t.Errorf("%q: %q, want %q", tpl, got, want)
		}
	}
}

// AC-06: § Variable semantics, one test per row, plus D19.
// AC: SPEC-0002 AC-06
func TestValueSemantics(t *testing.T) {
	str := format.Rules{Type: "string", MinLength: ptr[int64](2), MaxLength: ptr[int64](4), Patterns: []string{"b", "^a"}}
	reqStr := format.Rules{Type: "string", Required: true}
	integer := format.Rules{Type: "integer", Minimum: ptr[int64](-5), Maximum: ptr[int64](100)}
	boolean := format.Rules{Type: "boolean", TrueValue: ptr("1"), FalseValue: ptr("0")}
	enum := format.Rules{Type: "enum", Values: []string{"x", "y"}}
	reqEnum := format.Rules{Type: "enum", Required: true, Values: []string{"x", ""}}
	cases := []struct {
		row   string
		rules format.Rules
		value string
		ok    bool
	}{
		{"given non-empty: rules hold", str, "ab", true},
		{"given non-empty: unanchored pattern", str, "acb", true},
		{"given non-empty: pattern fails", str, "ac", false},
		{"given non-empty: anchored pattern fails", str, "bab", false},
		{"given non-empty: too short (characters)", str, "a", false},
		{"given non-empty: too long (characters)", str, "abbbb", false},
		{"given non-empty: multibyte counts characters", format.Rules{Type: "string", MaxLength: ptr[int64](2)}, "ää", true},
		{"given empty, optional: no other rule checked", str, "", true},
		{"given empty, required", reqStr, "", false},
		{"required, non-empty", reqStr, "a", true},
		{"boolean true literal", boolean, "1", true},
		{"boolean false literal", boolean, "0", true},
		{"boolean other", boolean, "true", false},
		{"enum listed", enum, "y", true},
		{"enum not listed", enum, "z", false},
		{"enum empty and optional", enum, "", true},
		{"enum empty, listed but required", reqEnum, "", false},
		{"integer canonical", integer, "42", true},
		{"integer negative", integer, "-5", true},
		{"integer zero", integer, "0", true},
		{"integer below minimum", integer, "-6", false},
		{"integer above maximum", integer, "101", false},
		{"integer leading zero", integer, "042", false},
		{"integer plus sign", integer, "+4", false},
		{"integer fraction", integer, "4.0", false},
		{"integer negative zero", integer, "-0", true},
		{"integer exponent", integer, "1e2", false},
		{"integer over 2^53", format.Rules{Type: "integer"}, "9007199254740992", false},
		{"D19 control character", reqStr, "a\nb", false},
		{"D19 DEL", reqStr, "a\x7f", false},
		{"D19 invalid UTF-8", reqStr, "\xff", false},
		{"D19 4 KiB", reqStr, strings.Repeat("a", 4096), true},
		{"D19 over 4 KiB", reqStr, strings.Repeat("a", 4097), false},
	}
	for _, c := range cases {
		if err := format.CheckValue(c.rules, c.value); (err == nil) != c.ok {
			t.Errorf("%s: %q → %v, want ok=%v", c.row, c.value, err, c.ok)
		}
	}
	// "value missing at server create": the default is used; an empty
	// default counts as empty.
	v := format.Variable{Default: "d", Rules: reqStr}
	if got := format.EffectiveValue(v, nil); got != "d" {
		t.Errorf("missing value: %q", got)
	}
	v.Default = ""
	if err := format.CheckValue(v.Rules, format.EffectiveValue(v, nil)); err == nil {
		t.Error("empty default of a required variable accepted")
	}
	if got := format.EffectiveValue(v, ptr("")); got != "" {
		t.Errorf("given empty value replaced: %q", got)
	}
}

type programCase struct {
	Argv []string `json:"argv"`
	OK   bool     `json:"ok"`
	Why  string   `json:"why"`
}

// LoadProgramCases reads the shared AC-46/AC-52 table.
func loadProgramCases(t *testing.T) []programCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "program-rule.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []programCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f.Cases
}

// AC-46 / AC-52 (validator part): the shared program rule table; a native
// egg breaking it gets validation_failed at /startup/<i>/argv/0.
// AC: SPEC-0002 AC-46
// AC: SPEC-0002 AC-52
func TestProgramRule(t *testing.T) {
	for _, c := range loadProgramCases(t) {
		if got := format.CheckProgram(c.Argv) == format.ProgramOK; got != c.OK {
			t.Errorf("%q (%s): ok=%v, want %v", c.Argv, c.Why, got, c.OK)
		}
		d := base()
		d.Variables = append(d.Variables, format.Variable{EnvName: "JAVA", Name: "Java", UserAccess: "read", Rules: format.Rules{Type: "string"}},
			format.Variable{EnvName: "X", Name: "X", UserAccess: "read", Rules: format.Rules{Type: "string"}})
		d.Startup = append(d.Startup, format.StartupCommand{Label: "Case", Argv: c.Argv})
		got := pointers(format.Validate(d))
		if rejected := slices.Contains(got, "/startup/1/argv/0"); rejected == c.OK {
			t.Errorf("validator %q (%s): pointers %v, want ok=%v", c.Argv, c.Why, got, c.OK)
		}
	}
}

// AC-04: the reference definitions are accepted and canonical; the
// test-server golden is committed.
// AC: SPEC-0002 AC-04
func TestReferenceDefinitions(t *testing.T) {
	ts := format.TestServer()
	if errs := format.Validate(ts); len(errs) > 0 {
		t.Fatalf("test-server definition invalid: %v", pointers(errs))
	}
	got, err := format.Canonical(ts)
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "golden", "test-server.json")
	if os.Getenv("HALVO_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(golden), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, append(got, '\n'), 0o644); err != nil { //nolint:gosec // test golden
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden) //nolint:gosec // a fixed testdata path
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("test-server canonical JSON differs from %s:\n%s", golden, got)
	}
	// Canonical key order is the schema order.
	if !bytes.HasPrefix(got, []byte(`{"format":"halvo.egg/v1","name":`)) {
		t.Fatalf("not in schema order: %.60s", got)
	}
	back, err := format.ParseCanonical(got)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := format.Canonical(back)
	if !bytes.Equal(got, again) {
		t.Fatal("canonical form does not round-trip")
	}
}

// Decode is strict: unknown members, missing members, wrong types and
// fractional integers are field errors with pointers.
func TestDecodeStrict(t *testing.T) {
	good, err := format.Canonical(base())
	if err != nil {
		t.Fatal(err)
	}
	if _, errs, err := format.DecodeJSON(good); err != nil || len(errs) > 0 {
		t.Fatalf("canonical base rejected: %v %v", err, pointers(errs))
	}
	cases := []struct {
		from, to, pointer string
	}{
		{`"format":"halvo.egg/v1",`, `"format":"halvo.egg/v1","extra":1,`, "/extra"},
		{`"default_port":25565,`, ``, "/default_port"},
		{`"default_port":25565`, `"default_port":25565.5`, "/default_port"},
		{`"default_port":25565`, `"default_port":"25565"`, "/default_port"},
		{`"strip_ansi":false`, `"strip_ansi":0`, "/started/strip_ansi"},
		{`"install":{"image"`, `"install":{"privileged":true,"image"`, "/install/privileged"},
		{`"signal":null`, `"signal":1`, "/stop/signal"},
		{`"minimum":null`, `"minimum":9007199254740992`, "/variables/0/rules/minimum"},
		{`"tags":["minecraft"]`, `"tags":[1]`, "/tags/0"},
		{`"argv":["java"`, `"argv":[null`, "/startup/0/argv/0"},
	}
	for _, c := range cases {
		mod := strings.Replace(string(good), c.from, c.to, 1)
		if mod == string(good) {
			t.Fatalf("case %s: pattern %q not found", c.pointer, c.from)
		}
		_, errs, err := format.DecodeJSON([]byte(mod))
		if err != nil {
			t.Fatalf("%s: %v", c.pointer, err)
		}
		if got := pointers(errs); !slices.Contains(got, c.pointer) {
			t.Errorf("%s: pointers %v", c.pointer, got)
		}
	}
	if _, _, err := format.DecodeJSON([]byte(`{"format":"a","format":"b"}`)); err == nil {
		t.Error("duplicate member accepted")
	}
}

func TestImageRefs(t *testing.T) {
	ok := []string{
		"ghcr.io/pterodactyl/yolks:java_21", "halvo/test-server:m1", "alpine:3.20", "localhost:5000/a/b:c",
		"docker.io/library/debian:bookworm-slim", "quay.io/a/b@sha256:" + strings.Repeat("a", 64),
		"a/b:c@sha256:" + strings.Repeat("0", 64), "registry.example:443/a__b/c-d.e:tag",
	}
	bad := []string{
		"", "alpine", "ghcr.io/a/b", "a/B:c", "a/b:", "a/b:-x", "a/b c:d", "a//b:c", "/a:b", "a/b:c@sha256:x",
		"a/b:" + strings.Repeat("t", 129), "ghcr.io:x/a:b", "a/b:c\n", "a/-b:c", "a/b-:c",
	}
	for _, r := range ok {
		if !format.ValidImageRef(r) {
			t.Errorf("%q rejected", r)
		}
	}
	for _, r := range bad {
		if format.ValidImageRef(r) {
			t.Errorf("%q accepted", r)
		}
	}
}

// SPEC-0014 D17, D35 (TASK-0136): ini, xml and toml are format parsers; an
// xml path of 64 levels and a denylist of 4096 segments are valid.
func TestSPEC0014Parsers(t *testing.T) {
	for _, parser := range []string{"ini", "xml", "toml"} {
		d := base()
		d.ConfigFiles[0].Parser = parser
		d.ConfigFiles[0].Edits[0].Key = "section.key"
		if parser == "xml" {
			d.ConfigFiles[0].Edits[0].Key = strings.Repeat("a.", 63) + "a"
		}
		if errs := format.Validate(d); len(errs) > 0 {
			t.Errorf("%s: %v", parser, pointers(errs))
		}
	}
	d := base()
	d.FileDenylist = nil
	for range 128 {
		d.FileDenylist = append(d.FileDenylist, strings.Repeat("a/", 31)+"a")
	}
	if errs := format.Validate(d); len(errs) > 0 {
		t.Fatalf("4096 segments: %v", pointers(errs))
	}
}

// The format has the features of the contract and no other, in its order, and
// an egg may have all of them.
//
// Task: TASK-0670 AC-01
func TestFeaturesOfTheContract(t *testing.T) {
	var want []string
	for _, f := range egg.FeaturePatterns() {
		want = append(want, f.ID)
	}
	if !slices.Equal(format.Features, want) || format.MaxFeatures != len(want) {
		t.Errorf("features %v (at most %d), the contract has %v", format.Features, format.MaxFeatures, want)
	}
}
