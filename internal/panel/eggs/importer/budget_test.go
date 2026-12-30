package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// costlyRules are as many rules with a pattern of the largest size as a
// variable may have. A longer pattern is dropped before it is compiled.
func costlyRules() []string {
	return slices.Repeat([]string{"regex:/" + strings.Repeat("a", MaxPatternBytes) + "/"}, MaxRules)
}

// namesOf is a startup line of the largest size that names one variable again
// and again.
func namesOf(variable string) string {
	word := " {{" + variable + "}}"
	return "./server" + strings.Repeat(word, (egg.MaxTemplateBytes-len("./server"))/len(word))
}

// S-07: the rules of a variable are read once for all lines, and only if its
// name is one for arguments.
//
// Task: TASK-0565 AC-00
func TestVariableRulesAreReadOnce(t *testing.T) {
	reads, ticks := map[string]int{}, 0
	v := NewVariables(map[string][]string{"ARGS": costlyRules(), "FIXED_ARGS": append(costlyRules(), "required"), "MAP": costlyRules()})
	rules := v.rules
	v.rules = func(name string) ([]string, bool) { reads[name]++; return rules(name) }
	v.tick = func() error { ticks++; return nil }
	words := 0
	for range format.MaxStartupCommands {
		for name, want := range map[string][]string{"ARGS": {"ARGS"}, "FIXED_ARGS": nil, "MAP": nil} {
			line := namesOf(name)
			got, err := v.argumentWords(line)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("%s: arguments %v (%v), want %v", name, got, err, want)
			}
			words += strings.Count(line, " ") + 1
		}
	}
	if len(reads) != 2 || reads["ARGS"] != 1 || reads["FIXED_ARGS"] != 1 {
		t.Errorf("rules read %v, want each argument variable once", reads)
	}
	if ticks != words {
		t.Errorf("%d ticks of the budget for %d words", ticks, words)
	}
}

// S-07: an egg of the largest size whose lines name costly variables stays
// within the budget of the parser, which reads its clock every 64 ticks and
// before each pattern. The deadline also ends the import in the middle of the
// startup lines and of the rules.
//
// Task: TASK-0565 AC-00
func TestLargestEggStaysWithinBudget(t *testing.T) {
	lines := map[string]string{}
	for i := range format.MaxStartupCommands {
		lines[fmt.Sprint(i)] = namesOf("ARGS")
	}
	var variables []map[string]any
	for i := range format.MaxVariables {
		name := "ARGS"
		if i > 0 {
			name = fmt.Sprintf("ARGS_%d", i)
		}
		variables = append(variables, map[string]any{"name": name, "env_variable": name, "default_value": "", "rules": costlyRules()[:MaxRules/4]})
	}
	source := map[string]any{"meta": map[string]any{"version": FormatPLCNv3}, "startup_commands": lines, "variables": variables, "_comment": ""}
	data, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	source["_comment"] = strings.Repeat("x", MaxSourceBytes-len(data))
	if data, err = json.Marshal(source); err != nil || len(data) != MaxSourceBytes {
		t.Fatalf("%d bytes (%v), want %d", len(data), err, MaxSourceBytes)
	}

	start := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	reads := 0
	res, err := Import(data, Options{Now: func() time.Time { reads++; return start }})
	if err != nil || !res.Definition.Shell() {
		t.Fatalf("not imported in shell mode: %v", err)
	}
	patterns := format.MaxVariables * MaxRules / 4
	words := 2 * format.MaxStartupCommands * (strings.Count(lines["0"], " ") + 1) // read for the mode and for the report
	if most := patterns + (words+MaxNodes)/64; reads < patterns || reads > most {
		t.Errorf("%d clock reads, want one for each of the %d patterns and at most %d", reads, patterns, most)
	}

	expired := func(t *testing.T) *translator {
		t.Helper()
		b := &budget{now: func() time.Time { return start }, deadline: start.Add(time.Second)}
		root, err := parseJSON(data, 1, b)
		if err != nil {
			t.Fatal(err)
		}
		b.deadline = start
		return &translator{b: b, root: root, format: FormatPLCNv3}
	}
	if err := expired(t).classify(); !errors.Is(err, errDeadline) {
		t.Errorf("the startup lines pass the deadline: %v", err)
	}
	if err := expired(t).variables(&format.Definition{}, ""); !errors.Is(err, errDeadline) {
		t.Errorf("the rules pass the deadline: %v", err)
	}
}

// nativeEgg is a halvo.egg/v1 source with as many patterns as an egg may have,
// and with a default for each variable to match against its patterns.
func nativeEgg(t *testing.T, pattern string) []byte {
	t.Helper()
	d := format.Definition{
		Format: format.FormatV1, Name: "Costly", Author: "test@example.test", Tags: []string{}, Features: []string{},
		Images:      []format.Image{{Label: "Java 21", Ref: "ghcr.io/pterodactyl/yolks:java_21"}},
		Startup:     []format.StartupCommand{{Label: "Default", Argv: []string{"./server"}}},
		DefaultPort: 25565, Stop: format.Stop{Kind: format.StopNative}, StopTimeoutSeconds: 30, StartupTimeoutSeconds: 300,
		Started:     format.Started{Substrings: []string{}, Regexes: slices.Repeat([]string{pattern}, format.MaxStartedEntries)},
		ConfigFiles: []format.ConfigFile{}, FileDenylist: []string{},
	}
	for i := range format.MaxVariables {
		d.Variables = append(d.Variables, format.Variable{EnvName: fmt.Sprintf("V%d", i), Name: fmt.Sprintf("V%d", i), Default: "aaaa", UserAccess: "write",
			Rules: format.Rules{Type: "string", Patterns: slices.Repeat([]string{pattern}, format.MaxPatterns), Values: []string{}}})
	}
	data, err := format.Canonical(d)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// S-07: the cost of the patterns bounds the final validation of a native egg, not
// the clock: with as many patterns as an egg may have, and a clock on which the
// deadline passes after a few reads, the result is the same.
//
// Task: TASK-0662 AC-01
func TestValidationOfPatternsReadsNoClock(t *testing.T) {
	start := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	repeats := func(n int) string { return strings.Repeat(".{0,1000}", n) } // about 4000 each
	largest := format.MaxPatternProgram / 4000
	for pattern, valid := range map[string]bool{"a": true, repeats(largest): true, repeats(largest + 1): false} {
		for _, step := range []time.Duration{0, Deadline / 40} {
			reads := 0
			res, err := Import(nativeEgg(t, pattern), Options{Now: func() time.Time { reads++; return start.Add(time.Duration(reads) * step) }})
			if err != nil || res.ErrorCount == 0 != valid {
				t.Errorf("%d bytes of patterns, %v each read: %v, %d errors, want valid %v", len(pattern), step, err, res.ErrorCount, valid)
			}
			if most := 3 + MaxNodes/64; reads > most {
				t.Errorf("%d clock reads, want at most %d", reads, most)
			}
		}
	}
}

// An egg with a pattern over the size limit is still imported: the pattern is
// dropped with a warning, like one that RE2 does not take.
//
// Task: TASK-0662 AC-02
func TestTooLargePatternIsDropped(t *testing.T) {
	large := strings.Repeat("x{1000}", 7)
	data, err := json.Marshal(map[string]any{
		"meta": map[string]any{"version": FormatPTDLv2}, "name": "Large", "author": "test@example.test", "startup": "./server",
		"docker_images": map[string]any{"Java 21": "ghcr.io/pterodactyl/yolks:java_21"},
		"config":        map[string]any{"files": "{}", "logs": "{}", "stop": "stop", "startup": `{"done": ["Done", "regex:` + large + `", "regex:up$"]}`},
		"variables": []map[string]any{{"name": "V", "env_variable": "V", "default_value": "x", "user_viewable": true, "user_editable": true,
			"rules": []string{"required", "regex:/" + large + "/", "regex:/x/"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Import(data, Options{})
	if err != nil || res.ErrorCount != 0 {
		t.Fatalf("not imported: %v, %v", err, res.Issues)
	}
	if got := res.Definition.Started.Regexes; !slices.Equal(got, []string{"up$"}) {
		t.Errorf("started patterns %q", got)
	}
	if got := res.Definition.Variables[0].Rules.Patterns; !slices.Equal(got, []string{"x"}) {
		t.Errorf("rule patterns %q", got)
	}
	dropped := 0
	for _, i := range res.Issues {
		if i.Severity == SeverityWarning && strings.Contains(i.Detail, "too complex") {
			dropped++
		}
	}
	if dropped != 2 {
		t.Errorf("%d warnings about the size, want 2: %v", dropped, res.Issues)
	}
}

// freeText answers without compiling a pattern what the translated rules say.
//
// Task: TASK-0565 AC-00
func TestFreeTextMatchesTranslation(t *testing.T) {
	rules := []string{"", "nullable", "required", " required ", "string", "integer", "numeric", "boolean", "in:a,b", "max:5", "alpha_dash", "url", "sometimes", "unknown:1",
		"regex:/^[a-z]*$/", "regex:/" + patternNumeric + "/", "regex:#" + patternNumeric + "#u", "regex:/" + patternNumeric + "/i", "regex:/a(?=b)/", "regex:"}
	for _, a := range rules {
		for _, b := range rules {
			list := []string{a, b}
			r, _ := TranslateRules(list, "")
			want := !r.Required && r.Type == "string" && !slices.Contains(r.Patterns, patternNumeric)
			if got := freeText(list); got != want {
				t.Errorf("%q: free text %v, translated rules say %v", list, got, want)
			}
		}
	}
}
