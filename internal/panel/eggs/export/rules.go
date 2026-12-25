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

// rules returns the Laravel rules of a variable; def is its exported
// default, which decides the literals upstream's boolean rule stands for.
func (x *exporter) rules(r format.Rules, def, p string) []string {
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
		back, _ := importer.TranslateRules([]string{"boolean"}, def)
		if *back.TrueValue == *r.TrueValue && *back.FalseValue == *r.FalseValue {
			return append(out, "boolean")
		}
		// Other literals would fail upstream's rule: any text is allowed.
		for _, field := range []string{"/type", "/true_value", "/false_value"} {
			x.lose(CodeRuleUnrepresentable, p+field)
		}
		return append(out, "string")
	case "enum":
		rule := "in:" + strings.Join(r.Values, ",")
		if back, ok := x.reads(rule); ok && slices.Equal(back.Values, r.Values) {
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
// importer's own translation decides whether it means the same.
func (x *exporter) pattern(p string) (string, bool) {
	if name, ok := namedPatterns[p]; ok {
		return name, true
	}
	flags := ""
	if strings.Contains(p, `\p`) || strings.Contains(p, `\P`) || strings.ContainsFunc(p, func(r rune) bool { return r > 0x7e }) {
		flags = "u" // PCRE matches bytes without it
	}
	for _, d := range []string{"/", "~", "#", "%", "@", "!", ";", "`"} {
		rule := "regex:" + d + p + d + flags
		if back, ok := x.reads(rule); ok && slices.Equal(back.Patterns, []string{p}) {
			return rule, true
		}
	}
	return "", false
}
