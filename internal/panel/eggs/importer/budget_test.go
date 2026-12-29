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

// costlyRules are as many rules of the largest size as a variable may have.
func costlyRules() []string {
	return slices.Repeat([]string{"regex:/" + strings.Repeat("a", MaxRuleBytes-8) + "/"}, MaxRules)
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
