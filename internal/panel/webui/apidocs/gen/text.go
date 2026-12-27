package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The descriptions of the contract also tell the authors of the panel where a
// rule comes from ("SPEC-0005 D31", "TASK-0071 implements this operation").
// The documents they cite are not public, so a reader with a key gets the
// sentences without them.
const (
	reference  = `(?:(?:SPEC|TASK|ADR)-\d+|D\d+[a-z]?(?:\(\d+\))?|[STF]\d?-(?:[A-Z]+-)?\d+|[PEF]\d-[A-Z]+-\d+|AC-\d+|§ ?(?:Behavior )?[\d.]*\d)`
	references = reference + `(?:(?:, ?| and | to |/|–| )` + reference + `)*`
	mentions   = `(?:(?:see|contract for|enforced by|implemented by|implementation owner|for) )?` + references + `(?: contract)?`
)

var referenceRules = []struct {
	pattern *regexp.Regexp
	with    string
}{
	// "(SPEC-0005 D31)", "(TASK-0513, implemented by TASK-0564)"
	{regexp.MustCompile(`\s*\(` + mentions + `(?:[,;:]? ` + mentions + `)*\)`), ""},
	// "(IPv4 only, D32(2))", "(D33; no direct writes)"
	{regexp.MustCompile(`[,;] ` + references + `\)`), ")"},
	{regexp.MustCompile(`\(` + references + `[,;:] `), "("},
	// "TASK-0092 implements this SPEC-0010 operation through the services."
	{regexp.MustCompile(`(^|[.;] )TASK-\d+ implements this(?: SPEC-\d+)? operation(?:[^.:;]|\.\S)*[.:;](?: |$)`), "$1"},
	// "SPEC-0014 D20; 1 to 16 tags", "TASK-0508 (Wings pids_limit). Default 512"
	{regexp.MustCompile(`(^|[.;] )` + mentions + `(?: \([^()]*\))?(?:[,;]? ` + mentions + `)*(?:[.:;,](?: |$)|$)`), "$1"},
}

// withoutReferences removes the references a reader cannot follow. What
// remains of one inside a sentence is left alone.
func withoutReferences(text string) string {
	out := text
	// Again while something goes: the first of two references in a row ends
	// with the space the second one has to start after.
	for before := ""; out != before; {
		before = out
		for _, rule := range referenceRules {
			out = rule.pattern.ReplaceAllString(out, rule.with)
		}
	}
	out = strings.TrimSpace(out)
	if out == text || out == "" {
		return out
	}
	word, _, _ := strings.Cut(out, " ")
	if strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsLetter(r) }) {
		return out // a field name such as external_id stays as it is
	}
	first, size := utf8.DecodeRuneInString(out)
	return string(unicode.ToUpper(first)) + out[size:]
}
