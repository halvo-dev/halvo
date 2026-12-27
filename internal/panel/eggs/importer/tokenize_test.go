package importer_test

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// AC-46: one conformance test per row of § Startup tokenization.
// AC: SPEC-0002 AC-46
func TestStartupTokenizationRows(t *testing.T) {
	ok := []struct {
		row, in string
		want    []string
	}{
		{"blanks and tabs separate words", "  java\t-jar  a.jar  ", []string{"java", "-jar", "a.jar"}},
		{"single quotes are literal", `java '-Dx=$HOME ` + "`id`" + ` "q"'`, []string{"java", `-Dx=$HOME ` + "`id`" + ` "q"`}},
		{"single quotes may be empty", `java ''`, []string{"java", ""}},
		{"double quotes are literal", `java "a b"`, []string{"java", "a b"}},
		{"double quotes: \\\" and \\\\", `java "a\"b\\c"`, []string{"java", `a"b\c`}},
		{"double quotes may hold a placeholder", `java "-Dx={{SERVER_MEMORY}}"`, []string{"java", "-Dx={{SERVER_MEMORY}}"}},
		{"backslash escapes a blank", `java a\ b`, []string{"java", "a b"}},
		{"backslash escapes quotes and backslash", `java \'\"\\`, []string{"java", `'"\`}},
		{"placeholder outside quotes", "java {{SERVER_JARFILE}}", []string{"java", "{{SERVER_JARFILE}}"}},
		{"concatenation stays one word", "java -Xmx{{SERVER_MEMORY}}M", []string{"java", "-Xmx{{SERVER_MEMORY}}M"}},
		{"concatenation across quotes", `java "a{{X}}b"c`, []string{"java", "a{{X}}bc"}},
		{"# inside a word is literal", "java a#b", []string{"java", "a#b"}},
		{"~ inside a word is literal", "java a~b", []string{"java", "a~b"}},
		{"= and ] and ! are literal", "java -Da=b] x!", []string{"java", "-Da=b]", "x!"}},
		{"@ is literal", "java @unix_args.txt", []string{"java", "@unix_args.txt"}},
	}
	for _, c := range ok {
		got, err := importer.Tokenize(c.in)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q → %q, %v; want %q", c.row, c.in, got, err, c.want)
		}
	}
	bad := []struct {
		row, in, construct string
		offset             int
	}{
		{"placeholder inside single quotes", "java '{{SERVER_JARFILE}}'", "placeholder inside single quotes", 6},
		{"$ inside double quotes", `java "$HOME"`, "parameter expansion $", 6},
		{"backtick inside double quotes", "java \"`id`\"", "command substitution (backtick)", 6},
		{"$( inside double quotes", `java "$(id)"`, "command substitution $(", 6},
		{"other backslash inside double quotes", `java "a\nb"`, "backslash escape inside double quotes", 7},
		{"backslash at the end", `java a\`, "backslash at the end", 6},
		{"backslash before another character", `java \$x`, "backslash escape", 5},
		{"command substitution", "java $(id)", "command substitution $(", 5},
		{"nested command substitution in a word", "java -Dx=a$(echo $(id))", "command substitution $(", 10},
		{"command substitution in a concatenated quoted word", `java -D"x"$(id)`, "command substitution $(", 10},
		{"backtick", "java `id`", "command substitution (backtick)", 5},
		{"backtick in a concatenated word", "java a`id`b", "command substitution (backtick)", 6},
		{"semicolon", "java;id", "command separator ;", 4},
		{"pipe", "java | cat", "pipe |", 5},
		{"and", "java && id", "operator &", 5},
		{"background", "java &", "operator &", 5},
		{"redirect out", "java > log", "redirection >", 5},
		{"redirect in", "java < in", "redirection <", 5},
		{"subshell open", "(java)", "subshell (", 0},
		{"subshell close", "java)", "subshell )", 4},
		{"newline", "java\nid", "newline", 4},
		{"comment at word start", "java #x", "comment #", 5},
		{"$NAME", "java $HOME", "parameter expansion $", 5},
		{"${…}", "java ${HOME}", "parameter expansion ${", 5},
		{"${…} with default", "java ${X:-y}", "parameter expansion ${", 5},
		{"glob *", "java *.jar", "globbing *", 5},
		{"glob ?", "java a?.jar", "globbing ?", 6},
		{"glob [", "java [ab].jar", "globbing [", 5},
		{"test bracket", "[ -f x ] && java", "globbing [", 0},
		{"tilde at word start", "java ~/x", "tilde expansion ~", 5},
		{"brace expansion {", "java {a,b}", "brace expansion {", 5},
		{"brace }", "java a}", "brace expansion }", 6},
		{"unterminated placeholder", "java {{SERVER_JARFILE", "unterminated placeholder", 5},
		{"unterminated single quote", "java 'a", "unterminated single quote", 5},
		{"unterminated double quote", `java "a`, "unterminated double quote", 5},
		{"control character", "java\x01", "control character", 4},
	}
	for _, c := range bad {
		_, err := importer.Tokenize(c.in)
		var te *importer.TokenError
		if !errors.As(err, &te) || te.Construct != c.construct || te.Offset != c.offset {
			t.Errorf("%s: %q → %v, want %s at %d", c.row, c.in, err, c.construct, c.offset)
		}
	}
	if _, err := importer.Tokenize(" \t "); !errors.Is(err, importer.ErrEmptyStartup) {
		t.Errorf("empty result: %v", err)
	}
}

// AC-46: every rejected construct becomes a startup_shell_construct issue
// naming the construct and the offset; it is a warning, because the egg is
// imported in shell mode (D67).
// AC: SPEC-0002 AC-46
// Task: TASK-0564 AC-01
func TestStartupTokenizationIssue(t *testing.T) {
	res := run(t, source(t, func(m map[string]any) { m["startup"] = "java -jar x.jar & echo $(id)" }))
	expectIssue(t, res, "warning", "startup_shell_construct", "/startup", "/startup/0/argv")
	for _, i := range res.Issues {
		if i.Code == "startup_shell_construct" && (!strings.Contains(i.Detail, "operator &") || !strings.Contains(i.Detail, "byte 16") || !strings.Contains(i.Detail, "imported in shell mode")) {
			t.Errorf("detail lacks construct, offset or mode: %s", i.Detail)
		}
	}
	empty := run(t, source(t, func(m map[string]any) { m["startup"] = "" }))
	expectIssue(t, empty, "error", "field_missing", "/startup", "/startup/0/argv")
}

type programCase struct {
	Argv []string `json:"argv"`
	OK   bool     `json:"ok"`
	Why  string   `json:"why"`
}

// sourceWord quotes one Halvo argv element as a source startup word:
// placeholders in double quotes (source form), everything else in single
// quotes.
func sourceWord(a string) string {
	a = strings.ReplaceAll(a, "{{var.", "{{")
	a = strings.ReplaceAll(a, "{{server.heap_mib}}", "{{SERVER_MEMORY}}")
	if strings.Contains(a, "{{") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(a) + `"`
	}
	return "'" + a + "'"
}

// AC-46 / AC-52 (importer part): the shared program rule table gives the
// same accept/reject result after tokenization (startup_shell_interpreter);
// a rejected argv is imported in shell mode, an accepted one stays an argv.
// AC: SPEC-0002 AC-46
// AC: SPEC-0002 AC-52
func TestProgramRuleImporter(t *testing.T) {
	data, err := os.ReadFile("../format/testdata/program-rule.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []programCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Cases {
		words := make([]string, len(c.Argv))
		for i, a := range c.Argv {
			words[i] = sourceWord(a)
		}
		startup := strings.Join(words, " ")
		res := run(t, source(t, func(m map[string]any) {
			m["startup"] = startup
			for _, name := range []string{"JAVA", "X"} {
				m["variables"] = append(m["variables"].([]any), map[string]any{"name": name, "env_variable": name,
					"default_value": "", "user_viewable": true, "user_editable": true, "rules": "nullable|string"})
			}
		}))
		rejected := hasIssue(res, "warning", "startup_shell_interpreter", "/startup", "/startup/0/argv/0")
		if rejected == c.OK || def(t, res).Shell() == c.OK {
			t.Errorf("%q (%s) as %s: rejected=%v, want ok=%v\n%s", c.Argv, c.Why, startup, rejected, c.OK, dump(res))
		}
	}
}

// D56 regression (TASK-0017 review): community startup strings that hide a
// shell behind a wrapper are startup_shell_interpreter issues and never an
// argv egg.
func TestProgramRuleWrapperBypass(t *testing.T) {
	for _, startup := range []string{
		"env -u UNUSED sh -c 'echo bypass'",
		"env {{SERVER_JARFILE}} -c 'echo bypass'",
		"busybox {{SERVER_JARFILE}} -c 'echo bypass'",
		"/usr/bin/env -i java -jar x.jar",
	} {
		res := run(t, source(t, func(m map[string]any) { m["startup"] = startup }))
		if !hasIssue(res, "warning", "startup_shell_interpreter", "/startup", "/startup/0/argv/0") || !def(t, res).Shell() {
			t.Errorf("%q imported without startup_shell_interpreter:\n%s", startup, dump(res))
		}
	}
}
