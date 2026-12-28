package export_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// member returns the value at a path of the decoded export.
func member(t *testing.T, def format.Definition, formatName string, path ...string) any {
	t.Helper()
	data, err := export.File(input(def), export.Options{Format: formatName}, export.EncodingJSON)
	if err != nil {
		t.Fatal(err)
	}
	v := decode(t, data)
	for _, p := range path {
		switch n := v.(type) {
		case map[string]any:
			v = n[p]
		case []any:
			var i int
			if _, err := fmt.Sscan(p, &i); err != nil || i >= len(n) {
				t.Fatalf("no element %s of %v", p, path)
			}
			v = n[i]
		}
	}
	return v
}

// base is an egg both foreign formats carry in full.
func base() format.Definition {
	def := format.TestServer()
	def.Author, def.StopTimeoutSeconds, def.StartupTimeoutSeconds = "a@example.test", importer.DefaultStopTimeout, importer.DefaultStartupTimeout
	return def
}

func writableInstall() *format.Install {
	return &format.Install{Image: "ghcr.io/a/b:1", Shell: "bash", Script: "apt-get update", TimeoutSeconds: importer.DefaultInstallTimeout,
		Rootfs: ptr(format.RootfsWritable)}
}

func codes(list []export.Lossy) string {
	var out []string
	for _, l := range list {
		out = append(out, l.Pointer+" "+l.Code)
	}
	return strings.Join(out, "; ")
}

// Startup elements are quoted so that the panels' shell and Halvo's
// importer read the same words.
//
// Task: TASK-0569 AC-01
func TestStartupLine(t *testing.T) {
	def := base()
	for _, c := range []struct {
		argv []string
		line any
	}{
		{[]string{"java", "-Xmx{{server.heap_mib}}M", "-jar", "{{var.HALVO_TEST_GREETING}}"}, `java -Xmx{{SERVER_MEMORY}}M -jar {{HALVO_TEST_GREETING}}`},
		{[]string{"./srv", "--name", "My Server", ""}, `./srv --name "My Server" ""`},
		{[]string{"./srv", `a"b\c`}, `./srv "a\"b\\c"`},
		{[]string{"./srv", "cost $5 {{server.ip}} it's"}, `./srv 'cost $5 '"{{SERVER_IP}}"' it'"'"'s'`},
		{[]string{"./srv", "`id`", "a;b", "#x"}, "./srv '`id`' \"a;b\" \"#x\""},
	} {
		def.Startup = []format.StartupCommand{{Label: "Default", Argv: c.argv}}
		for _, f := range []string{export.FormatPTDLv2, export.FormatPLCNv3} {
			path := []string{"startup"}
			if f == export.FormatPLCNv3 {
				path = []string{"startup_commands", "Default"}
			}
			if got := member(t, def, f, path...); got != c.line {
				t.Errorf("%s %q:\n got %v\nwant %v", f, c.argv, got, c.line)
			}
			if l := lost(def, f); len(l) != 0 {
				t.Errorf("%s %q loses %v", f, c.argv, l)
			}
		}
	}
	// Server values that only Halvo knows, and control characters, have no
	// upstream form.
	def.Startup = []format.StartupCommand{{Label: "Default", Argv: []string{"./srv", "{{server.primary_ip}}", "a\tb", "ok"}}, {Label: "B", Argv: []string{"./b"}}}
	if got := codes(lost(def, export.FormatPTDLv2)); got != "/startup/0/argv/1 field_unsupported; /startup/0/argv/2 field_unsupported; /startup/1 startup_extra_dropped" {
		t.Error(got)
	}
	if got := codes(lost(def, export.FormatPLCNv3)); got != "/startup/0/argv/1 field_unsupported; /startup/0/argv/2 field_unsupported" {
		t.Error(got)
	}
}

// The line of a shell-mode egg is shell code: only its placeholders change,
// and nothing is quoted. The importer reads the mode from the line.
//
// Task: TASK-0564 AC-01
func TestShellStartupLine(t *testing.T) {
	def := base()
	def.StartupMode = ptr(format.StartupModeShell)
	def.Install = writableInstall()
	for _, c := range []struct{ line, want, lost string }{
		{`if [[ -d .git ]]; then git pull; fi;  exec ./srv -m {{server.heap_mib}} "$(cat a)" '{{var.HALVO_TEST_GREETING}}' `,
			`if [[ -d .git ]]; then git pull; fi;  exec ./srv -m {{SERVER_MEMORY}} "$(cat a)" '{{HALVO_TEST_GREETING}}' `, ""},
		{"\t./srv `id` \\ $X", "\t./srv `id` \\ $X", ""},
		// Without shell syntax the line is imported in argv mode.
		{`./srv --name {{var.HALVO_TEST_GREETING}}`, `./srv --name {{HALVO_TEST_GREETING}}`,
			"/startup_mode field_unsupported; /install/rootfs field_unsupported"},
		// Only the placeholder without an upstream form is left out.
		{`./srv "{{server.primary_ip}}" {{server.container_port}}; ./b`, `./srv "" {{SERVER_PORT}}; ./b`, "/startup/0/argv/0 field_unsupported"},
	} {
		def.Startup = []format.StartupCommand{{Label: "Default", Argv: []string{c.line}}}
		if errs := format.Validate(def); len(errs) > 0 {
			t.Fatalf("%q: %v", c.line, errs)
		}
		for _, f := range []string{export.FormatPTDLv2, export.FormatPLCNv3} {
			path := []string{"startup"}
			if f == export.FormatPLCNv3 {
				path = []string{"startup_commands", "Default"}
			}
			if got := member(t, def, f, path...); got != c.want {
				t.Errorf("%s:\n got %q\nwant %q", f, got, c.want)
			}
			if got := codes(lost(def, f)); got != c.lost {
				t.Errorf("%s %q loses %s, want %s", f, c.line, got, c.lost)
			}
		}
	}
}

// Every code of the report, with the pointer into the stored definition.
//
// Task: TASK-0569 AC-01
func TestReportCodes(t *testing.T) {
	str := format.Rules{Type: "string", Patterns: []string{}, Values: []string{}}
	for _, c := range []struct {
		name       string
		mut        func(*format.Definition)
		ptdl, plcn string
	}{
		{"pattern with |", func(d *format.Definition) {
			d.Variables[0].Rules.Patterns = []string{"^[a-z]*$", "^(a|b)$"}
			d.Variables[0].Rules.Required, d.Variables[0].Default = false, ""
		}, "/variables/0/rules/patterns/1 rule_unrepresentable", ""},
		{"enum value with ,", func(d *format.Definition) {
			d.Variables[0].Rules = format.Rules{Type: "enum", Patterns: []string{}, Values: []string{"a,b"}}
			d.Variables[0].Default = "a,b"
		}, "/variables/0/rules/type rule_unrepresentable; /variables/0/rules/values rule_unrepresentable",
			"/variables/0/rules/type rule_unrepresentable; /variables/0/rules/values rule_unrepresentable"},
		{"toml", func(d *format.Definition) {
			d.ConfigFiles = []format.ConfigFile{{Path: "a.toml", Parser: "toml", Create: true, Edits: []format.ConfigEdit{{Key: "a", Value: "b", Type: "auto"}}}}
		}, "/config_files/0 parser_unsupported", ""},
		{"typed template", func(d *format.Definition) {
			d.ConfigFiles = []format.ConfigFile{{Path: "a.json", Parser: "json", Create: true, Edits: []format.ConfigEdit{{Key: "a", Value: "{{server.container_port}}", Type: "integer"}}}}
		}, "/config_files/0/edits/0/type field_unsupported", "/config_files/0/edits/0/type field_unsupported"},
		{"stop command like a signal", func(d *format.Definition) { d.Stop.Command = ptr("^SIGKILL") },
			"/stop stop_unrepresentable", "/stop stop_unrepresentable"},
		{"started regex", func(d *format.Definition) { d.Started.Regexes = []string{"^Done"} },
			"/started/regexes/0 started_regex_dropped", "/started/regexes/0 started_regex_dropped"},
		{"tags and timeouts", func(d *format.Definition) { d.Tags, d.StopTimeoutSeconds = []string{"x"}, 31 },
			"/tags field_unsupported; /stop_timeout_seconds field_unsupported", "/stop_timeout_seconds field_unsupported"},
		{"author without an address", func(d *format.Definition) { d.Author = "Halvo" }, "/author field_unsupported", ""},
		{"no author", func(d *format.Definition) { d.Author = "" }, "/author field_unsupported", "/author field_unsupported"},
		{"long stop command", func(d *format.Definition) { d.Stop.Command = ptr(strings.Repeat("s", 192)) }, "/stop stop_unrepresentable", ""},
		{"two labels for one command", func(d *format.Definition) {
			d.Startup = append(d.Startup, format.StartupCommand{Label: "Same", Argv: d.Startup[0].Argv})
		}, "/startup/1 startup_extra_dropped", "/startup/1 field_unsupported"},
		{"writable installer of an argv egg", func(d *format.Definition) { d.Install = writableInstall() },
			"/install/rootfs field_unsupported", "/install/rootfs field_unsupported"},
		{"hidden default", func(d *format.Definition) {
			d.Variables = append(d.Variables, format.Variable{EnvName: "SECRET", Name: "S", Default: "hunter2", UserAccess: "hidden", Rules: str})
		}, "/variables/1/default hidden_default_blanked", "/variables/1/default hidden_default_blanked"},
	} {
		def := base()
		c.mut(&def)
		if errs := format.Validate(def); len(errs) > 0 {
			t.Fatalf("%s: %v", c.name, errs)
		}
		if got := codes(lost(def, export.FormatPTDLv2)); got != c.ptdl {
			t.Errorf("%s: ptdl_v2: %s", c.name, got)
		}
		if got := codes(lost(def, export.FormatPLCNv3)); got != c.plcn {
			t.Errorf("%s: plcn_v3: %s", c.name, got)
		}
	}
}

// Rules as the panels read them: named rules under their name, patterns with
// a delimiter they do not contain, and the flag u unless it would widen a
// class such as \d.
//
// Task: TASK-0569 AC-01
func TestVariableRules(t *testing.T) {
	alpha, _ := importer.TranslateRules([]string{"alpha_dash"}, "")
	def := base()
	def.Variables[0].Rules = format.Rules{Type: "string", Required: true, Values: []string{}, MaxLength: ptr(int64(40)),
		Patterns: append([]string{`^[^/]*$`, `^\p{L}`, `^\d+$`}, alpha.Patterns...)}
	def.Variables[0].Default = ""
	want := []any{"required", "string", "max:40", "regex:~^[^/]*$~u", `regex:/^\p{L}/u`, `regex:/^\d+$/`, "alpha_dash"}
	if got := member(t, def, export.FormatPLCNv3, "variables", "0", "rules"); !reflect.DeepEqual(got, want) {
		t.Errorf("plcn_v3: %v", got)
	}
	if got := member(t, def, export.FormatPTDLv2, "variables", "0", "rules"); got != `required|string|max:40|regex:~^[^/]*$~u|regex:/^\p{L}/u|regex:/^\d+$/|alpha_dash` {
		t.Errorf("ptdl_v2: %v", got)
	}
}

// The variables keep their order. PLCN_v3 also numbers them; a PTDL_v2
// variable has no sort member, because Pterodactyl 1.12 would insert it as
// a database column it does not have and refuse the file.
//
// Task: TASK-0569 AC-01
func TestVariableOrder(t *testing.T) {
	def := base()
	first := def.Variables[0]
	def.Variables = nil
	names := []string{"ZULU", "ALPHA", "MIKE", "BRAVO"} // not alphabetical
	for _, n := range names {
		v := first
		v.EnvName, v.Name = n, n
		def.Variables = append(def.Variables, v)
	}
	for _, f := range []string{export.FormatPTDLv2, export.FormatPLCNv3} {
		list, _ := member(t, def, f, "variables").([]any)
		if len(list) != len(names) {
			t.Fatalf("%s: %d variables", f, len(list))
		}
		for i, v := range list {
			m, _ := v.(map[string]any)
			sort, has := m["sort"]
			if m["env_variable"] != names[i] || has != (f == export.FormatPLCNv3) || (has && sort != float64(i+1)) {
				t.Errorf("%s: variable %d is %v with sort %v", f, i, m["env_variable"], sort)
			}
		}
	}
}

// A hidden default is in the file only if the admin asks for it.
//
// Task: TASK-0569 AC-01
// AC: SPEC-0013 AC-09
func TestHiddenDefaults(t *testing.T) {
	def := format.TestServer()
	def.Variables[0].UserAccess, def.Variables[0].Default = "hidden", "hunter2-canary"
	for _, v := range variants() {
		data, err := export.File(input(def), v.opt, v.encoding)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "hunter2") != v.opt.IncludeHiddenDefaults {
			t.Errorf("%v: hidden default in the file: %v", v, !v.opt.IncludeHiddenDefaults)
		}
		want := []string{"HALVO_TEST_GREETING"}
		if v.opt.IncludeHiddenDefaults {
			want = []string{}
		}
		if got := export.ReportOf(input(def), v.opt).HiddenDefaults; got == nil || !slices.Equal(got, want) {
			t.Errorf("%v: hidden_defaults %v", v, got)
		}
	}
	if def.Variables[0].Default != "hunter2-canary" {
		t.Error("the export changed its input")
	}
}

// The report stays within the contract's 256 entries and names every
// affected list element.
//
// Task: TASK-0569 AC-01
func TestReportBound(t *testing.T) {
	def := format.TestServer()
	def.Variables = nil
	for i := range format.MaxVariables {
		def.Variables = append(def.Variables, format.Variable{EnvName: fmt.Sprintf("V%d", i), Name: fmt.Sprintf("V%d", i), Default: "yes", UserAccess: "hidden",
			Rules: format.Rules{Type: "boolean", Patterns: []string{}, Values: []string{}, TrueValue: ptr("yes"), FalseValue: ptr("no")}})
	}
	def.ConfigFiles = nil
	for i := range 4 {
		f := format.ConfigFile{Path: fmt.Sprintf("f%d.json", i), Parser: "json", Create: true}
		for j := range format.MaxEditsPerFile {
			f.Edits = append(f.Edits, format.ConfigEdit{Key: fmt.Sprintf("k%d", j), Value: "x", Type: "string"})
		}
		def.ConfigFiles = append(def.ConfigFiles, f)
	}
	if errs := format.Validate(def); len(errs) > 0 {
		t.Fatal(errs)
	}
	r := export.ReportOf(input(def), export.Options{Format: export.FormatPLCNv3})
	if len(r.Lossy) > export.MaxLossy || len(r.HiddenDefaults) != format.MaxVariables {
		t.Fatalf("%d entries, %d hidden defaults", len(r.Lossy), len(r.HiddenDefaults))
	}
	got := codes(r.Lossy)
	for _, want := range []string{"/config_files/0 field_unsupported", "/config_files/3 field_unsupported",
		"/variables/0 rule_unrepresentable", "/variables/63 rule_unrepresentable", "/variables/63 hidden_default_blanked"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q", want)
		}
	}
}

// S-07: the largest egg with the largest icon fits the 2 MiB bound in every
// format, and the importer accepts the file.
//
// Task: TASK-0569 AC-01
// AC: SPEC-0013 AC-09
func TestLargestExport(t *testing.T) {
	for name, script := range map[string]string{
		"plain":    strings.Repeat("echo hello world\n", format.MaxScriptBytes/17),
		"quotes":   strings.Repeat(`"`, 180<<10) + "\n",
		"newlines": "x" + strings.Repeat("\n", 180<<10),
		"control":  strings.Repeat("\x01", 80<<10),
	} {
		def := format.TestServer()
		def.StartupTimeoutSeconds = importer.DefaultStartupTimeout
		def.Install = &format.Install{Image: "ghcr.io/pterodactyl/installers:debian", Shell: "bash", Script: script, TimeoutSeconds: 1800}
		for i := 0; len(format.Validate(def)) == 0 && i < format.MaxVariables-1; i++ {
			def.Variables = append(def.Variables, format.Variable{EnvName: fmt.Sprintf("V%d", i), Name: fmt.Sprintf("V%d", i),
				Default: strings.Repeat("d", format.MaxValueBytes), UserAccess: "read", Rules: format.Rules{Type: "string", Patterns: []string{}, Values: []string{}}})
		}
		for len(format.Validate(def)) > 0 {
			def.Variables = def.Variables[:len(def.Variables)-1]
		}
		in := input(def)
		in.Icon = ptr("data:image/png;base64," + strings.Repeat("A", 1398126-22))
		for _, v := range variants() {
			data, err := export.File(in, v.opt, v.encoding)
			if err != nil {
				t.Errorf("%s %v: %v", name, v, err)
				continue
			}
			if len(data) > 2<<20 {
				t.Errorf("%s %v: %d bytes", name, v, len(data))
			}
			res, err := importer.Import(data, fixedClock)
			if err != nil || res.Definition == nil {
				t.Errorf("%s %v: %v%s", name, v, err, issues(res))
			} else if res.Definition.Install == nil || res.Definition.Install.Script != script {
				t.Errorf("%s %v: another script", name, v)
			}
		}
	}
}

// S-12: the filename has no path, quote or header character.
//
// Task: TASK-0569 AC-01
// AC: SPEC-0013 AC-09
func TestFilename(t *testing.T) {
	allowed := regexp.MustCompile(`^egg-[a-z0-9-]{1,64}\.(json|yaml)$`)
	for _, c := range [][2]string{
		{"Paper", "egg-paper.json"},
		{"Halvo test server", "egg-halvo-test-server.json"},
		{`../../etc/passwd"; x="`, "egg-etc-passwd-x.json"},
		{"a\r\nSet-Cookie: b", "egg-a-set-cookie-b.json"},
		{"日本", "egg-export.json"},
		{"--", "egg-export.json"},
		{"Müller's Egg!", "egg-m-ller-s-egg.json"},
		{strings.Repeat("a", 63) + " b", "egg-" + strings.Repeat("a", 63) + ".json"},
	} {
		name, want := c[0], c[1]
		got := export.Filename(name, export.EncodingJSON)
		if got != want || !allowed.MatchString(got) {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
	if got := export.Filename("Paper", export.EncodingYAML); got != "egg-paper.yaml" {
		t.Error(got)
	}
}

// Exports are stable: the same egg gives the same bytes, with members in
// the upstream order (the first image and startup command are defaults).
//
// Task: TASK-0569 AC-01
func TestExportOrder(t *testing.T) {
	def := format.TestServer()
	def.Images = []format.Image{{Label: "Z", Ref: "a/z:1"}, {Label: "A", Ref: "a/a:1"}, {Label: "10", Ref: "a/ten:1"}}
	for _, v := range variants() {
		first, err := export.File(input(def), v.opt, v.encoding)
		if err != nil {
			t.Fatal(err)
		}
		for range 5 {
			if again, _ := export.File(input(def), v.opt, v.encoding); string(again) != string(first) {
				t.Fatalf("%v: not stable", v)
			}
		}
		s := string(first)
		if z, a, ten := strings.Index(s, "a/z:1"), strings.Index(s, "a/a:1"), strings.Index(s, "a/ten:1"); z > a || a > ten {
			t.Errorf("%v: images reordered", v)
		}
		if v.encoding == export.EncodingJSON && !json.Valid(first) {
			t.Errorf("%v: invalid JSON", v)
		}
	}
}
