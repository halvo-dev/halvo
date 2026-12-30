package format

import (
	"errors"
	"reflect"
	"regexp"
	"regexp/syntax"
)

// The work of checking values against patterns (S-07) is the size of the
// pattern (programSize) times the length of the value, which a search never
// exceeds. A unit takes 2 to 4 ns on a current machine. It is counted before
// anything is searched and never timed: a slow machine refuses no value.
const (
	// MaxValueWork bounds the check of one value, about 50 ms. The most costly
	// variable of the egg corpus needs a ninth of it at its full length.
	MaxValueWork = 1 << 24
	// MaxRequestWork bounds all values of one request, about 200 ms.
	MaxRequestWork = 1 << 26
	// MaxStoredWork bounds the values that the servers of an egg have when its
	// definition changes, about 1 s.
	MaxStoredWork = 1 << 28
)

// parseWork is the work of a unit of MaxPatternCost, about 50 ns.
const parseWork = 16

// ErrValueCost is a value that was not checked, because that would exceed the
// bound. It says nothing about the value.
var ErrValueCost = errors.New("format: the check of the value is too costly")

// Values checks the values of one request, or those of all servers of an egg,
// within one bound. It compiles each pattern once and searches each distinct
// value once. It is not safe for concurrent use.
type Values struct {
	perValue, left int
	patterns       map[string]*valuePattern
	compiled       int
}

type valuePattern struct {
	size    int // programSize; 0 is a pattern that does not parse
	re      *regexp.Regexp
	matched map[string]bool // by value
}

// NewValues returns the check for the values of one request.
func NewValues() *Values { return &Values{perValue: MaxValueWork, left: MaxRequestWork} }

// NewStoredValues returns the check for the values that the servers of an egg
// already have. Only their sum is bounded: a value may be older than
// MaxValueWork.
func NewStoredValues() *Values { return &Values{perValue: MaxStoredWork, left: MaxStoredWork} }

// Compiled is the number of patterns compiled so far.
func (v *Values) Compiled() int { return v.compiled }

// Check checks a value per § Variable semantics. Patterns are RE2 and matched
// unanchored (they compiled at validation). ErrValueCost does not depend on
// whether the value matches.
func (v *Values) Check(r Rules, value string) error {
	return checkValue(r, value, func(patterns []string) error { return v.match(patterns, value) })
}

func (v *Values) match(patterns []string, value string) error {
	all, fresh := 0, 0
	for _, s := range patterns {
		p, err := v.pattern(s)
		if err != nil {
			return err
		}
		work := p.size * (len(value) + 1)
		all += work
		if _, ok := p.matched[value]; !ok {
			fresh += work
		}
	}
	if all > v.perValue || fresh > v.left {
		return ErrValueCost
	}
	v.left -= fresh
	var err error
	for _, s := range patterns {
		p := v.patterns[s]
		ok, seen := p.matched[value]
		if !seen {
			if p.re == nil {
				re, cerr := regexp.Compile(s)
				if cerr != nil {
					return ErrValueRule
				}
				p.re = re
				v.compiled++
			}
			ok = p.re.MatchString(value)
			p.matched[value] = ok
		}
		if !ok {
			err = ErrValueRule
		}
	}
	return err
}

// pattern parses a pattern on its first use. Parsing and compiling count too:
// an egg may be older than MaxPatternCost.
func (v *Values) pattern(s string) (*valuePattern, error) {
	p, ok := v.patterns[s]
	if !ok {
		text := parseWork * textCost(s)
		if text > v.left {
			return nil, ErrValueCost
		}
		v.left -= text
		p = &valuePattern{matched: map[string]bool{}}
		if tree, err := syntax.Parse(s, syntax.Perl); err == nil {
			p.size = programSize(tree, MaxStoredWork)
			// A size beyond what is left can match no value either.
			v.left -= min(v.left, parseWork*p.size)
		}
		if v.patterns == nil {
			v.patterns = map[string]*valuePattern{}
		}
		v.patterns[s] = p
	}
	if p.size == 0 {
		return nil, ErrValueRule
	}
	return p, nil
}

// CheckValue is Values.Check for a single value.
func CheckValue(r Rules, value string) error { return NewValues().Check(r, value) }

// Equal reports whether both rules take the same values.
func (r Rules) Equal(other Rules) bool {
	for _, x := range []*Rules{&r, &other} {
		x.Patterns, x.Values = nonNil(x.Patterns), nonNil(x.Values)
	}
	return reflect.DeepEqual(r, other)
}
