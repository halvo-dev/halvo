package configfile

import (
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
)

// Regex edits (when_current_matches): the edit applies when the RE2 pattern
// matches the text of the current value, and every match is replaced by
// Edit.Replacement. Its references are decided on the template of the egg,
// before any value is substituted, and neither the substituted values nor the
// groups of the file are scanned again (S-05).

// ReplacementPart is literal text or, with a Group, a reference to a group of
// the pattern by number or name.
type ReplacementPart struct {
	Text  string
	Group string
}

var groupReference = regexp.MustCompile(`\$(?:\$|([\p{L}\p{Nd}_]+)|\{([\p{L}\p{Nd}_]+)\})`)

// RenderReplacement splits the template of a replacement into its references
// and the text between them, and renders only the text. The references are
// $1, ${1}, $name and ${name} with the longest name ($1x is the group 1x); $$
// is a dollar sign, and so is a $ without a name, whatever a placeholder
// after it renders to.
func RenderReplacement(template string, render func(string) (string, error)) ([]ReplacementPart, error) {
	parts := []ReplacementPart{}
	text := func(s string) error {
		s, err := render(s)
		if err == nil && s != "" {
			parts = append(parts, ReplacementPart{Text: s})
		}
		return err
	}
	at := 0
	for _, m := range groupReference.FindAllStringSubmatchIndex(template, -1) {
		if err := text(template[at:m[0]]); err != nil {
			return nil, err
		}
		at = m[1]
		switch {
		case m[2] >= 0:
			parts = append(parts, ReplacementPart{Group: template[m[2]:m[3]]})
		case m[4] >= 0:
			parts = append(parts, ReplacementPart{Group: template[m[4]:m[5]]})
		default:
			parts = append(parts, ReplacementPart{Text: "$"})
		}
	}
	if err := text(template[at:]); err != nil {
		return nil, err
	}
	return parts, nil
}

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

// regexSize returns programSize of a pattern within its bounds. It is taken
// from the syntax tree: compiling first would already expand nested
// repetitions.
func regexSize(pattern string) (int, error) {
	if len(pattern) > MaxRegexPattern {
		return 0, fail("regular expression too long")
	}
	tree, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return 0, fail("invalid regular expression")
	}
	size := programSize(tree, maxRegexProgram)
	if size > maxRegexProgram {
		return 0, fail("regular expression too complex")
	}
	return size, nil
}

// compileRegexEdit returns nil for an edit without a pattern.
func compileRegexEdit(e Edit) (*regexEdit, error) {
	if e.Matches == nil {
		return nil, nil
	}
	size, err := regexSize(*e.Matches)
	if err != nil {
		return nil, err
	}
	re, err := regexp.Compile(*e.Matches)
	if err != nil {
		return nil, fail("invalid regular expression")
	}
	// Every live thread of the matcher carries its own copy of the groups.
	cost := size * (1 + re.NumSubexp()/16)
	return &regexEdit{re: re, replacement: resolveGroups(re, e.Replacement), cost: cost}, nil
}

// resolveGroups finds the groups of re that the references name. As in
// regexp.Expand an unknown group is empty.
func resolveGroups(re *regexp.Regexp, replacement []ReplacementPart) []replacementPart {
	var parts []replacementPart
	for _, p := range replacement {
		if p.Group == "" {
			parts = append(parts, replacementPart{text: p.Text, group: -1})
			continue
		}
		group, err := strconv.Atoi(p.Group)
		if err != nil || strconv.Itoa(group) != p.Group {
			group = re.SubexpIndex(p.Group)
		}
		if group >= 0 && group <= re.NumSubexp() {
			parts = append(parts, replacementPart{group: group})
		}
	}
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
	// No further search is needed after a match that ends the value.
	if len(matches) == searches && matches[searches-1][1] < len(current) {
		return "", false, fail("regular expression needs too much work for the value")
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
