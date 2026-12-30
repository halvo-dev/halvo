package importer

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/shared/units"
)

// ruleIssue is an issue of the rule translation; the caller adds pointers.
type ruleIssue struct {
	Severity, Code, Detail string
}

// Approximate patterns of § Rule translation.
const (
	patternNumeric   = `^-?[0-9]+(\.[0-9]+)?$`
	patternAlpha     = `^[\p{L}\p{M}]+$`
	patternAlphaNum  = `^[\p{L}\p{M}\p{N}]+$`
	patternAlphaDash = `^[\p{L}\p{M}\p{N}_-]+$`
	patternLowercase = `^[^\p{Lu}]*$`
	patternUppercase = `^[^\p{Ll}]*$`
	patternURL       = `^https?://\S+$`
	patternEmail     = `^[^@\s]+@[^@\s]+$`
	patternIPv4      = `^((25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])$`
	// maxRepeat is RE2's repetition limit for digits:n.
	maxRepeat = 1000
)

// SplitRules tokenizes a Laravel pipe string: split at "|", except inside
// the delimited pattern of regex: and not_regex:. A missing closing
// delimiter ends the list; rest is the untokenized remainder then.
func SplitRules(s string) (rules []string, rest string) {
	i := 0
	for i <= len(s) {
		if i == len(s) {
			if len(s) > 0 && s[len(s)-1] == '|' {
				rules = append(rules, "")
			}
			break
		}
		var name string
		for _, p := range []string{"regex:", "not_regex:"} {
			if strings.HasPrefix(s[i:], p) {
				name = p
			}
		}
		if name == "" {
			end := strings.IndexByte(s[i:], '|')
			if end < 0 {
				rules = append(rules, s[i:])
				break
			}
			rules = append(rules, s[i:i+end])
			i += end + 1
			if i == len(s) {
				rules = append(rules, "")
				break
			}
			continue
		}
		start := i + len(name)
		_, after, err := splitDelimited(s[start:])
		if err != nil {
			return rules, s[i:]
		}
		j := len(s) - len(after) // index after the closing delimiter
		for j < len(s) && s[j] != '|' {
			j++ // flags
		}
		rules = append(rules, s[i:j])
		if j >= len(s) {
			break
		}
		i = j + 1
		if i == len(s) {
			rules = append(rules, "")
			break
		}
	}
	return rules, ""
}

// rulesOf reads the rules member of a source variable: a pipe string or an
// array of strings (each element is one rule, never split). It enforces
// the parsing limits (≤ 64 rules of ≤ 2 KiB each).
func rulesOf(n *Node) ([]string, []ruleIssue, error) {
	var list []string
	var issues []ruleIssue
	switch {
	case n == nil || n.Kind == Null:
		return nil, nil, nil
	case n.Kind == String:
		var rest string
		list, rest = SplitRules(n.Text)
		if rest != "" {
			issues = append(issues, ruleIssue{SeverityWarning, CodeRuleUntranslatable,
				"A regex rule has no closing delimiter; the rest of the rules was dropped: " + quote(rest)})
		}
	case n.Kind == Array || (n.Kind == Object && len(n.Keys) == 0):
		for _, e := range n.Items {
			s, ok := e.Str()
			if !ok {
				issues = append(issues, ruleIssue{SeverityWarning, CodeRuleUntranslatable, "A rule that is not a string was dropped."})
				continue
			}
			list = append(list, s)
		}
	default:
		issues = append(issues, ruleIssue{SeverityWarning, CodeRuleUntranslatable, "The rules are neither a string nor an array and were dropped."})
		return nil, issues, nil
	}
	if len(list) > MaxRules {
		return nil, nil, invalid("A variable has more than 64 rules.")
	}
	for _, r := range list {
		if len(r) > MaxRuleBytes {
			return nil, nil, invalid("A rule is longer than " + units.Bound(MaxRuleBytes) + ".")
		}
		if name, args, _ := strings.Cut(r, ":"); name == "in" && strings.Count(args, ",")+1 > MaxInValues {
			return nil, nil, invalid("An in: rule has more than " + strconv.Itoa(MaxInValues) + " values.")
		}
	}
	return list, issues, nil
}

// TranslateRules translates Laravel rules into Halvo rules (§ Rule
// translation). def is the source default (it picks the boolean literals).
func TranslateRules(list []string, def string) (format.Rules, []ruleIssue) {
	r, issues, _ := translateRules(list, def, &format.Patterns{}, func() error { return nil })
	return r, issues
}

// translateRules is TranslateRules within the limits of one egg (S-07):
// budget bounds the cost of its patterns, and check runs before each one.
func translateRules(list []string, def string, budget *format.Patterns, check func() error) (format.Rules, []ruleIssue, error) {
	var issues []ruleIssue
	add := func(sev, code, detail string) { issues = append(issues, ruleIssue{sev, code, detail}) }
	r := format.Rules{Patterns: []string{}, Values: []string{}}
	var (
		typeRules   []string // type rules in source order
		inValues    []string
		hasIn       bool
		minB, maxB  *int64
		patterns    []string
		approximate []string
		boundsFrom  []string
		conflict    bool
	)
	setMin := func(v int64) { minB = &v }
	setMax := func(v int64) { maxB = &v }
	bound := func(rule, s string) (int64, bool) {
		i, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			if _, ferr := strconv.ParseFloat(strings.TrimSpace(s), 64); ferr == nil {
				add(SeverityWarning, CodeRuleUntranslatable, "A fractional bound was dropped: "+quote(rule))
				return 0, false
			}
			if strings.TrimSpace(s) != "" && strings.Trim(strings.TrimSpace(s), "-0123456789") == "" {
				add(SeverityError, CodeRuleConflict, "A bound is outside ±(2^53 − 1): "+quote(rule))
				conflict = true
				return 0, false
			}
			add(SeverityWarning, CodeRuleUntranslatable, "An invalid bound was dropped: "+quote(rule))
			return 0, false
		}
		if i > format.MaxSafeInteger || i < -format.MaxSafeInteger {
			add(SeverityError, CodeRuleConflict, "A bound is outside ±(2^53 − 1): "+quote(rule))
			conflict = true
			return 0, false
		}
		return i, true
	}
	for _, raw := range list {
		rule := strings.TrimSpace(raw)
		name, args, hasArgs := strings.Cut(rule, ":")
		switch name {
		case "":
			continue
		case "required":
			r.Required = true
		case "nullable":
		case "string", "integer", "numeric", "boolean":
			typeRules = append(typeRules, name)
		case "in":
			typeRules = append(typeRules, "in")
			hasIn = true
			if !hasArgs || args == "" {
				add(SeverityError, CodeRuleConflict, "An in: rule has no values.")
				conflict = true
				continue
			}
			inValues = append(inValues, strings.Split(args, ",")...)
		case "min", "max", "size":
			i, ok := bound(rule, args)
			if !ok {
				continue
			}
			boundsFrom = append(boundsFrom, rule)
			switch name {
			case "min":
				setMin(i)
			case "max":
				setMax(i)
			case "size":
				setMin(i)
				setMax(i)
			}
		case "between":
			a, b, ok := strings.Cut(args, ",")
			if !ok {
				add(SeverityWarning, CodeRuleUntranslatable, "An invalid between rule was dropped: "+quote(rule))
				continue
			}
			lo, ok1 := bound(rule, a)
			hi, ok2 := bound(rule, b)
			if ok1 && ok2 {
				boundsFrom = append(boundsFrom, rule)
				setMin(lo)
				setMax(hi)
			}
		case "regex":
			if err := check(); err != nil {
				return r, nil, err
			}
			p, err := translateRegex(args, budget)
			if err != nil {
				add(SeverityWarning, CodeRuleUntranslatable, fmt.Sprintf("A regex rule was dropped (%s): %s", err.(*RegexError).Reason, quote(rule))) //nolint:errorlint,forcetypeassert // translateRegex returns *RegexError
				continue
			}
			patterns = append(patterns, p)
		case "alpha":
			patterns = append(patterns, patternAlpha)
		case "alpha_num":
			patterns = append(patterns, patternAlphaNum)
		case "alpha_dash":
			patterns = append(patterns, patternAlphaDash)
		case "digits":
			n, err := strconv.Atoi(strings.TrimSpace(args))
			if err != nil || n < 1 || n > maxRepeat {
				add(SeverityWarning, CodeRuleUntranslatable, "An invalid digits rule was dropped: "+quote(rule))
				continue
			}
			patterns = append(patterns, fmt.Sprintf("^[0-9]{%d}$", n))
		case "digits_between":
			a, b, _ := strings.Cut(args, ",")
			lo, err1 := strconv.Atoi(strings.TrimSpace(a))
			hi, err2 := strconv.Atoi(strings.TrimSpace(b))
			if err1 != nil || err2 != nil || lo < 0 || hi < lo || hi > maxRepeat {
				add(SeverityWarning, CodeRuleUntranslatable, "An invalid digits_between rule was dropped: "+quote(rule))
				continue
			}
			patterns = append(patterns, fmt.Sprintf("^[0-9]{%d,%d}$", lo, hi))
		case "lowercase":
			patterns = append(patterns, patternLowercase)
		case "uppercase":
			patterns = append(patterns, patternUppercase)
		case "url":
			patterns = append(patterns, patternURL)
			approximate = append(approximate, name)
		case "email":
			patterns = append(patterns, patternEmail)
			approximate = append(approximate, name)
		case "ip", "ipv4":
			patterns = append(patterns, patternIPv4)
			approximate = append(approximate, name)
		case "sometimes", "present", "bail":
			add(SeverityInfo, CodeFieldIgnored, "The rule "+quote(name)+" has no meaning in Halvo and was dropped.")
		default:
			add(SeverityWarning, CodeRuleUntranslatable, "The rule was dropped: "+quote(rule))
		}
	}
	// Type precedence: in → enum; boolean; integer; numeric; string.
	chosen := "string"
	for _, cand := range []string{"in", "boolean", "integer", "numeric", "string"} {
		if containsStr(typeRules, cand) {
			chosen = cand
			break
		}
	}
	for _, t := range typeRules {
		if t != chosen {
			add(SeverityWarning, CodeRuleConflict, fmt.Sprintf("The type rule %q loses against %q.", t, chosen))
		}
	}
	switch chosen {
	case "in":
		r.Type = "enum"
		seen := map[string]bool{}
		for _, v := range inValues {
			if !seen[v] {
				r.Values = append(r.Values, v)
			}
			seen[v] = true
		}
		if hasIn && len(r.Values) == 0 && !conflict {
			add(SeverityError, CodeRuleConflict, "An in: rule has no values.")
		}
	case "boolean":
		r.Type = "boolean"
		t, f := "1", "0"
		if def == "true" || def == "false" {
			t, f = "true", "false"
		}
		r.TrueValue, r.FalseValue = &t, &f
	case "integer":
		r.Type = "integer"
	case "numeric":
		r.Type = "string"
		patterns = append([]string{patternNumeric}, patterns...)
		approximate = append(approximate, "numeric")
	default:
		r.Type = "string"
	}
	for _, a := range approximate {
		add(SeverityWarning, CodeRuleUntranslatable, "The rule "+quote(a)+" is translated to an approximate pattern.")
	}
	// Bounds by type.
	if minB != nil || maxB != nil {
		switch {
		case r.Type == "integer":
			r.Minimum, r.Maximum = minB, maxB
		case r.Type == "string" && chosen != "numeric":
			for _, b := range []**int64{&minB, &maxB} {
				if *b != nil && (**b < 0) {
					add(SeverityWarning, CodeRuleUntranslatable, "A negative length bound was dropped.")
					*b = nil
				}
				if *b != nil && **b > format.MaxLengthBound {
					*b = nil // values are at most 4 KiB anyway (D19)
				}
			}
			r.MinLength, r.MaxLength = minB, maxB
		default:
			for _, b := range boundsFrom {
				add(SeverityWarning, CodeRuleUntranslatable, fmt.Sprintf("The bound %s does not apply to type %s and was dropped.", quote(b), typeName(chosen)))
			}
			minB, maxB = nil, nil
		}
		if minB != nil && maxB != nil && *minB > *maxB {
			add(SeverityError, CodeRuleConflict, "The minimum is greater than the maximum.")
		}
	}
	// Patterns apply only to strings.
	if r.Type != "string" {
		for range patterns {
			add(SeverityWarning, CodeRuleUntranslatable, fmt.Sprintf("A pattern does not apply to type %s and was dropped.", typeName(chosen)))
		}
		patterns = nil
	}
	if len(patterns) > format.MaxPatterns {
		for range patterns[format.MaxPatterns:] {
			add(SeverityWarning, CodeRuleUntranslatable, "More than 4 patterns; the extra pattern was dropped.")
		}
		patterns = patterns[:format.MaxPatterns]
	}
	if patterns != nil {
		r.Patterns = patterns
	}
	return r, issues, nil
}

func typeName(chosen string) string {
	if chosen == "in" {
		return "enum"
	}
	return chosen
}

func containsStr(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}
