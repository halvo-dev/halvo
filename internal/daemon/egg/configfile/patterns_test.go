package configfile

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// The keys and costs that panel and daemon share; eggs/format has the same
// test for its copy of the rules.
// Task: TASK-0566 AC-02
func TestSharedConfigEditRules(t *testing.T) {
	data, err := os.ReadFile("../../../panel/eggs/format/testdata/config-edit-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	type repeated struct {
		Prefix, Repeat, Suffix string
		Count, Cost            int
	}
	pattern := func(r repeated) string { return r.Prefix + strings.Repeat(r.Repeat, r.Count) + r.Suffix }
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
		if !ValidKey(INI, k) {
			t.Errorf("%q is refused", k)
		}
	}
	for _, k := range rules.Keys.Invalid {
		if ValidKey(INI, k) {
			t.Errorf("%q is accepted", k)
		}
	}
	for _, c := range rules.Costs {
		var p Patterns
		if err := p.Check(pattern(c)); err != nil || p.cost != c.Cost {
			t.Errorf("%.30q × %d: cost %d (%v), want %d", pattern(c), c.Count, p.cost, err, c.Cost)
		}
	}
	for _, c := range rules.Costs {
		if TooLarge(pattern(c)) {
			t.Errorf("%.30q × %d is too large", pattern(c), c.Count)
		}
	}
	for _, c := range rules.TooLarge {
		if err := new(Patterns).Check(pattern(c)); err != nil || !TooLarge(pattern(c)) {
			t.Errorf("%.30q × %d: %v, too large %v", pattern(c), c.Count, err, TooLarge(pattern(c)))
		}
	}
	for _, c := range rules.TooCostly {
		if err := new(Patterns).Check(pattern(c)); !errors.Is(err, errPatternCost) {
			t.Errorf("%.30q × %d: %v", pattern(c), c.Count, err)
		}
	}
}
