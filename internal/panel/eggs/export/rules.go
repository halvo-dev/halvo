package export

import (
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// namedPatterns are the patterns the importer writes for Laravel's named
// rules, so an imported rule goes back under its name.
var namedPatterns = func() map[string]string {
	out := map[string]string{}
	for _, name := range []string{"alpha", "alpha_num", "alpha_dash", "lowercase", "uppercase", "url", "email", "ipv4"} {
		if r, _ := importer.TranslateRules([]string{name}, ""); len(r.Patterns) == 1 {
			out[r.Patterns[0]] = name
		}
	}
	return out
}()

// numericPattern is the pattern of the type rule numeric.
var numericPattern = func() string {
	r, _ := importer.TranslateRules([]string{"numeric"}, "")
	return r.Patterns[0]
}()

// rules returns the Laravel rules of a variable.
func (x *exporter) rules(r format.Rules, p string) []string {
	out := []string{"nullable"}
	if r.Required {
		out[0] = "required"
	}
	bound := func(name string, v *int64) {
		if v != nil {
			out = append(out, name+":"+strconv.FormatInt(*v, 10))
		}
	}
	switch r.Type {
	case "integer":
		out = append(out, "integer")
		bound("min", r.Minimum)
		bound("max", r.Maximum)
	case "boolean":
		// Of the strings, Laravel's boolean takes only "1" and "0".
		if *r.TrueValue == "1" && *r.FalseValue == "0" {
			return append(out, "boolean")
		}
		for _, field := range []string{"/type", "/true_value", "/false_value"} {
			x.lose(CodeRuleUnrepresentable, p+field)
		}
		if rule, ok := x.in([]string{*r.TrueValue, *r.FalseValue}); ok {
			x.lose(CodeRuleUnrepresentable, p+"/values") // it comes back as an enum
			return append(out, rule)
		}
		return append(out, "string")
	case "enum":
		if rule, ok := x.in(r.Values); ok {
			return append(out, rule)
		}
		// Without one value the rule would refuse values servers use.
		x.lose(CodeRuleUnrepresentable, p+"/type")
		x.lose(CodeRuleUnrepresentable, p+"/values")
		return append(out, "string")
	default:
		patterns := r.Patterns
		if len(patterns) > 0 && patterns[0] == numericPattern && r.MinLength == nil && r.MaxLength == nil {
			out = append(out, "numeric")
			patterns = patterns[1:]
		} else {
			out = append(out, "string")
		}
		bound("min", r.MinLength)
		bound("max", r.MaxLength)
		for i, pattern := range patterns {
			if rule, ok := x.pattern(pattern); ok {
				out = append(out, rule)
			} else {
				x.lose(CodeRuleUnrepresentable, at(p+"/patterns", i+len(r.Patterns)-len(patterns)))
			}
		}
	}
	return out
}

// in returns the rule in: for values both sides read alike. Laravel reads
// the list as CSV, where a quote at the start of a value encloses it.
func (x *exporter) in(values []string) (string, bool) {
	for _, v := range values {
		if strings.HasPrefix(strings.TrimSpace(v), `"`) {
			return "", false
		}
	}
	rule := "in:" + strings.Join(values, ",")
	back, ok := x.reads(rule)
	return rule, ok && slices.Equal(back.Values, values)
}

// reads reports whether the importer accepts rule and the target can hold
// it: Laravel splits a PTDL_v2 pipe string at every |, also inside a regex.
func (x *exporter) reads(rule string) (format.Rules, bool) {
	if len(rule) > importer.MaxRuleBytes || (!x.pelican() && strings.Contains(rule, "|")) {
		return format.Rules{}, false
	}
	back, _ := importer.TranslateRules([]string{rule}, "")
	return back, true
}

// pattern returns the rule of an RE2 pattern: the named rule, or a PCRE
// literal with the first delimiter the pattern leaves unambiguous. The
// importer's own translation decides whether it reads back the same.
//
// The flag u makes PCRE match characters instead of bytes, but also widens
// \w, \d, \s and \b to all of Unicode, where RE2 keeps them ASCII. A pattern
// with one of these goes without u and only if bytes give the same result.
func (x *exporter) pattern(p string) (string, bool) {
	if name, ok := namedPatterns[p]; ok {
		return name, true
	}
	flags := "u"
	asciiOnly, differs := pcreSyntax(p)
	if asciiOnly {
		flags, differs = "", differs || !bytewise(p) || needsUTF.MatchString(p)
	}
	if differs {
		return "", false
	}
	for _, d := range []string{"/", "~", "#", "%", "@", "!", ";", "`"} {
		rule := "regex:" + d + p + d + flags
		if back, ok := x.reads(rule); ok && slices.Equal(back.Patterns, []string{p}) {
			return rule, true
		}
	}
	return "", false
}

// RuleText returns the rules of a variable as one line in the notation of the
// Pterodactyl export, as the compatible API shows them (TASK-0530). A rule
// without a counterpart there is left out, as in the export.
func RuleText(r format.Rules) string {
	x := &exporter{opt: Options{Format: FormatPTDLv2}}
	return strings.Join(x.rules(r, ""), "|")
}
