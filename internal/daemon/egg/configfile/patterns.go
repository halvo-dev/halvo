package configfile

import (
	"errors"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

// MaxPatternCost bounds the started detection and the conditions of one spec
// together (S-07). The rule is the one of the panel (eggs/format.Patterns),
// which counts the rules of the variables as well, so that every egg it takes
// passes here. A unit is about 50 ns; the bound counts work instead of time, so
// that no spec is refused because a machine is slow.
const MaxPatternCost = 1 << 20

// MaxPatternProgram is the panel's limit of one pattern (eggs/format), in the
// unit of programSize. A search takes at most this size times the length of the
// text.
const MaxPatternProgram = 1 << 15

// TooLarge reports whether a pattern that passed Patterns.Check is beyond
// MaxPatternProgram. Check does not refuse it: a server that has such a pattern
// already must go on (runtime.Policy.ValidateNew).
func TooLarge(s string) bool {
	tree, err := syntax.Parse(s, syntax.Perl)
	return err != nil || programSize(tree, MaxPatternProgram) > MaxPatternProgram
}

var (
	errPattern     = errors.New("invalid pattern")
	errPatternCost = errors.New("the patterns of the spec are too costly together")
)

// Patterns checks the patterns of one spec, each distinct one once, and only
// parses them. The zero value is ready to use.
type Patterns struct {
	cost int
	seen map[string]pattern
}

type pattern struct {
	size int // programSize
	err  error
}

// Check returns an error unless s is an RE2 pattern within the bound.
func (p *Patterns) Check(s string) error { return p.check(s).err }

// CheckEdit is Check for a condition (when_current_matches): 1 to
// MaxRegexPattern bytes of UTF-8 without NUL, and not too complex by itself.
func (p *Patterns) CheckEdit(s string) error {
	if s == "" || len(s) > MaxRegexPattern || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return errPattern
	}
	switch c := p.check(s); {
	case c.err != nil:
		return c.err
	case c.size > maxRegexProgram:
		return errPattern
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
		c.err = errPatternCost
		return c
	}
	p.cost += text
	tree, err := syntax.Parse(s, syntax.Perl)
	if err != nil {
		c.err = errPattern
		return c
	}
	if c.size = programSize(tree, MaxPatternCost); c.size > MaxPatternCost-p.cost {
		c.err = errPatternCost
		return c
	}
	p.cost += c.size
	return c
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
