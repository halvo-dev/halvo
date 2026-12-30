package importer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

func ruleSource(t *testing.T, rules any, def string) importer.Result {
	t.Helper()
	return run(t, source(t, func(m map[string]any) {
		v := variable(m, 0)
		v["rules"], v["default_value"] = rules, def
		m["startup"] = "java -jar a.jar"
	}))
}

func rulesOf(t *testing.T, res importer.Result) format.Rules {
	t.Helper()
	return def(t, res).Variables[0].Rules
}

// AC-08: § Rule translation, pipe tokenization (†).
// AC: SPEC-0002 AC-08
func TestRulePipeTokenization(t *testing.T) {
	cases := []struct {
		in   string
		want []string
		rest string
	}{
		{"required|string|max:20", []string{"required", "string", "max:20"}, ""},
		{"nullable", []string{"nullable"}, ""},
		{`required|regex:/^(a|b)$/`, []string{"required", `regex:/^(a|b)$/`}, ""},
		{`regex:/^a\/b|c$/i|max:3`, []string{`regex:/^a\/b|c$/i`, "max:3"}, ""},
		{`regex:#a|b#|string`, []string{"regex:#a|b#", "string"}, ""},
		{`regex:(a|(b))|string`, []string{"regex:(a|(b))", "string"}, ""},
		{`not_regex:/x|y/|string`, []string{"not_regex:/x|y/", "string"}, ""},
		{`string|regex:/a|b`, []string{"string"}, `regex:/a|b`},
		{"", nil, ""},
	}
	for _, c := range cases {
		got, rest := importer.SplitRules(c.in)
		if !slices.Equal(got, c.want) || rest != c.rest {
			t.Errorf("%q → %q rest %q, want %q rest %q", c.in, got, rest, c.want, c.rest)
		}
	}
	// Corpus case: the Nukkit egg uses required|regex:/…/ (see the summary);
	// negative case: a missing closing delimiter.
	res := ruleSource(t, "nullable|string|regex:/^a|b", "")
	expectIssue(t, res, "warning", "rule_untranslatable", "/variables/0/rules", "/variables/0/rules")
	// In an array, each element is one rule and is never split.
	res = ruleSource(t, []any{"nullable", "regex:/^(a|b)$/"}, "")
	if r := rulesOf(t, res); !slices.Equal(r.Patterns, []string{"^(a|b)$"}) {
		t.Errorf("array rule split: %v", r.Patterns)
	}
}

// AC-08: every row of the rule table.
// AC: SPEC-0002 AC-08
func TestRuleTranslationRows(t *testing.T) {
	cases := []struct {
		row   string
		rules any
		def   string
		check func(r format.Rules) bool
		issue string // severity:code, or ""
	}{
		{"required", "required|string", "x", func(r format.Rules) bool { return r.Required }, ""},
		{"nullable", "nullable|string", "", func(r format.Rules) bool { return !r.Required }, ""},
		{"absent", "string", "", func(r format.Rules) bool { return !r.Required && r.Type == "string" }, ""},
		{"no rules", nil, "", func(r format.Rules) bool { return r.Type == "string" && !r.Required }, ""},
		{"string", "nullable|string", "", func(r format.Rules) bool { return r.Type == "string" }, ""},
		{"integer", "required|integer", "5", func(r format.Rules) bool { return r.Type == "integer" }, ""},
		{"numeric", "required|numeric", "5.5", func(r format.Rules) bool {
			return r.Type == "string" && slices.Equal(r.Patterns, []string{`^-?[0-9]+(\.[0-9]+)?$`})
		}, "warning:rule_untranslatable"},
		{"boolean from 1/0", "required|boolean", "1", func(r format.Rules) bool {
			return r.Type == "boolean" && *r.TrueValue == "1" && *r.FalseValue == "0"
		}, ""},
		{"boolean from true/false", "required|boolean", "false", func(r format.Rules) bool {
			return *r.TrueValue == "true" && *r.FalseValue == "false"
		}, ""},
		{"boolean other default", "nullable|boolean", "", func(r format.Rules) bool { return *r.TrueValue == "1" }, ""},
		{"in", "required|in:a,b,c", "a", func(r format.Rules) bool { return r.Type == "enum" && slices.Equal(r.Values, []string{"a", "b", "c"}) }, ""},
		{"min/max integer", "required|integer|min:1|max:10", "5", func(r format.Rules) bool { return *r.Minimum == 1 && *r.Maximum == 10 && r.MinLength == nil }, ""},
		{"min/max string", "required|string|min:1|max:10", "x", func(r format.Rules) bool { return *r.MinLength == 1 && *r.MaxLength == 10 && r.Minimum == nil }, ""},
		{"between", "required|integer|between:2,4", "3", func(r format.Rules) bool { return *r.Minimum == 2 && *r.Maximum == 4 }, ""},
		{"size", "required|string|size:3", "abc", func(r format.Rules) bool { return *r.MinLength == 3 && *r.MaxLength == 3 }, ""},
		{"bounds on enum ignored", "required|in:a,b|max:3", "a", func(r format.Rules) bool { return r.MaxLength == nil && r.Maximum == nil }, "warning:rule_untranslatable"},
		{"bounds on boolean ignored", "required|boolean|max:3", "1", func(r format.Rules) bool { return r.Maximum == nil }, "warning:rule_untranslatable"},
		{"numeric bounds on numeric dropped", "required|numeric|max:255", "5", func(r format.Rules) bool { return r.MaxLength == nil }, "warning:rule_untranslatable"},
		{"regex", `required|regex:/^\w+$/`, "a", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{`^\w+$`}) }, ""},
		{"alpha", "required|alpha", "ä", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{`^[\p{L}\p{M}]+$`}) }, ""},
		{"alpha_num", "required|alpha_num", "a1", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{`^[\p{L}\p{M}\p{N}]+$`}) }, ""},
		{"alpha_dash", "required|alpha_dash", "a-1_", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{`^[\p{L}\p{M}\p{N}_-]+$`}) }, ""},
		{"digits", "required|digits:4", "1234", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{"^[0-9]{4}$"}) }, ""},
		{"digits_between", "required|digits_between:2,5", "123", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{"^[0-9]{2,5}$"}) }, ""},
		{"lowercase", "required|lowercase", "ab", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{`^[^\p{Lu}]*$`}) }, ""},
		{"uppercase", "required|uppercase", "AB", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{`^[^\p{Ll}]*$`}) }, ""},
		{"url approximate", "nullable|url", "", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{`^https?://\S+$`}) }, "warning:rule_untranslatable"},
		{"email approximate", "nullable|email", "", func(r format.Rules) bool { return slices.Equal(r.Patterns, []string{`^[^@\s]+@[^@\s]+$`}) }, "warning:rule_untranslatable"},
		{"ip approximate", "nullable|ip", "", func(r format.Rules) bool {
			return len(r.Patterns) == 1 && strings.HasPrefix(r.Patterns[0], "^((25[0-5]")
		}, "warning:rule_untranslatable"},
		{"ipv4 approximate", "nullable|ipv4", "", func(r format.Rules) bool { return len(r.Patterns) == 1 }, "warning:rule_untranslatable"},
		{"sometimes dropped", "nullable|sometimes|string", "", func(r format.Rules) bool { return r.Type == "string" }, "info:field_ignored"},
		{"present dropped", "nullable|present", "", func(r format.Rules) bool { return true }, "info:field_ignored"},
		{"bail dropped", "nullable|bail", "", func(r format.Rules) bool { return true }, "info:field_ignored"},
		{"unknown dropped", "nullable|exists:users,id", "", func(r format.Rules) bool { return true }, "warning:rule_untranslatable"},
		{"not_regex dropped", "nullable|not_regex:/x/", "", func(r format.Rules) bool { return len(r.Patterns) == 0 }, "warning:rule_untranslatable"},
		{"more than 4 patterns", "nullable|alpha|alpha_num|alpha_dash|lowercase|uppercase", "", func(r format.Rules) bool { return len(r.Patterns) == 4 }, "warning:rule_untranslatable"},
		{"min > max", "required|integer|min:5|max:1", "3", func(r format.Rules) bool { return true }, "error:rule_conflict"},
		{"empty in", "nullable|in:", "", func(r format.Rules) bool { return true }, "error:rule_conflict"},
		{"bound over 2^53", "required|integer|max:9007199254740992", "3", func(r format.Rules) bool { return r.Maximum == nil }, "error:rule_conflict"},
		{"bound under -2^53", "required|integer|min:-9007199254740992", "3", func(r format.Rules) bool { return r.Minimum == nil }, "error:rule_conflict"},
	}
	for _, c := range cases {
		res := ruleSource(t, c.rules, c.def)
		r := rulesOf(t, res)
		if !c.check(r) {
			t.Errorf("%s: %+v\n%s", c.row, r, dump(res))
		}
		if c.issue != "" {
			sev, code, _ := strings.Cut(c.issue, ":")
			if !hasIssue(res, sev, code, "/variables/0/rules", "/variables/0/rules") {
				t.Errorf("%s: missing %s\n%s", c.row, c.issue, dump(res))
			}
		}
	}
}

// AC-08: type precedence and conflicts (†): in → enum, boolean, integer,
// numeric, string; every losing type rule is a rule_conflict warning;
// rules that do not apply to the chosen type are dropped.
// AC: SPEC-0002 AC-08
func TestRuleTypePrecedence(t *testing.T) {
	cases := []struct {
		rules, def, typ string
		conflicts       int
	}{
		{"required|string|integer", "1", "integer", 1},
		{"required|boolean|in:x,y", "x", "enum", 1},
		{"required|string|in:x,y", "x", "enum", 1},
		{"required|integer|numeric", "1", "integer", 1},
		{"required|numeric|string", "1", "string", 1},
		{"required|boolean|integer", "1", "boolean", 1},
		{"required|string", "x", "string", 0},
	}
	for _, c := range cases {
		res := ruleSource(t, c.rules, c.def)
		if r := rulesOf(t, res); r.Type != c.typ {
			t.Errorf("%s: type %s, want %s", c.rules, r.Type, c.typ)
		}
		n := 0
		for _, i := range res.Issues {
			if i.Code == "rule_conflict" && i.Severity == "warning" {
				n++
			}
		}
		if n != c.conflicts {
			t.Errorf("%s: %d conflict warnings, want %d\n%s", c.rules, n, c.conflicts, dump(res))
		}
	}
	// Patterns on integer and length bounds on integer are dropped.
	res := ruleSource(t, "required|integer|alpha", "5")
	if r := rulesOf(t, res); len(r.Patterns) != 0 {
		t.Errorf("pattern on integer kept: %v", r.Patterns)
	}
	expectIssue(t, res, "warning", "rule_untranslatable", "/variables/0/rules", "/variables/0/rules")
	// Negative case: no conflict for a single type rule (see above, 0).
}

// AC-08: § Regex translation.
// AC: SPEC-0002 AC-08
func TestRegexTranslation(t *testing.T) {
	ok := map[string]string{
		`/^\w+$/`:     `^\w+$`,
		`/abc/i`:      `(?i)abc`,
		`/a.b/ms`:     `(?ms)a.b`,
		`/x/u`:        `x`,
		`#a/b#`:       `a/b`,
		`(a(b)c)`:     `a(b)c`,
		`[a]`:         `a`,
		`{a{2}}`:      `a{2}`,
		`<a>`:         `a`,
		`/a\/b/`:      `a\/b`,
		`/(?<n>a)/`:   `(?<n>a)`,
		`/(?i:a)b/`:   `(?i:a)b`,
		`/(a+)+$/`:    `(a+)+$`, // catastrophic in PCRE, linear in RE2
		`~^[0-9.]+$~`: `^[0-9.]+$`,
	}
	for in, want := range ok {
		got, err := importer.TranslateRegex(in)
		if err != nil || got != want {
			t.Errorf("%s → %q, %v; want %q", in, got, err, want)
		}
	}
	bad := map[string]string{
		`/a(?=b)/`:                               "lookaround",
		`/a(?!b)/`:                               "lookaround",
		`/(?<=a)b/`:                              "lookaround",
		`/(?<!a)b/`:                              "lookaround",
		`/(a)\1/`:                                "backreference",
		`/(?<n>a)\k<n>/`:                         "backreference",
		`/(?P=n)/`:                               "backreference",
		`/(?>a)/`:                                "atomic group",
		`/a++/`:                                  "possessive quantifier",
		`/a*+/`:                                  "possessive quantifier",
		`/a?+/`:                                  "possessive quantifier",
		`/a{2}+/`:                                "possessive quantifier",
		`/(?R)/`:                                 "recursion",
		`/(?1)/`:                                 "recursion",
		`/(?(1)a|b)/`:                            "conditional",
		`/\Ga/`:                                  `\G`,
		`/a\K/`:                                  `\K`,
		`/a\Z/`:                                  `\Z`,
		`/(?C1)a/`:                               "callout",
		`/(?x) a /`:                              "flag (?x)",
		`/a/x`:                                   "flag x",
		`/a/e`:                                   "flag e",
		`abc`:                                    "invalid delimiter",
		`/abc`:                                   "missing closing delimiter",
		`/[\1]/`:                                 "does not compile as RE2",
		`/a[/`:                                   "does not compile as RE2",
		`/` + strings.Repeat("a", 1025) + `/`:    "longer than 1 KiB",
		`/` + strings.Repeat("x{1000}", 7) + `/`: "too complex, or too much together with the other patterns of the egg", // Task: TASK-0662 AC-01
	}
	for in, reason := range bad {
		_, err := importer.TranslateRegex(in)
		re, isRegex := err.(*importer.RegexError) //nolint:errorlint // the concrete type is the contract
		if !isRegex || re.Reason != reason {
			t.Errorf("%.40s: %v, want %s", in, err, reason)
		}
	}
	// Patterns are matched unanchored like preg_match.
	res := ruleSource(t, `required|regex:/b/`, "abc")
	if res.ErrorCount != 0 {
		t.Errorf("unanchored pattern: %s", dump(res))
	}
}
