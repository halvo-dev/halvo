package format

import (
	"encoding/json"
	"errors"
	"os"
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
		TooCostly []repeated                        `json:"patterns_too_costly"`
	}
	if err := json.Unmarshal(data, &rules); err != nil || len(rules.Keys.Valid) == 0 || len(rules.Keys.Invalid) == 0 || len(rules.Costs) == 0 || len(rules.TooCostly) == 0 {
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
	r := Rules{Type: "string", Patterns: []string{"^" + strings.Repeat("x{0,1000}", 111) + "$"}}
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
