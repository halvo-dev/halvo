package configfile

import (
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
)

// Regex edits of the json and yaml parsers: a condition "regex:<pattern>"
// matches when the RE2 pattern matches the text of the current scalar, and
// the edit value is then the replacement of every match, where $1, ${1},
// $name and ${name} stand for a group and $$ for a dollar sign. The groups
// come from the file and are written as they are, never expanded again
// (S-05). The other parsers compare such a condition literally.
const regexPrefix = "regex:"

// IsRegexCondition reports whether an edit of parser with this condition is a
// regex edit, whose value is a replacement.
func IsRegexCondition(parser Parser, condition *string) bool {
	return (parser == JSON || parser == YAML) && condition != nil && strings.HasPrefix(*condition, regexPrefix)
}

// EscapeReplacement returns s as literal text of a replacement. Values that
// are substituted into one must be escaped, or a dollar sign in them would be
// read as a group reference (S-05).
func EscapeReplacement(s string) string { return strings.ReplaceAll(s, "$", "$$") }

// Limits of one regex edit (S-07). RE2 has no exponential patterns, but Go
// cannot interrupt a running match, so the size of the compiled program and
// the work of one replacement are bounded before they start. The edit's
// deadline is checked between replacements.
const (
	MaxRegexPattern = 1 << 10
	// MaxRegexValue bounds the scalar a pattern runs on and the result.
	MaxRegexValue = 64 << 10

	maxRegexProgram = 4096
	maxRegexWork    = 1 << 25
)

// regexEdit is a compiled condition with its parsed replacement.
type regexEdit struct {
	re          *regexp.Regexp
	replacement []replacementPart
	// cost is the work of one match per input byte.
	cost int
}

// replacementPart is a literal text or, with group ≥ 0, a group.
type replacementPart struct {
	text  string
	group int
}

// compileRegexEdit returns nil for an edit without a regex condition.
func compileRegexEdit(e Edit) (*regexEdit, error) {
	if e.When == nil {
		return nil, nil
	}
	pattern, ok := strings.CutPrefix(*e.When, regexPrefix)
	if !ok {
		return nil, nil
	}
	if len(pattern) > MaxRegexPattern {
		return nil, fail("regular expression too long")
	}
	// The size is taken from the syntax tree: compiling first would already
	// expand nested repetitions.
	tree, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, fail("invalid regular expression")
	}
	size := programSize(tree)
	if size > maxRegexProgram {
		return nil, fail("regular expression too complex")
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fail("invalid regular expression")
	}
	// Every live thread of the matcher carries its own copy of the groups.
	cost := size * (1 + re.NumSubexp()/16)
	return &regexEdit{re: re, replacement: parseReplacement(re, e.Value), cost: cost}, nil
}

// programSize estimates the instructions of the compiled pattern from above;
// it stops counting beyond maxRegexProgram.
func programSize(re *syntax.Regexp) int {
	size := 2 + len(re.Rune)
	if re.Op == syntax.OpCharClass {
		size = 2 // one instruction, however many ranges
	}
	for _, sub := range re.Sub {
		if size += programSize(sub); size > maxRegexProgram {
			return maxRegexProgram + 1
		}
	}
	if re.Op == syntax.OpRepeat {
		size *= max(re.Min, re.Max, 1)
	}
	return min(size, maxRegexProgram+1)
}

var groupReference = regexp.MustCompile(`\$(?:\$|([\p{L}\p{Nd}_]+)|\{([\p{L}\p{Nd}_]+)\})`)

// parseReplacement splits a replacement once, with the rules of
// regexp.Expand: the longest name counts ($1x is the group 1x), an unknown
// group is empty and a dollar sign without a name is text.
func parseReplacement(re *regexp.Regexp, value string) []replacementPart {
	var parts []replacementPart
	text := func(s string) {
		if s != "" {
			parts = append(parts, replacementPart{text: s, group: -1})
		}
	}
	at := 0
	for _, m := range groupReference.FindAllStringSubmatchIndex(value, -1) {
		text(value[at:m[0]])
		at = m[1]
		name := ""
		switch {
		case m[2] >= 0:
			name = value[m[2]:m[3]]
		case m[4] >= 0:
			name = value[m[4]:m[5]]
		default:
			text("$")
			continue
		}
		group, err := strconv.Atoi(name)
		if err != nil || strconv.Itoa(group) != name {
			group = re.SubexpIndex(name)
		}
		if group >= 0 && group <= re.NumSubexp() {
			parts = append(parts, replacementPart{group: group})
		}
	}
	text(value[at:])
	return parts
}

// replace returns current with every match replaced, or false if the pattern
// does not match.
func (r *regexEdit) replace(current string) (string, bool, error) {
	if len(current) > MaxRegexValue {
		return "", false, fail("value too long for a regular expression")
	}
	// A search costs at most the whole value and there is one per match.
	searches := maxRegexWork / (r.cost * (len(current) + 1))
	if searches == 0 {
		return "", false, fail("regular expression too complex for the value")
	}
	matches := r.re.FindAllStringSubmatchIndex(current, searches)
	if len(matches) == 0 {
		return "", false, nil
	}
	if len(matches) == searches {
		return "", false, fail("regular expression has too many matches")
	}
	var out strings.Builder
	write := func(s string) bool {
		if out.Len()+len(s) > MaxRegexValue {
			return false
		}
		out.WriteString(s)
		return true
	}
	at := 0
	for _, m := range matches {
		ok := write(current[at:m[0]])
		at = m[1]
		for _, p := range r.replacement {
			switch {
			case !ok:
				return "", false, fail("regular expression result too long")
			case p.group < 0:
				ok = write(p.text)
			case m[2*p.group] >= 0:
				ok = write(current[m[2*p.group]:m[2*p.group+1]])
			}
		}
		if !ok {
			return "", false, fail("regular expression result too long")
		}
	}
	if !write(current[at:]) {
		return "", false, fail("regular expression result too long")
	}
	return out.String(), true, nil
}
