package export_test

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

var foreignFormats = []string{export.FormatPTDLv2, export.FormatPLCNv3}

// reported tells whether the report has an entry at p or below it.
func reported(def format.Definition, formatName, p string) bool {
	for _, l := range lost(def, formatName) {
		if l.Pointer == p || strings.HasPrefix(l.Pointer, p+"/") {
			return true
		}
	}
	return false
}

func ruleText(t *testing.T, def format.Definition, formatName string, i int) string {
	t.Helper()
	list := member(t, def, formatName, "variables").([]any)
	return fmt.Sprint(list[i].(map[string]any)["rules"])
}

func variable(env, value string, r format.Rules) format.Variable {
	if r.Patterns == nil {
		r.Patterns = []string{}
	}
	if r.Values == nil {
		r.Values = []string{}
	}
	return format.Variable{EnvName: env, Name: env, Default: value, UserAccess: "write", Rules: r}
}

func valid(t *testing.T, def format.Definition) {
	t.Helper()
	if errs := format.Validate(def); len(errs) > 0 {
		t.Fatalf("invalid definition: %v", errs)
	}
}

// Laravel's boolean rule accepts the strings "0" and "1" only, so the
// bundled Paper and Vanilla eggs name their literals.
//
// Task: TASK-0569 AC-01
func TestBooleanLiterals(t *testing.T) {
	named := 0
	for _, name := range defaults.Names {
		def, err := defaults.Definition(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range foreignFormats {
			for i, v := range def.Variables {
				if v.Rules.Type != "boolean" || (*v.Rules.TrueValue == "1" && *v.Rules.FalseValue == "0") {
					continue
				}
				named++
				if got := ruleText(t, def, f, i); !strings.Contains(got, "in:true,false") || strings.Contains(got, "boolean") || (v.Default != "true" && v.Default != "false") {
					t.Errorf("%s %s %s: rules %s refuse the default %q", name, f, v.EnvName, got, v.Default)
				}
				if !reported(def, f, fmt.Sprintf("/variables/%d/rules/type", i)) {
					t.Errorf("%s %s %s: the enum is not reported", name, f, v.EnvName)
				}
			}
		}
	}
	if named != 8 {
		t.Errorf("%d variables with other literals checked, want 8", named)
	}
	def := base()
	def.Variables = append(def.Variables, variable("B", "1", format.Rules{Type: "boolean", TrueValue: ptr("1"), FalseValue: ptr("0")}))
	for _, f := range foreignFormats {
		if got := ruleText(t, def, f, len(def.Variables)-1); !strings.Contains(got, "boolean") || len(lost(def, f)) != 0 {
			t.Errorf("%s: %s %v", f, got, lost(def, f))
		}
	}
}

// Pelican 1.0 rewrites the legacy server.build.env.SERVER_PORT,
// SERVER_IP and SERVER_MEMORY by prefix, so the export uses its own keys.
//
// Task: TASK-0569 AC-01
func TestPelicanVariableKeys(t *testing.T) {
	for _, env := range []string{"SERVER_PORT_QUERY", "SERVER_IP_ALIAS", "SERVER_MEMORY_MAX"} {
		def := base()
		def.Variables = append(def.Variables, variable(env, "1", format.Rules{Type: "string"}))
		def.ConfigFiles = []format.ConfigFile{{Path: "a.json", Parser: "json", Create: true, Edits: []format.ConfigEdit{{Key: "k", Value: "{{var." + env + "}}", Type: "auto"}}}}
		valid(t, def)
		files := fmt.Sprint(member(t, def, export.FormatPLCNv3, "config", "files"))
		if !strings.Contains(files, "{{server.environment."+env+"}}") || len(lost(def, export.FormatPLCNv3)) != 0 {
			t.Errorf("%s: %s", env, files)
		}
		if files := fmt.Sprint(member(t, def, export.FormatPTDLv2, "config", "files")); !strings.Contains(files, "{{server.build.env."+env+"}}") {
			t.Errorf("%s: ptdl_v2: %s", env, files)
		}
	}
}

// Pelican 1.0 has no server.build.cpu and server.build.disk.
//
// Task: TASK-0569 AC-01
func TestPelicanLimits(t *testing.T) {
	for _, key := range []string{"server.cpu_percent", "server.disk_mib"} {
		def := base()
		def.ConfigFiles = []format.ConfigFile{{Path: "a.json", Parser: "json", Create: true, Edits: []format.ConfigEdit{{Key: "k", Value: "{{" + key + "}}", Type: "auto"}}}}
		valid(t, def)
		files := fmt.Sprint(member(t, def, export.FormatPLCNv3, "config", "files"))
		if strings.Contains(files, "server.build") || !reported(def, export.FormatPLCNv3, "/config_files/0") {
			t.Errorf("%s: %s", key, files)
		}
		if l := lost(def, export.FormatPTDLv2); len(l) != 0 { // Pterodactyl has both
			t.Errorf("%s: ptdl_v2 loses %v", key, l)
		}
	}
}

// A list of 256 values comes back from both upstream formats while its rule is
// at most as long as the importer takes. One byte more, and the report says that
// the list is left out.
//
// Task: TASK-0703
func TestLongListRoundTrip(t *testing.T) {
	for over, representable := range []bool{true, false} {
		list := make([]string, format.MaxEnumValues)
		for i := range list {
			list[i] = fmt.Sprintf("m%03d", i)
		}
		for i := 0; len("in:"+strings.Join(list, ",")) < importer.MaxRuleBytes+over; i++ {
			list[i%len(list)] += "x"
		}
		def := base()
		def.Variables = append(def.Variables, format.Variable{EnvName: "MAP", Name: "Map", Default: list[2], UserAccess: "write",
			Rules: format.Rules{Type: "enum", Required: true, Patterns: []string{}, Values: list}})
		valid(t, def)
		pointer := fmt.Sprintf("/variables/%d/rules/values", len(def.Variables)-1)
		for _, v := range variants() {
			report := export.ReportOf(input(def), v.opt)
			if v.opt.Format != export.FormatHalvo && reported(def, v.opt.Format, pointer) == representable {
				t.Errorf("%s, %d bytes over: report %v", v, over, report.Lossy)
			}
			if errs := roundTrip(t, def, v, report); len(errs) != 0 {
				t.Errorf("%s, %d bytes over: %s", v, over, strings.Join(errs, "; "))
			}
		}
	}
}

// Laravel reads the list of in: as CSV: a value that starts with
// a quote loses it or swallows the values after it.
//
// Task: TASK-0569 AC-01
func TestEnumQuotes(t *testing.T) {
	for _, values := range [][]string{{`"a"`, "b"}, {`"a`, "b", "c"}, {"b", ` "a"`}} {
		def := base()
		def.Variables = append(def.Variables, variable("E", "b", format.Rules{Type: "enum", Values: values}))
		valid(t, def)
		i := len(def.Variables) - 1
		for _, f := range foreignFormats {
			got := ruleText(t, def, f, i)
			if strings.Contains(got, "in:") || !reported(def, f, fmt.Sprintf("/variables/%d/rules", i)) {
				t.Errorf("%s: %s is not reported", f, got)
			}
		}
	}
}

// Wings applies these edits whatever the file holds: an empty
// condition is none, and ini, file and xml know no condition.
//
// Task: TASK-0569 AC-01
func TestEditConditions(t *testing.T) {
	for _, c := range []struct{ parser, key, value, when string }{
		{"json", "k", "new", ""}, {"yaml", "k", "new", ""}, {"properties", "k", "new", ""},
		{"ini", "a.k", "new", "old"}, {"file", "k=", "k=new", "old"}, {"xml", "a.k", "new", "old"},
	} {
		def := base()
		def.ConfigFiles = []format.ConfigFile{{Path: "a.cfg", Parser: c.parser, Create: true,
			Edits: []format.ConfigEdit{{Key: c.key, Value: c.value, Type: "auto", WhenCurrentEquals: ptr(c.when)}}}}
		valid(t, def)
		for _, f := range foreignFormats {
			files := fmt.Sprint(member(t, def, f, "config", "files"))
			if strings.Contains(files, "new") || !reported(def, f, "/config_files/0") {
				t.Errorf("%s %s: condition %q: %s", f, c.parser, c.when, files)
			}
		}
	}
}

// Wings compiles a done string with the prefix regex:.
//
// Task: TASK-0569 AC-01
func TestStartedPrefix(t *testing.T) {
	def := base()
	def.Started = format.Started{Substrings: []string{"regex:^Done$", "Done"}, Regexes: []string{}}
	valid(t, def)
	for _, f := range foreignFormats {
		got := fmt.Sprint(member(t, def, f, "config", "startup"))
		if got != `{"done":"Done"}` || codes(lost(def, f)) != "/started/substrings/0 field_unsupported" {
			t.Errorf("%s: %s %v", f, got, lost(def, f))
		}
	}
}

// PCRE needs the flag u to match characters, but u widens \w, \d, \s and \b.
// A pattern that means something else either way is reported.
//
// Task: TASK-0569 AC-01
func TestPatternFlag(t *testing.T) {
	values := []string{"", "a", "ab", "aé", "é", "éé", "日本", "a日", "1é1", "aéa", "🎮", "a b", "é é", "\u00a0", "\u0085", "٣", "a,,,b"}
	for _, c := range []struct{ pattern, flags string }{
		{`^\x{20AC}$`, "u"}, {`^.{1,8}$`, "u"}, {`^[^a]$`, "u"}, {`^[a-z]+$`, "u"}, {`^\\w$`, "u"}, {`^[\]\\d]+$`, "u"}, {`^a{2}b{1,}$`, "u"}, {`^[]{,3}]$`, "u"},
		{`^\w+$`, ""}, {`^[\w.-]+\.jar$`, ""}, {`^\d{1,3}$`, ""}, {`^\S+$`, ""}, {`^\S*.*$`, ""}, {`^\d+(\..*)?$`, ""}, {`\bab\b`, ""}, {`^(?:\S)*$`, ""}, {`(?i)^[a-z]\d$`, ""},
		{`^\w.$`, "-"}, {`^\S$`, "-"}, {`^\S{2,}$`, "-"}, {`^.+\S+$`, "-"}, {`^(\S+,)*$`, "-"}, {`^\w*é$`, "-"}, {`^\d*\p{L}*$`, "-"}, {`^[\wé]*$`, "-"},
		{`^a.*\B.*a$`, "-"}, {`^\d\x{20AC}$`, "-"}, {`^[^\s]?$`, "-"},
		{`^[\d\x{80}-\x{10ffff}]+$`, "-"}, {`\A[\x{80}-\x{10ffff}]*\b`, "-"}, {`a*\B`, "-"},
		{`a{,3}`, "-"}, {`a{ 1, 3 }`, "-"}, {`^[[.a.]$`, "-"}, {`^[a[=b]$`, "-"}, {`^[[:alpha:]]$`, "-"}, {`^[^[:digit:]]$`, "-"}, {`^\v$`, "-"},
	} {
		def := base()
		def.Variables = append(def.Variables, variable("P", "", format.Rules{Type: "string", Patterns: []string{c.pattern}}))
		valid(t, def)
		i := len(def.Variables) - 1
		rules := member(t, def, export.FormatPLCNv3, "variables", strconv.Itoa(i), "rules").([]any)
		got := codes(lost(def, export.FormatPLCNv3))
		if c.flags == "-" {
			if len(rules) != 2 || got != fmt.Sprintf("/variables/%d/rules/patterns/0 rule_unrepresentable", i) {
				t.Errorf("%s: %v, report %q", c.pattern, rules, got)
			}
			continue
		}
		if want := "regex:/" + c.pattern + "/" + c.flags; len(rules) != 3 || rules[2] != want || got != "" {
			t.Errorf("%s: %v, want %s, report %q", c.pattern, rules, want, got)
		}
		if c.flags == "u" {
			continue
		}
		// Without u PCRE sees bytes: the same pattern on one character per byte.
		re := regexp.MustCompile(c.pattern)
		for _, v := range values {
			var bytewise []rune
			for _, b := range []byte(v) {
				bytewise = append(bytewise, rune(b))
			}
			if re.MatchString(v) != re.MatchString(string(bytewise)) {
				t.Errorf("%s: %q as bytes gives another result", c.pattern, v)
			}
		}
	}
}

// An update URL with parameters or a fragment stays in the file with a
// warning; one with user info is left out. No entry shows any part of it.
//
// Task: TASK-0569 AC-01
func TestUpdateURL(t *testing.T) {
	for _, c := range []struct {
		url     string
		dropped bool
		want    string
	}{
		{"https://eggs.example.test/egg.json", false, ""},
		{"https://eggs.example.test/egg.json?", false, ""},
		{"https://eggs.example.test/egg.json#", false, ""},
		{"https://eggs.example.test/egg.json?token=CANARY", false, "/source/update_url update_url_has_query"},
		{"https://eggs.example.test/egg.json#CANARY", false, "/source/update_url update_url_has_query"},
		{"", true, "/source/update_url field_unsupported"},
	} {
		in := input(base())
		in.UpdateURL, in.UpdateURLDropped = &c.url, c.dropped
		for _, v := range variants() {
			if got := codes(export.ReportOf(in, v.opt).Lossy); got != c.want {
				t.Errorf("%v %q: %q, want %q", v, c.url, got, c.want)
			}
			data, err := export.File(in, v.opt, v.encoding)
			if err != nil {
				t.Fatal(err)
			}
			res, err := importer.Import(data, fixedClock)
			if err != nil {
				t.Fatal(err)
			}
			if c.dropped != (res.UpdateURL == nil) || (!c.dropped && *res.UpdateURL != c.url) {
				t.Errorf("%v %q: the file has %v", v, c.url, res.UpdateURL)
			}
		}
	}
}

// Symfony's YAML reader, so Pelican, refuses an explicit "? " key.
//
// Task: TASK-0569 AC-01
func TestYAMLLabels(t *testing.T) {
	for _, label := range []string{strings.Repeat("日", 43), strings.Repeat("я", 64), "a\u0085b", "a\u2028b", `label_0: "x\\`, "? a", "日: #"} {
		def := base()
		def.Images[0].Label = label
		valid(t, def)
		data, err := export.File(input(def), export.Options{Format: export.FormatPLCNv3}, export.EncodingYAML)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(strings.TrimLeft(line, " "), "? ") {
				t.Errorf("label of %d bytes: %.60s", len(label), line)
			}
		}
		if res, err := importer.Import(data, fixedClock); err != nil || res.Definition == nil || res.Definition.Images[0].Label != label {
			t.Errorf("label %q does not come back: %v", label, err)
		}
	}
}

// A script that looks like a long stand-in key once cost seconds of CPU per
// export (S-07); the search for a free key is one pass now.
//
// Task: TASK-0569 AC-01
func TestYAMLKeySearchIsLinear(t *testing.T) {
	def := base()
	def.Install = &format.Install{Image: "alpine:3", Shell: "ash", TimeoutSeconds: 900, Script: "#label" + strings.Repeat("_", 250000)}
	valid(t, def)
	start := time.Now()
	data, err := export.File(input(def), export.Options{Format: export.FormatHalvo}, export.EncodingYAML)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the export took %s", d)
	}
	if res, err := importer.Import(data, fixedClock); err != nil || res.Definition == nil || res.Definition.Install.Script != def.Install.Script {
		t.Errorf("the script does not come back: %v", err)
	}
}
