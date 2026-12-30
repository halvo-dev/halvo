package format

import (
	"encoding/json"
	"errors"
	"os"
	"regexp/syntax"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/platform/problem"
)

type repeated struct {
	Prefix, Repeat, Suffix string
	Count, Cost            int
}

func (r repeated) pattern() string { return r.Prefix + strings.Repeat(r.Repeat, r.Count) + r.Suffix }

// The keys and costs that panel and daemon share; configfile has the same test.
//
// Task: TASK-0566 AC-02
func TestSharedConfigEditRules(t *testing.T) {
	data, err := os.ReadFile("testdata/config-edit-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var rules struct {
		Keys      struct{ Valid, Invalid []string } `json:"ini_keys"`
		Costs     []repeated                        `json:"pattern_costs"`
		TooLarge  []repeated                        `json:"patterns_too_large"`
		TooCostly []repeated                        `json:"patterns_too_costly"`
	}
	if err := json.Unmarshal(data, &rules); err != nil || len(rules.Keys.Valid) == 0 || len(rules.Keys.Invalid) == 0 || len(rules.Costs) == 0 || len(rules.TooLarge) == 0 || len(rules.TooCostly) == 0 {
		t.Fatalf("%+v %v", rules, err)
	}
	for _, k := range rules.Keys.Valid {
		if !ValidEditKey("ini", k) {
			t.Errorf("%q is refused", k)
		}
	}
	for _, k := range rules.Keys.Invalid {
		if ValidEditKey("ini", k) {
			t.Errorf("%q is accepted", k)
		}
	}
	for _, c := range rules.Costs {
		var p Patterns
		if err := p.Check(c.pattern()); err != nil || p.cost != c.Cost {
			t.Errorf("%.30q × %d: cost %d (%v), want %d", c.pattern(), c.Count, p.cost, err, c.Cost)
		}
	}
	for _, c := range rules.TooLarge {
		if err := new(Patterns).Check(c.pattern()); !errors.Is(err, ErrPatternCost) {
			t.Errorf("%.30q × %d: %v", c.pattern(), c.Count, err)
		}
	}
	for _, c := range rules.TooCostly {
		if err := new(Patterns).Check(c.pattern()); !errors.Is(err, ErrPatternCost) {
			t.Errorf("%.30q × %d: %v", c.pattern(), c.Count, err)
		}
	}
}

// All patterns of an egg share one bound, wherever they stand, and each
// distinct one counts once (S-07).
//
// Task: TASK-0566 AC-02
func TestPatternsOfAnEggAreBoundedTogether(t *testing.T) {
	costly := func(i int) string { return "(?i)[" + strings.Repeat(`\pL`, 220) + strconv.Itoa(i) + "]" } // about 230,000 each
	egg := func(started, rule, a, b, c string) Definition {
		d := TestServer()
		d.Started.Regexes = []string{started}
		d.Variables = []Variable{{EnvName: "V", Name: "V", UserAccess: "read", Rules: Rules{Type: "string", Patterns: []string{rule}, Values: []string{}}}}
		d.ConfigFiles = []ConfigFile{{Path: "a.yml", Parser: "yaml"}}
		for _, p := range []string{a, b, c} {
			d.ConfigFiles[0].Edits = append(d.ConfigFiles[0].Edits, ConfigEdit{Key: "k", Type: "auto", WhenCurrentMatches: &p})
		}
		return d
	}
	pointers := func(errs []problem.FieldError) (out string) {
		for _, e := range errs {
			out += e.Pointer + " "
		}
		return out
	}
	if errs := Validate(egg(costly(1), costly(1), costly(1), costly(1), costly(1))); len(errs) != 0 {
		t.Errorf("one pattern five times: %v", pointers(errs))
	}
	if errs := Validate(egg(costly(1), costly(2), costly(3), costly(4), costly(1))); len(errs) != 0 {
		t.Errorf("four patterns: %v", pointers(errs))
	}
	if got := pointers(Validate(egg(costly(1), costly(2), costly(3), costly(4), costly(5)))); got != "/variables/0/rules/patterns/0 " {
		t.Errorf("five patterns: %q", got)
	}
}

// A default is matched only while the search is within the bound: this one
// would take seconds.
//
// Task: TASK-0566 AC-02
func TestPatternsCheckValue(t *testing.T) {
	r := Rules{Type: "string", Patterns: []string{"^" + strings.Repeat("x{0,1000}", 6) + "$"}}
	var p Patterns
	if err := p.CheckValue(r, strings.Repeat("x", MaxValueBytes-1)+"y"); err != nil || p.matched != 0 {
		t.Errorf("a costly search: %v, work %d", err, p.matched)
	}
	r.Patterns = []string{"^a+$", "b"}
	for value, want := range map[string]error{"aa": ErrValueRule, "ab": ErrValueRule, "": nil} {
		if err := p.CheckValue(r, value); !errors.Is(err, want) || !errors.Is(CheckValue(r, value), want) {
			t.Errorf("%q: %v, want %v", value, err, want)
		}
	}
}

// A key that the panel took before stays in the egg that has it, and only
// there.
//
// Task: TASK-0566 AC-02
func TestValidateUpdateKeepsStoredKeys(t *testing.T) {
	egg := func(path, parser, key string) Definition {
		d := TestServer()
		d.ConfigFiles = []ConfigFile{{Path: path, Parser: parser, Edits: []ConfigEdit{{Key: key, Value: "1", Type: "auto"}}}}
		return d
	}
	stored := egg("a.ini", "ini", "a.b.c")
	d := stored.Clone()
	d.Name, d.ConfigFiles[0].Edits[0].Value = "Renamed", "2"
	if errs := ValidateUpdate(d, stored); len(errs) != 0 {
		t.Errorf("the stored key: %v", errs)
	}
	for name, d := range map[string]Definition{"another key": egg("a.ini", "ini", "a.b.d"), "another file": egg("b.ini", "ini", "a.b.c"), "another parser": egg("a.ini", "xml", "a..b")} {
		if errs := ValidateUpdate(d, stored); len(errs) != 1 || errs[0].Pointer != "/config_files/0/edits/0/key" {
			t.Errorf("%s: %v", name, errs)
		}
	}
	if errs := Validate(stored); len(errs) != 1 {
		t.Errorf("a new egg: %v", errs)
	}
}

// A pattern that the panel took before stays in the egg that has it, in its
// rules and its started detection.
//
// Task: TASK-0662 AC-02
func TestValidateUpdateKeepsStoredPatterns(t *testing.T) {
	large := func(i int) string { return strings.Repeat("x{0,1000}", 7) + strconv.Itoa(i) }
	egg := func(started, rule string) Definition {
		d := TestServer()
		d.Started.Regexes = []string{started}
		d.Variables = []Variable{{EnvName: "V", Name: "V", UserAccess: "read", Rules: Rules{Type: "string", Patterns: []string{rule}, Values: []string{}}}}
		return d
	}
	stored := egg(large(1), large(2))
	if errs := Validate(stored); len(errs) != 2 {
		t.Errorf("a new egg: %v", errs)
	}
	d := stored.Clone()
	d.Name = "Renamed"
	if errs := ValidateUpdate(d, stored); len(errs) != 0 {
		t.Errorf("the stored patterns: %v", errs)
	}
	if errs := ValidateUpdate(egg(large(1), large(3)), stored); len(errs) != 1 || errs[0].Pointer != "/variables/0/rules/patterns/0" {
		t.Errorf("another pattern: %v", errs)
	}
	// A condition has a smaller limit of its own, which no stored rule lifts.
	d.ConfigFiles = []ConfigFile{{Path: "a.yml", Parser: "yaml", Edits: []ConfigEdit{{Key: "k", Type: "auto", WhenCurrentMatches: new(large(2))}}}}
	if errs := ValidateUpdate(d, stored); len(errs) != 1 || errs[0].Pointer != "/config_files/0/edits/0/when_current_matches" {
		t.Errorf("the pattern of a rule as a condition: %v", errs)
	}
}

// The patterns that stay in an egg count before the new ones, so an egg does
// not grow beyond the bound with every update. One that is beyond it already
// stays editable and takes no new pattern, until it has room again.
//
// Task: TASK-0662 AC-02
func TestUpdatesShareThePatternBound(t *testing.T) {
	costly := func(i int) string { return "(?i)[" + strings.Repeat(`\pL`, 220) + strconv.Itoa(i) + "]" } // about 230,000 each: four fit
	egg := func(condition string, rules ...string) Definition {
		d := TestServer()
		d.Variables = []Variable{}
		for i, p := range rules {
			name := "V" + strconv.Itoa(i)
			d.Variables = append(d.Variables, Variable{EnvName: name, Name: name, UserAccess: "read", Rules: Rules{Type: "string", Patterns: []string{p}, Values: []string{}}})
		}
		d.ConfigFiles = []ConfigFile{{Path: "a.yml", Parser: "yaml", Edits: []ConfigEdit{{Key: "k", Type: "auto", WhenCurrentMatches: &condition}}}}
		return d
	}
	pointers := func(errs []problem.FieldError) (out string) {
		for _, e := range errs {
			out += e.Pointer + " "
		}
		return out
	}

	stored := egg("^a$", costly(1), costly(2))
	for i, step := range []struct {
		next Definition
		want string
	}{
		{egg("^a$", costly(1), costly(2), costly(3), costly(4)), ""},
		// The new pattern stands first and is refused all the same.
		{egg("^a$", costly(5), costly(1), costly(2), costly(3), costly(4)), "/variables/0/rules/patterns/0 "},
		{egg("^a$", costly(5), costly(6), costly(3), costly(4)), ""},
		{egg("^a$", costly(5), costly(6), costly(3), costly(4), costly(7)), "/variables/4/rules/patterns/0 "},
	} {
		got := pointers(ValidateUpdate(step.next, stored))
		if got != step.want {
			t.Errorf("update %d: %q, want %q", i+1, got, step.want)
		}
		if got == "" {
			stored = step.next
		}
	}

	over := egg("^a$", costly(1), costly(2), costly(3), costly(4), costly(5), costly(6))
	if len(Validate(over)) == 0 {
		t.Fatal("the egg is within the bound")
	}
	d := over.Clone()
	d.Name = "Renamed"
	if got := pointers(ValidateUpdate(d, over)); got != "" {
		t.Errorf("an egg beyond the bound cannot be edited: %q", got)
	}
	d.Started.Regexes = []string{"new"}
	d.ConfigFiles[0].Edits = append(d.ConfigFiles[0].Edits, ConfigEdit{Key: "l", Type: "auto", WhenCurrentMatches: new(costly(6))})
	if got := pointers(ValidateUpdate(d, over)); got != "/started/regexes/0 /config_files/0/edits/1/when_current_matches " {
		t.Errorf("new patterns in an egg beyond the bound: %q", got)
	}
	d = egg("^a$", costly(1), costly(2), costly(3), costly(7))
	if got := pointers(ValidateUpdate(d, over)); got != "" {
		t.Errorf("an egg with room again: %q", got)
	}
}

// What a check of a value costs at most, counted and not measured: a search
// visits each instruction of the compiled pattern at most once per character.
// The largest accepted pattern of each shape has at most MaxPatternProgram
// instructions, so the limit and the length of the value bound the work.
//
// Task: TASK-0662 AC-01
func TestWorkOfAValueIsBounded(t *testing.T) {
	for _, c := range []struct{ prefix, repeat, suffix string }{
		{"^", "x{0,1000}", "$"}, {"", "x{1000}", ""}, {"", ".{0,1000}", "y"}, {"(?:", "x*", "){1000}y"}, {"(?:", "x?", "){1000}y"},
		{"(?:", "(?:x|y)", "){1000}"}, {"(?:", "(?:|x)", "){1000}"}, {"(?:", "(x)", "){1000}"}, {"(?:", "[a-z]+?", "){1000}"},
		{"(?i)(?:", "k", "){1000}"}, {"(?:", `\b`, "){1000}"}, {"", "(?:(?:x{0,10}){0,10}){0,10}", ""}, {"", "(?:x*y+z?)", ""}, {`^(?:`, `\pL{1,64}\.`, `){0,15}$`},
	} {
		largest := 0
		for n := 1; ; n++ {
			pattern := c.prefix + strings.Repeat(c.repeat, n) + c.suffix
			if len(pattern) > MaxPatternBytes || new(Patterns).Check(pattern) != nil {
				break
			}
			tree, err := syntax.Parse(pattern, syntax.Perl)
			if err != nil {
				t.Fatal(err)
			}
			prog, err := syntax.Compile(tree.Simplify())
			if err != nil {
				t.Fatal(err)
			}
			largest = len(prog.Inst)
			// The start, the match and the unanchored prefix are not in the estimate.
			if size := programSize(tree, MaxPatternCost); largest > size+4 || size > MaxPatternProgram {
				t.Fatalf("%.30q × %d: %d instructions, estimated %d", c.repeat, n, largest, size)
			}
		}
		if largest == 0 {
			t.Errorf("%q: no pattern of this shape is accepted", c.repeat)
		}
		t.Logf("%-32q at most %6d instructions, %4d million steps for a value of %d bytes", c.repeat, largest, largest*(MaxValueBytes+1)/1e6, MaxValueBytes)
	}
}
