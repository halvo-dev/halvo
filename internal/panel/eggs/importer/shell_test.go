package importer_test

import (
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// declare adds plain variables to a source.
func declare(m map[string]any, names ...string) {
	list := m["variables"].([]any) //nolint:forcetypeassert // test fixture
	for _, name := range names {
		if variable(m, 0)["env_variable"] == name {
			continue
		}
		list = append(list, map[string]any{"name": name, "description": "", "env_variable": name, "default_value": "",
			"user_viewable": true, "user_editable": true, "rules": "nullable|string"})
	}
	m["variables"] = list
}

// AC-01: every construct the spec names puts the egg in shell mode with its
// line unchanged but for the placeholders, and none is an error; a line that
// needs no shell stays the argv it always was.
// Task: TASK-0564 AC-01
func TestStartupLineCorpus(t *testing.T) {
	data, err := os.ReadFile("testdata/startup-lines.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Variables []string `json:"variables"`
		Lines     []struct {
			Name     string   `json:"name"`
			Line     string   `json:"line"`
			Mode     string   `json:"mode"`
			Template []string `json:"template"`
			Codes    []string `json:"codes"`
			Error    string   `json:"error"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatal(err)
	}
	for _, c := range corpus.Lines {
		t.Run(c.Name, func(t *testing.T) {
			res := run(t, source(t, func(m map[string]any) {
				m["startup"] = c.Line
				declare(m, corpus.Variables...)
			}))
			d := def(t, res)
			if d.Shell() != (c.Mode == format.StartupModeShell) || d.WritableInstaller() != d.Shell() {
				t.Fatalf("shell mode %v, writable installer %v, want mode %s\n%s", d.Shell(), d.WritableInstaller(), c.Mode, dump(res))
			}
			if c.Error != "" {
				expectIssue(t, res, "error", c.Error, "/startup", "/startup/0/argv/0")
				if res.ErrorCount != 1 {
					t.Errorf("%d errors, want 1\n%s", res.ErrorCount, dump(res))
				}
				return
			}
			if res.ErrorCount != 0 || !slices.Equal(d.Startup[0].Argv, c.Template) {
				t.Fatalf("startup %q, want %q\n%s", d.Startup[0].Argv, c.Template, dump(res))
			}
			if errs := format.Validate(d); len(errs) > 0 {
				t.Fatalf("clean import fails validation: %v", errs)
			}
			var want []string
			if d.Shell() {
				if want = c.Codes; want == nil {
					want = []string{importer.CodeStartupShellConstruct}
				}
			}
			var got []string
			for _, i := range res.Issues {
				if i.Severity == importer.SeverityWarning {
					got = append(got, i.Code)
					if !strings.Contains(i.Detail, "imported in shell mode") {
						t.Errorf("the warning does not name the mode: %s", i.Detail)
					}
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("warnings %q, want %q", got, want)
			}
		})
	}
}

// AC-01: the mode belongs to the egg (D63): one command that needs a shell
// takes the others with it, and only that one is reported.
// Task: TASK-0564 AC-01
func TestShellModeOfWholeEgg(t *testing.T) {
	multi := func(commands map[string]any) importer.Result {
		return run(t, source(t, func(m map[string]any) {
			obj(m, "meta")["version"] = "PLCN_v3"
			delete(m, "startup")
			m["startup_commands"] = commands
		}))
	}
	res := multi(map[string]any{"A": `java -jar "{{SERVER_JARFILE}}"  nogui`, "B": "./start.sh | tee log", "C": "  "})
	d := def(t, res)
	want := [][]string{{`java -jar "{{var.SERVER_JARFILE}}"  nogui`}, {"./start.sh | tee log"}, {}}
	for i, c := range d.Startup {
		if !slices.Equal(c.Argv, want[i]) {
			t.Errorf("command %s: %q, want %q", c.Label, c.Argv, want[i])
		}
	}
	if !d.Shell() || len(d.Startup) != 3 {
		t.Fatalf("shell mode %v with %d commands", d.Shell(), len(d.Startup))
	}
	expectIssue(t, res, "warning", "startup_shell_construct", "/startup_commands/B", "/startup/1/argv")
	expectIssue(t, res, "error", "field_missing", "/startup_commands/C", "/startup/2/argv")
	if res.ErrorCount != 1 || hasIssue(res, "warning", "startup_shell_construct", "/startup_commands/A", "") {
		t.Errorf("unexpected issues:\n%s", dump(res))
	}

	plain := def(t, multi(map[string]any{"A": "java -jar a.jar", "B": "./start.sh nogui"}))
	if plain.StartupMode != nil || plain.Install.Rootfs != nil || !slices.Equal(plain.Startup[1].Argv, []string{"./start.sh", "nogui"}) {
		t.Errorf("an egg without shell syntax changed: %+v", plain)
	}
	// A dropped command does not decide the mode of the others.
	many := map[string]any{"Z": "a; b"}
	for i := range format.MaxStartupCommands {
		many[string(rune('A'+i))] = "java -jar a.jar"
	}
	if d := def(t, multi(many)); d.Shell() || len(d.Startup) != format.MaxStartupCommands {
		t.Errorf("shell mode %v with %d commands", d.Shell(), len(d.Startup))
	}
}

// AC-00: an egg whose line passes on a variable for optional arguments is
// imported in shell mode with a warning that names the variable. Everything
// else that has the same place in the line stays one argument of an argv.
// Task: TASK-0565 AC-00
func TestArgumentVariables(t *testing.T) {
	const free = "nullable|string|max:256"
	cases := []struct {
		name, env, rules, line string
		shell                  bool
	}{
		{"EXTRA_ARGS", "EXTRA_ARGS", free, "./server {{EXTRA_ARGS}}", true},
		{"ARGS", "ARGS", free, "./server {{ARGS}} --port 1", true},
		{"OPTIONS without rules", "OPTIONS", "", "./server {{OPTIONS}}", true},
		{"STARTUP_PARAMS", "STARTUP_PARAMS", free, "./server {{STARTUP_PARAMS}}", true},
		{"ADDITIONAL_FLAGS", "ADDITIONAL_FLAGS", free, "./server {{ADDITIONAL_FLAGS}}", true},
		{"SWITCHES", "SWITCHES", free, "./server {{SWITCHES}}", true},
		{"lower case", "extra_args", free, "./server {{extra_args}}", true},
		{"env form", "EXTRA_ARGS", free, "./server {{ env.EXTRA_ARGS }}", true},
		{"server.environment form", "EXTRA_ARGS", free, "./server {{server.environment.EXTRA_ARGS}}", true},
		{"with a pattern that allows no value", "EXTRA_ARGS", "nullable|regex:/^[a-z -]*$/", "./server {{EXTRA_ARGS}}", true},

		{"password", "PASSWORD", free, "./server +set g_password {{PASSWORD}}", false},
		{"map", "MAP", free, "./server +map {{MAP}}", false},
		{"flags as a number", "DMFLAGS", free, "./server +set dmflags {{DMFLAGS}}", false},
		{"word inside another word", "CARGO_TARGET", free, "./server {{CARGO_TARGET}}", false},
		{"required", "EXTRA_ARGS", "required|string", "./server {{EXTRA_ARGS}}", false},
		{"fixed list", "EXTRA_ARGS", "nullable|in:-a,-b", "./server {{EXTRA_ARGS}}", false},
		{"integer", "EXTRA_ARGS", "nullable|integer", "./server {{EXTRA_ARGS}}", false},
		{"boolean", "EXTRA_ARGS", "nullable|boolean", "./server {{EXTRA_ARGS}}", false},
		{"double quotes", "EXTRA_ARGS", free, `./server "{{EXTRA_ARGS}}"`, false},
		{"part of a word", "EXTRA_ARGS", free, "./server --args={{EXTRA_ARGS}}", false},
		{"two in one word", "EXTRA_ARGS", free, "./server {{EXTRA_ARGS}}{{EXTRA_ARGS}}", false},
		{"not in the line", "EXTRA_ARGS", free, "./server --port 1", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := run(t, source(t, func(m map[string]any) {
				m["startup"] = c.line
				v := variable(m, 0)
				v["env_variable"], v["rules"], v["default_value"] = c.env, c.rules, ""
			}))
			d := def(t, res)
			if d.Shell() != c.shell || d.WritableInstaller() != c.shell {
				t.Fatalf("shell mode %v, want %v\n%s", d.Shell(), c.shell, dump(res))
			}
			named := slices.ContainsFunc(res.Issues, func(i importer.Issue) bool {
				return i.Severity == "warning" && i.Code == "startup_shell_construct" && strings.Contains(i.Detail, strconv.Quote(strings.ToUpper(c.env))) &&
					deref(i.SourcePointer) == "/startup" && deref(i.TargetPointer) == "/startup/0/argv"
			})
			if named != c.shell || res.ErrorCount != 0 {
				t.Errorf("warning with the name %v, want %v\n%s", named, c.shell, dump(res))
			}
			if errs := format.Validate(d); len(errs) > 0 {
				t.Errorf("not valid: %v", errs)
			}
		})
	}
	// An undeclared name is an unknown placeholder, whatever it is called.
	res := run(t, source(t, func(m map[string]any) { m["startup"] = "./server {{EXTRA_ARGS}}" }))
	expectIssue(t, res, "error", "placeholder_unknown", "/startup", "/startup/0/argv/1")
	if def(t, res).Shell() {
		t.Error("an undeclared variable changed the mode")
	}
	// A line that is too long for shell mode stays the argv it can be.
	res = run(t, source(t, func(m map[string]any) {
		m["startup"] = "./server {{EXTRA_ARGS}}" + strings.Repeat(" --word", egg.MaxTemplateBytes/7)
		declare(m, "EXTRA_ARGS")
	}))
	if def(t, res).Shell() || hasIssue(res, "error", "limit_exceeded", "/startup", "") && len(def(t, res).Startup[0].Argv) == 1 {
		t.Errorf("a long line fails because of its mode:\n%s", dump(res))
	}
}

// AC-00: the eggs of the corpus that are in shell mode only because of an
// argument variable. An egg that joins or leaves this list changes its mode
// for every new import.
// Task: TASK-0565 AC-00
func TestArgumentVariablesInCorpus(t *testing.T) {
	files, err := os.ReadDir("testdata/corpus")
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`^The variable "([^"]+)" holds optional arguments`)
	got := map[string]string{}
	for _, f := range files {
		if f.IsDir() {
			continue // LICENSES
		}
		data, err := os.ReadFile("testdata/corpus/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		res, err := importer.Import(data, importer.Options{})
		if err != nil {
			continue // the summary test covers rejections
		}
		for _, i := range res.Issues {
			if m := name.FindStringSubmatch(i.Detail); m != nil {
				got[f.Name()] += m[1]
			}
		}
	}
	want := map[string]string{
		"pelican-eggs-games-standalone--vintage_story--egg-vintage-story.json": "OPTIONS",
		"pterodactyl-panel--database--seeds--eggs--rust--egg-rust.json":        "ADDITIONAL_ARGS",
	}
	if !maps.Equal(got, want) {
		t.Errorf("eggs in shell mode by an argument variable: %v, want %v", got, want)
	}
}

// AC-01: the limits of one template hold for the whole line (S-07).
// Task: TASK-0564 AC-01
func TestShellLineLimits(t *testing.T) {
	line := func(s string) importer.Result {
		return run(t, source(t, func(m map[string]any) { m["startup"] = s }))
	}
	fill := "a;" + strings.Repeat("b", egg.MaxTemplateBytes-2)
	holders := "a;" + strings.Repeat("{{SERVER_JARFILE}}", egg.MaxPlaceholdersPerTemplate)
	for name, s := range map[string]string{"4 KiB": fill, "64 placeholders": holders} {
		if res := line(s); res.ErrorCount != 0 || !def(t, res).Shell() {
			t.Errorf("%s rejected:\n%s", name, dump(res))
		}
		// The rewritten line counts: {{var.X}} is longer than {{X}}.
		over := s + "{{SERVER_JARFILE}}"
		res := line(over)
		if res.ErrorCount != 1 || !hasIssue(res, "error", "limit_exceeded", "/startup", "/startup/0/argv/0") {
			t.Errorf("more than %s:\n%s", name, dump(res))
		}
		if got := def(t, res).Startup[0].Argv[0]; len(got) > egg.MaxTemplateBytes {
			t.Errorf("more than %s: a line of %d bytes in the definition", name, len(got))
		}
	}
}

// AC-01, D66: a variable whose name would change how the shell starts or
// expands is renamed in shell mode, and every place the importer cannot
// rewrite is named. An argv egg keeps the name.
// Task: TASK-0564 AC-01
func TestShellReservedVariables(t *testing.T) {
	names := egg.ShellReservedEnv()
	imported := func(startup, script string) importer.Result {
		return run(t, source(t, func(m map[string]any) {
			m["startup"] = startup
			obj(m, "scripts", "installation")["script"] = script
			declare(m, names...)
		}))
	}
	for _, name := range names {
		ref := `$` + name
		res := imported("./run {{"+name+"}} "+ref+" ${"+name+"} ${"+name+":-x} $"+name+"_X", "echo "+ref)
		d := def(t, res)
		if res.ErrorCount != 0 || !d.Shell() {
			t.Fatalf("%s: %d errors\n%s", name, res.ErrorCount, dump(res))
		}
		for _, declared := range names {
			if _, kept := d.Variable(declared); kept {
				t.Errorf("shell mode keeps the variable %s", declared)
			}
			if _, ok := d.Variable("EGG_" + declared); !ok {
				t.Errorf("no variable EGG_%s", declared)
			}
		}
		want := "./run {{var.EGG_" + name + "}} " + ref + " ${" + name + "} ${" + name + ":-x} $" + name + "_X"
		if d.Startup[0].Argv[0] != want {
			t.Errorf("line %q, want %q", d.Startup[0].Argv[0], want)
		}
		expectIssue(t, res, "warning", "script_references_renamed", "/scripts/installation/script", "/install/script")
		seen := 0
		for _, i := range res.Issues {
			if i.Code == importer.CodeScriptReferencesRenamed && deref(i.TargetPointer) == "/startup/0/argv/0" {
				seen++
				if i.Severity != importer.SeverityWarning || !strings.Contains(i.Detail, `"`+name+`"`) || !strings.Contains(i.Detail, "EGG_"+name) {
					t.Errorf("unexpected issue %+v", i)
				}
			}
		}
		if seen != 1 {
			t.Errorf("%s: %d warnings about the startup line, want 1\n%s", name, seen, dump(res))
		}
	}
	for i := range names {
		expectIssue(t, imported("a; b", "echo hi"), "warning", "variable_renamed", "/variables/"+itoa(i+1)+"/env_variable", "/variables/"+itoa(i+1)+"/env_name")
	}

	argv := def(t, imported("./run {{PS4}}", "echo $PS4"))
	if _, kept := argv.Variable("PS4"); !kept || argv.Shell() || !slices.Equal(argv.Startup[0].Argv, []string{"./run", "{{var.PS4}}"}) {
		t.Errorf("an argv egg lost PS4: %+v", argv.Startup)
	}
	// A name that only looks alike is no reference.
	res := imported("echo PS4 $PS40 $MY_PS4 \\{PS4}; ./run", "echo hi")
	if hasIssue(res, "warning", "script_references_renamed", "", "") {
		t.Errorf("unexpected reference:\n%s", dump(res))
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// AC-01, AC-02: a halvo.egg/v1 source brings its own mode and is never
// reclassified (D67): a shell line without the mode is still refused.
// Task: TASK-0564 AC-02
func TestNativeStartupMode(t *testing.T) {
	d := format.TestServer()
	d.Startup[0].Argv = []string{"./update.sh && ./server"}
	d.StartupMode = new(format.StartupModeShell)
	native := func(d format.Definition) importer.Result {
		b, err := format.Canonical(d)
		if err != nil {
			t.Fatal(err)
		}
		return run(t, b)
	}
	if res := native(d); len(res.Issues) != 0 || !def(t, res).Shell() {
		t.Fatalf("native shell egg:\n%s", dump(res))
	}
	d.StartupMode = nil
	res := native(d)
	expectIssue(t, res, "error", "startup_shell_interpreter", "/startup/0/argv/0", "/startup/0/argv/0")
	if def(t, res).Shell() {
		t.Error("a native argv egg was moved to shell mode")
	}
	d.StartupMode = new(format.StartupModeShell)
	d.Startup[0].Argv = []string{"bash\nid"}
	expectIssue(t, native(d), "error", "field_invalid", "/startup/0/argv/0", "/startup/0/argv/0")
	d.Startup[0].Argv = []string{"./server"}
	d.Variables = append(d.Variables, format.Variable{EnvName: "BASH_ENV", Name: "b", UserAccess: "write", Rules: format.Rules{Type: "string"}})
	at := "/variables/" + itoa(len(d.Variables)-1) + "/env_name"
	expectIssue(t, native(d), "error", "field_invalid", at, at)
}

var placeholderRe = regexp.MustCompile(`(?s)\{\{.*?\}\}`)

// FuzzShellLine: whatever the source line is, the stored template of a
// shell-mode egg differs from it only between the braces of its
// placeholders, and it names no variable value (D65, D67).
func FuzzShellLine(f *testing.F) {
	for _, s := range []string{"a; b", "$(id) {{SERVER_JARFILE}}", "'{{SERVER_JARFILE}}' `id`", "{{{{SERVER_JARFILE}}}}; {{", "bash -c x", "a\n;", "{{ SERVER_PORT }}|b", "java -jar x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		var m map[string]any
		if err := json.Unmarshal([]byte(baseSource), &m); err != nil {
			t.Fatal(err)
		}
		m["startup"] = line
		variable(m, 0)["default_value"] = "canary-value.jar"
		res, err := importer.Import(mustJSON(m), importer.Options{})
		if err != nil || res.ErrorCount > 0 || !res.Definition.Shell() {
			return
		}
		argv := res.Definition.Startup[0].Argv
		if len(argv) != 1 {
			t.Fatalf("%d elements", len(argv))
		}
		// JSON has no invalid UTF-8: the importer never saw those bytes.
		in := strings.ToValidUTF8(line, "\uFFFD")
		if in != line {
			return
		}
		if got, want := placeholderRe.ReplaceAllString(argv[0], "{{}}"), placeholderRe.ReplaceAllString(line, "{{}}"); got != want {
			t.Fatalf("line changed outside the placeholders: %q, want %q", got, want)
		}
		if strings.Contains(argv[0], "canary-value") && !strings.Contains(line, "canary-value") {
			t.Fatalf("a variable value is in the line: %q", argv[0])
		}
	})
}
