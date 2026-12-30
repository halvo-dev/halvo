package format

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

// costlyPattern has a size of about 30,000, just below MaxPatternProgram.
var costlyPattern = "^" + strings.Repeat("x{0,1000}", 6)

func rulesOf(patterns ...string) Rules { return Rules{Type: "string", Patterns: patterns} }

// The bound of a value is the size of its patterns times its length; whether
// the value matches makes no difference.
//
// Task: TASK-0702 AC-01
func TestValueWorkIsBounded(t *testing.T) {
	for _, c := range []struct {
		name  string
		rules Rules
		value string
		want  error
	}{
		{"a short value", rulesOf(costlyPattern), strings.Repeat("x", 400), nil},
		{"a long value", rulesOf(costlyPattern), strings.Repeat("x", MaxValueBytes), ErrValueCost},
		{"four patterns together", rulesOf(costlyPattern, costlyPattern+"a?", costlyPattern+"b?", costlyPattern+"c?"), strings.Repeat("x", 400), ErrValueCost},
		{"a value that fails the first pattern", rulesOf("^y", costlyPattern), strings.Repeat("x", MaxValueBytes), ErrValueCost},
		{"another rule fails first", Rules{Type: "string", MaxLength: new(int64(10)), Patterns: []string{costlyPattern}}, strings.Repeat("x", MaxValueBytes), ErrValueRule},
		{"a pattern that does not compile", rulesOf("("), "x", ErrValueRule},
	} {
		if err := CheckValue(c.rules, c.value); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

// All values of a request share one bound. Each pattern is compiled once, and
// a value that was searched before costs nothing.
//
// Task: TASK-0702 AC-01, AC-02
func TestValuesShareTheBound(t *testing.T) {
	v, rules := NewValues(), rulesOf(costlyPattern)
	value := func(i int) string { return strings.Repeat("x", 400) + strconv.Itoa(i) }
	n := 0
	for ; n < 64; n++ {
		if err := v.Check(rules, value(n)); errors.Is(err, ErrValueCost) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if n < 3 || n > 6 {
		t.Errorf("%d values of about a quarter of the bound fit", n)
	}
	if err := v.Check(rules, value(0)); err != nil {
		t.Errorf("the first value again: %v", err)
	}
	if err := v.Check(rulesOf("^x+[0-9]+$"), value(n)); err != nil {
		t.Errorf("a cheap pattern still fits: %v", err)
	}
	if v.Compiled() != 2 {
		t.Errorf("%d patterns compiled, want 2", v.Compiled())
	}
	if v.left < 0 {
		t.Errorf("the bound was exceeded by %d", -v.left)
	}
}

// Task: TASK-0702 AC-02
func TestRulesEqual(t *testing.T) {
	a := Rules{Type: "string", MaxLength: new(int64(5)), Patterns: []string{"a"}}
	b := Rules{Type: "string", MaxLength: new(int64(5)), Patterns: []string{"a"}, Values: []string{}}
	if !a.Equal(b) {
		t.Error("a missing list is not an empty one")
	}
	b.Patterns = []string{"b"}
	if a.Equal(b) || a.Equal(Rules{Type: "string", Patterns: []string{"a"}}) {
		t.Error("different rules are equal")
	}
}
