package format_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// The keys are those of the daemon's editors (configfile.ValidKey): what one
// refuses would make every server of the egg fail.
//
// Task: TASK-0566 AC-02
func TestEditKeys(t *testing.T) {
	tree := []string{"a", "a.b", "a[0].b", "a[]", "[0][1]", "a.[0]", "*[0].*", "a[b]", "a[0]b[1]", `a\[0\]`, `a\\[0]`, "a[9999]", "a[", "a]", "é.ü", strings.Repeat("a.", 63) + "a", strings.Repeat("a[0].", 31) + "a[0]"}
	for parser, keys := range map[string]struct{ valid, invalid []string }{
		"json": {append(tree, "<<"), []string{"", ".a", "a.", "a..b", `a\`, `a\b`, "a[10000]", "a[99999999999999999999]", "a[0].", strings.Repeat("a.", 64) + "a", strings.Repeat("a[0].", 32) + "a", "a\tb"}},
		"yaml": {append(tree, `a\.<<`, "<<a"), []string{"<<", "a.<<.b", "<<[0]", "a..b"}},
		"toml": {[]string{"a", "a.b[0].c", "a[0][1]", `\[a\]`, "a[b]"}, []string{"*", "a.*", "a[]", "[0]", "[0].a", "a..b"}},
		"xml":  {[]string{"a", "a.b", "a.*.@id", "*", "x:a.b-c", `a\.b`, "é"}, []string{"@id", "a.@id.b", "a.@", "a[0]", `a\[0\]`, "1a", "a b", "a/b", "a..b", strings.Repeat("a.", 64) + "a"}},
	} {
		for _, k := range keys.valid {
			if !format.ValidEditKey(parser, k) {
				t.Errorf("%s: %q is refused", parser, k)
			}
		}
		for _, k := range keys.invalid {
			if format.ValidEditKey(parser, k) {
				t.Errorf("%s: %q is accepted", parser, k)
			}
		}
	}
}

// Task: TASK-0566 AC-02
func TestEditPatterns(t *testing.T) {
	for _, p := range []string{"a", `^(127\.0\.0\.1|localhost)(:\d{1,5})?$`, strings.Repeat("a", 1024), "(?P<name>x)", "x{800}"} {
		if new(format.Patterns).CheckEdit(p) != nil {
			t.Errorf("%q is refused", p)
		}
	}
	for _, p := range []string{"", strings.Repeat("a", 1025), "(", "(?=a)", `(a)\1`, "((a{30}){30}){9}", "x{1000}", "\xff", "a\x00"} {
		if new(format.Patterns).CheckEdit(p) == nil {
			t.Errorf("%q is accepted", p)
		}
	}
}

// A rule and a started pattern are bounded in their compiled size, with room for
// every pattern of a common form (S-07).
//
// Task: TASK-0662 AC-01
func TestPatternSize(t *testing.T) {
	validate := func(pattern string) []string {
		d := base()
		d.Started.Regexes = []string{pattern}
		d.Variables[0].Rules.Patterns = []string{pattern}
		return pointers(format.Validate(d))
	}
	for _, p := range []string{`^[\w .-]{1,1000}$`, `^(([a-z0-9-]{1,63}\.){1,8}[a-z]{2,63}|(\d{1,3}\.){3}\d{1,3})(:\d{1,5})?$`, strings.Repeat("a", 1024), strings.Repeat("x{1000}", 6)} {
		if got := validate(p); len(got) != 0 {
			t.Errorf("%q is refused at %v", p, got)
		}
	}
	for _, p := range []string{strings.Repeat("x{1000}", 7), strings.Repeat(".{0,1000}", 113), "((a{30}){30}){9}" + strings.Repeat("x{1000}", 5), "("} {
		if got := validate(p); !slices.Equal(got, []string{"/started/regexes/0", "/variables/0/rules/patterns/0"}) {
			t.Errorf("%q is refused at %v", p, got)
		}
	}
	if err := new(format.Patterns).Check(strings.Repeat("x{1000}", 7)); !errors.Is(err, format.ErrPatternCost) {
		t.Errorf("a large pattern: %v", err)
	}
}

// Validation and strict decoding of path_template and when_current_matches,
// and the canonical form: a definition without them is unchanged.
//
// Task: TASK-0566 AC-02
func TestNewerConfigFiles(t *testing.T) {
	plain, err := format.Canonical(base())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "path_template") || strings.Contains(string(plain), "when_current_matches") || base().NewerConfigFiles() {
		t.Errorf("a plain egg has the new members: %s", plain)
	}
	env := base().Variables[0].EnvName
	file := func(d *format.Definition) *format.ConfigFile { return &d.ConfigFiles[0] }
	for _, c := range []struct {
		name   string
		mut    func(f *format.ConfigFile)
		errors []string
	}{
		{"template", func(f *format.ConfigFile) { f.Path, f.PathTemplate = "a/{{var."+env+"}}/x-{{server.id}}.yml", true }, nil},
		{"template without a placeholder", func(f *format.ConfigFile) { f.PathTemplate = true }, nil},
		{"template with an undeclared variable", func(f *format.ConfigFile) { f.Path, f.PathTemplate = "{{var.NOPE}}", true }, []string{"/config_files/0/path"}},
		{"template that leaves the directory", func(f *format.ConfigFile) { f.Path, f.PathTemplate = "../{{server.id}}", true }, []string{"/config_files/0/path"}},
		{"absolute template", func(f *format.ConfigFile) { f.Path, f.PathTemplate = "/{{server.id}}", true }, []string{"/config_files/0/path"}},
		{"open placeholder", func(f *format.ConfigFile) { f.Path, f.PathTemplate = "{{server.id", true }, []string{"/config_files/0/path"}},
		{"long template", func(f *format.ConfigFile) { f.Path, f.PathTemplate = strings.Repeat("a", 244)+"{{server.id}}", true }, []string{"/config_files/0/path"}},
		{"pattern", func(f *format.ConfigFile) { f.Edits[0].WhenCurrentMatches = new("^a$") }, nil},
		{"invalid pattern", func(f *format.ConfigFile) { f.Edits[0].WhenCurrentMatches = new("(") }, []string{"/config_files/0/edits/0/when_current_matches"}},
		{"empty pattern", func(f *format.ConfigFile) { f.Edits[0].WhenCurrentMatches = new("") }, []string{"/config_files/0/edits/0/when_current_matches"}},
		{"two conditions", func(f *format.ConfigFile) {
			f.Edits[0].WhenCurrentMatches, f.Edits[0].WhenCurrentEquals = new("a"), new("a")
		}, []string{"/config_files/0/edits/0/when_current_matches"}},
		{"array element", func(f *format.ConfigFile) { f.Parser, f.Edits[0].Key = "json", "a[0]" }, nil},
		{"every element", func(f *format.ConfigFile) { f.Parser, f.Edits[0].Key = "yaml", "a[].b" }, nil},
		{"toml table", func(f *format.ConfigFile) { f.Parser, f.Edits[0].Key = "toml", "a[1].b" }, nil},
		{"escaped bracket", func(f *format.ConfigFile) { f.Parser, f.Edits[0].Key = "json", `a\[0\]` }, nil},
	} {
		d := base()
		c.mut(file(&d))
		if got := pointers(format.Validate(d)); !slices.Equal(got, c.errors) {
			t.Errorf("%s: %v, want %v", c.name, got, c.errors)
		}
		if !d.NewerConfigFiles() {
			t.Errorf("%s: an older node gets it", c.name)
		}
		data, err := format.Canonical(d)
		if err != nil {
			t.Fatal(err)
		}
		if back, errs, err := format.DecodeJSON(data); err != nil || !slices.Equal(pointers(errs), c.errors) {
			t.Errorf("%s: decoded %+v %v %v", c.name, back, errs, err)
		} else if again, _ := format.Canonical(back); string(again) != string(data) {
			t.Errorf("%s: decoding changes %s to %s", c.name, data, again)
		}
	}
	for _, c := range []struct{ parser, key string }{{"json", "a[b].c"}, {"yaml", "a.0"}, {"properties", "a[0]"}, {"ini", "a[0]"}, {"file", "a[0]"}} {
		d := base()
		file(&d).Parser, file(&d).Edits[0].Key = c.parser, c.key
		if d.NewerConfigFiles() {
			t.Errorf("%s %q needs a newer node", c.parser, c.key)
		}
	}
	explicit := strings.Replace(strings.Replace(string(plain), `"create":true,`, `"create":true,"path_template":false,`, 1), `"when_current_equals":null`, `"when_current_equals":null,"when_current_matches":null`, 1)
	if explicit == string(plain) {
		t.Fatal("the test egg has no config edit")
	}
	d, errs, err := format.DecodeJSON([]byte(explicit))
	if again, _ := format.Canonical(d); err != nil || len(errs) != 0 || string(again) != string(plain) {
		t.Errorf("explicit defaults: %v %v %s", errs, err, again)
	}
	for _, bad := range []string{`"path_template":null,`, `"path_template":"true",`} {
		if _, errs, _ := format.DecodeJSON([]byte(strings.Replace(string(plain), `"create":true,`, `"create":true,`+bad, 1))); !slices.Equal(pointers(errs), []string{"/config_files/0/path_template"}) {
			t.Errorf("%s: %v", bad, errs)
		}
	}
}
