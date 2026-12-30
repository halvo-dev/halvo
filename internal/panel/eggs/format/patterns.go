package format

import (
	"errors"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

// MaxPatternCost bounds all patterns of one egg together (S-07): the rules of
// its variables, its started detection and the conditions of its config edits.
// A unit is about 50 ns on a current machine, so the most costly egg takes
// about 50 ms. The bound counts work instead of time: an egg is valid on every
// machine or on none. The daemon has the same rule (configfile.Patterns) and
// sees a part of the same patterns, so it takes every egg that is valid here.
const MaxPatternCost = 1 << 20

// MaxPatternProgram bounds the compiled size of one pattern, in the unit of
// programSize (S-07). A repeat of 1000, the most that RE2 takes, is about 5000,
// so it leaves room for six of them. A search takes at most this size times the
// length of the text: this is what the bounds of a check of values count
// (Values). The daemon has the same limit for a spec that it does not hold yet.
const MaxPatternProgram = 1 << 15

// maxConditionProgram is the daemon's bound of a compiled condition of a config
// edit (S-07), far below the one of any other pattern.
const maxConditionProgram = 4096

var (
	// ErrPattern is a pattern that RE2 does not take, or a condition that is
	// too complex by itself.
	ErrPattern = errors.New("format: invalid pattern")
	// ErrPatternCost is a pattern beyond MaxPatternProgram or MaxPatternCost.
	ErrPatternCost = errors.New("format: the pattern is too costly, alone or with the others of the egg")
)

// Patterns checks the patterns of one egg, each distinct one once. The zero
// value is ready to use.
type Patterns struct {
	cost, matched int
	seen          map[string]pattern
}

type pattern struct {
	size int // programSize
	err  error
	re   *regexp.Regexp // set by the first match
}

// Check returns ErrPattern or ErrPatternCost for a pattern that the egg cannot
// have. It only parses the pattern: one that parses compiles.
func (p *Patterns) Check(s string) error {
	return p.check(s).err
}

// keep counts a pattern that the egg already has and takes it whatever it
// costs (ValidateUpdate). What it leaves of MaxPatternCost, if anything, is
// there for new patterns: call it before the first Check. Beyond the bound it
// does not parse the pattern anymore, the count can only refuse others.
func (p *Patterns) keep(s string) {
	if _, ok := p.seen[s]; ok {
		return
	}
	if p.seen == nil {
		p.seen = map[string]pattern{}
	}
	c := pattern{size: MaxPatternCost + 1} // too large for a new condition
	if p.cost += textCost(s); p.cost <= MaxPatternCost {
		if tree, err := syntax.Parse(s, syntax.Perl); err == nil {
			c.size = programSize(tree, MaxPatternCost)
			p.cost += c.size
		}
	}
	p.seen[s] = c
}

// CheckEdit is Check for a condition of a config edit (when_current_matches):
// 1 to 1024 bytes without NUL, and bounded in its compiled size.
func (p *Patterns) CheckEdit(s string) error {
	if s == "" || len(s) > MaxPatternBytes || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return ErrPattern
	}
	switch c := p.check(s); {
	case c.err != nil:
		return c.err
	case c.size > maxConditionProgram:
		return ErrPattern
	}
	return nil
}

func (p *Patterns) check(s string) pattern {
	c, ok := p.seen[s]
	if ok {
		return c
	}
	if p.seen == nil {
		p.seen = map[string]pattern{}
	}
	defer func() { p.seen[s] = c }()
	text := textCost(s)
	if text > MaxPatternCost-p.cost {
		c.err = ErrPatternCost
		return c
	}
	p.cost += text
	tree, err := syntax.Parse(s, syntax.Perl)
	if err != nil {
		c.err = ErrPattern
		return c
	}
	if c.size = programSize(tree, MaxPatternCost); c.size > min(MaxPatternProgram, MaxPatternCost-p.cost) {
		c.err = ErrPatternCost
		return c
	}
	p.cost += c.size
	return c
}

// CheckValue is Values.Check for the defaults of the egg. A pattern for which
// there is no room left in MaxPatternCost is not searched, and the value counts
// as good. Nothing depends on it but a warning.
func (p *Patterns) CheckValue(r Rules, value string) error {
	return checkValue(r, value, func(patterns []string) error {
		for _, s := range patterns {
			c := p.check(s)
			if c.err != nil {
				return ErrValueRule
			}
			work := c.size * (len(value) + 1) / parseWork
			if work > MaxPatternCost-p.matched {
				continue
			}
			p.matched += work
			if c.re == nil {
				re, err := regexp.Compile(s)
				if err != nil {
					return ErrValueRule
				}
				c.re = re
				p.seen[s] = c
			}
			if !c.re.MatchString(value) {
				return ErrValueRule
			}
		}
		return nil
	})
}

// maxFold is the last character with another case: the parser goes through a
// range of a class up to there one by one if the pattern ignores case.
const maxFold = 0x1e943

var foldFlag = regexp.MustCompile(`\(\?[imsU-]*i`)

// textCost estimates from above, without parsing it, what the parser needs for
// a pattern. A Unicode class and a range that ignores case cost far more than
// their text, and the compiled size does not show them.
func textCost(s string) int {
	cost := 2*len(s) + 1000*(strings.Count(s, `\p`)+strings.Count(s, `\P`))
	if !foldFlag.MatchString(s) {
		return cost
	}
	cost += 10 * len(s)
	for i := range len(s) - 1 {
		if s[i] != '-' {
			continue
		}
		end, _ := utf8.DecodeRuneInString(s[i+1:])
		if strings.HasPrefix(s[i+1:], `\x`) {
			end = maxFold
		}
		cost += int(min(end, maxFold)) / 2
	}
	return cost
}

// programSize estimates the instructions of the compiled pattern from above;
// it stops counting beyond limit.
func programSize(re *syntax.Regexp, limit int) int {
	size := 2 + len(re.Rune)
	if re.Op == syntax.OpCharClass {
		size = 2 // one instruction, however many ranges
	}
	for _, sub := range re.Sub {
		if size += programSize(sub, limit); size > limit {
			return limit + 1
		}
	}
	if re.Op == syntax.OpRepeat {
		size *= max(re.Min, re.Max, 1)
	}
	return min(size, limit+1)
}
