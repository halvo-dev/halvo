package main

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The descriptions of the contract also tell the authors of the panel where a
// rule comes from ("SPEC-0005 D31", "TASK-0071 implements this operation").
// The documents they cite are not public, so a reader with a key gets the
// sentences without them.
const (
	reference  = `(?:(?:SPEC|TASK|ADR)-\d+|D\d+[a-z]?(?:\(\d+\))?|[STF]\d?-(?:[A-Z]+-)?\d+|[PEF]\d?-[A-Z]+-\d+|C\d-\d+|audit [A-Z]-\d+|AC-\d+|§ ?(?:Behavior )?[\d.]*\d)`
	references = reference + `(?:(?:, ?| and | to |/|–| )` + reference + `)*`
	mentions   = `(?:(?:see|contract for|enforced by|implemented by|implementation owner|for) )?` + references + `(?: contract)?`
	// parentheses with at most one more pair inside
	parentheses = `\((?:[^()]|\([^()]*\))*\)`
	sentenceEnd = `[.:;,](?: |$)`
)

type textRule struct {
	pattern *regexp.Regexp
	with    string
}

var referenceRules = []textRule{
	// "Until implemented, returns 501.", "a panel without the implementation
	// answers 501 not_implemented.": the document has built operations only.
	{regexp.MustCompile(`(^|[.;] )[^.;]*\b501\b[^.;]*(?:[.;](?: |$)|$)`), "$1"},
	// "(SPEC-0005 D31)", "(TASK-0513, implemented by TASK-0564)"
	{regexp.MustCompile(`\s*\(` + mentions + `(?:[,;:]? ` + mentions + `)*\)`), ""},
	// "(IPv4 only, D32(2))", "(D33; no direct writes)", "(yes; D32 unchanged)"
	{regexp.MustCompile(`[,;] ` + references + `(?: unchanged)?\)`), ")"},
	{regexp.MustCompile(`\(` + references + `[,;:] `), "("},
	// "TASK-0092 implements this SPEC-0010 operation through the services."
	{regexp.MustCompile(`(^|[.;] )TASK-\d+ implements (?:this(?: SPEC-\d+)? operation|` + references + `)(?:[^.:;]|\.\S)*[.:;](?: |$)`), "$1"},
	// "SPEC-0014 D20; 1 to 16 tags", "TASK-0508 (Wings pids_limit). Default 512"
	{regexp.MustCompile(`(^|[.;] )` + mentions + `(?: ` + parentheses + `)?(?:[,;]? ` + mentions + `)*(?:` + sentenceEnd + `|$)`), "$1"},
	// "TASK-0510 adds SIGABRT", "D58 (TASK-0136 format) adds ini": what was
	// added is there. Only what such a sentence says about its document goes.
	{regexp.MustCompile(`(^|[.;] )TASK-\d+ `), "$1"},
	{regexp.MustCompile(`(^|[.;] )` + references + `(?: \(` + reference + `[^()]*\))? (add|adds|from|holds|password|server) `), "$1$2 "},
}

// repositoryRules rewrite what only the repository holds, whether or not a
// reference stands beside it: the file a list comes from, the package that
// does the work, and who added a value.
var repositoryRules = []textRule{
	{regexp.MustCompile(` added by \p{Lu}\p{L}+ on \d{4}-\d\d-\d\d`), " are accepted too"},
	// "(environment/docker/power.go)"
	{regexp.MustCompile(` \((?:[\w-]+/)+\w+\.(?:go|php)\)`), ""},
	{regexp.MustCompile(` through internal/shared/safehttp only`), ""},
	{regexp.MustCompile(`\binternal/daemon/fs`), "its own file layer"},
	{regexp.MustCompile(` as gen/activity \w+`), ""},
	{regexp.MustCompile(`(^|[.;] )gen/\S+ is [^.;]*[.;](?: |$)`), "$1"},
	{regexp.MustCompile(`\bcontracts/(?:egg/)?errors\.yaml`), "the error catalog"},
	{regexp.MustCompile(`\bcontracts/permissions\.yaml`), "the permission catalog"},
	{regexp.MustCompile(`\bcontracts/settings\.yaml`), "the settings catalog"},
	{regexp.MustCompile(`\bcontracts/activity\.yaml`), "the activity catalog"},
	{regexp.MustCompile(`\bcontracts/access\.yaml`), "the access matrix"},
	{regexp.MustCompile(`\bcontracts/egg/template\.yaml`), "the template rules"},
	{regexp.MustCompile(`\bcontracts/egg/features\.yaml`), "the feature catalog"},
}

// prose cleans the descriptions of one contract.
type prose struct {
	names map[string]bool // see contractNames
}

// clean removes the references a reader cannot follow. What remains of one
// inside a sentence is left alone.
func (p prose) clean(text string) string {
	out := text
	// Again while something goes: the first of two references in a row ends
	// with the space the second one has to start after.
	for before := ""; out != before; {
		before = out
		for _, rule := range slices.Concat(referenceRules, repositoryRules) {
			out = rule.pattern.ReplaceAllString(out, rule.with)
		}
	}
	out = strings.TrimSpace(out)
	if out == text || out == "" || strings.HasPrefix(text, out) {
		return out
	}
	// What was the middle of a sentence is its start now, unless it starts
	// with a name, which stays as it is.
	word, _, _ := strings.Cut(out, " ")
	word = strings.TrimSuffix(word, ",")
	if p.names[word] || strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsLetter(r) }) {
		return out
	}
	first, size := utf8.DecodeRuneInString(out)
	return string(unicode.ToUpper(first)) + out[size:]
}

// contractNames collects the names a description may start with: fields,
// parameters and the values of enumerations.
func contractNames(node any) map[string]bool {
	names := map[string]bool{}
	var visit func(node any)
	visit = func(node any) {
		switch v := node.(type) {
		case []any:
			for _, child := range v {
				visit(child)
			}
		case object:
			if fields, ok := v["properties"].(object); ok {
				for name := range fields {
					names[name] = true
				}
			}
			if name, ok := v["name"].(string); ok && v["in"] != nil {
				names[name] = true
			}
			values, _ := v["enum"].([]any)
			for _, value := range values {
				if name, ok := value.(string); ok {
					names[name] = true
				}
			}
			for _, child := range v {
				visit(child)
			}
		}
	}
	visit(node)
	return names
}
