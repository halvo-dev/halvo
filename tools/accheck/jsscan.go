package main

import "strings"

// A small JavaScript/TypeScript lexer, enough to find `test(`/`it(` calls,
// their extent and the line comments without a TypeScript parser
// dependency (TASK-0139). It knows strings, template literals with nested
// expressions, regular expression literals (by the previous token) and
// comments. Strings and regular expressions never span a line, so a
// misread JSX text (`Don't`) costs at most the rest of its line.

type jsTokKind byte

const (
	jsIdent jsTokKind = iota + 1
	jsPunct
	jsString
	jsTemplate
	jsRegex
	jsNumber
)

type jsTok struct {
	kind jsTokKind
	text string
	line int // first line
	end  int // last line (templates span lines)
}

type jsLexer struct {
	src      string
	i        int
	line     int
	comments []comment
}

func lexJS(src string) ([]jsTok, []comment) {
	lx := &jsLexer{src: src, line: 1}
	var toks []jsTok
	lx.lex(&toks, false)
	return toks, lx.comments
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || c >= 0x80 || (c|0x20 >= 'a' && c|0x20 <= 'z')
}

func isIdentChar(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

// lex appends tokens until the end of the source or, with nested, until the
// `}` that closes a template expression.
func (lx *jsLexer) lex(toks *[]jsTok, nested bool) {
	depth := 0
	lastLine := 0 // line of the last token on which code stood
	for lx.i < len(lx.src) {
		c := lx.src[lx.i]
		switch {
		case c == '\n':
			lx.line++
			lx.i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			lx.i++
		case c == '/' && lx.peek(1) == '/':
			start := lx.i + 2
			end := strings.IndexByte(lx.src[start:], '\n')
			if end < 0 {
				end = len(lx.src) - start
			}
			if !nested {
				lx.comments = append(lx.comments, comment{
					Line: lx.line,
					Text: strings.TrimLeft(lx.src[start:start+end], " \t"),
					Full: lastLine != lx.line,
				})
			}
			lx.i = start + end
		case c == '/' && lx.peek(1) == '*':
			end := strings.Index(lx.src[lx.i+2:], "*/")
			if end < 0 {
				end = len(lx.src) - lx.i - 2
			}
			body := lx.src[lx.i : lx.i+2+end]
			lx.line += strings.Count(body, "\n")
			lx.i += 2 + end + 2
			if lx.i > len(lx.src) {
				lx.i = len(lx.src)
			}
		case (c == '\'' || c == '"') && lx.i > 0 && isIdentChar(lx.src[lx.i-1]) && lx.src[lx.i-1] < 0x80:
			// `Don't` in JSX text: in code a quote never follows a word.
			*toks = append(*toks, jsTok{kind: jsPunct, text: string(c), line: lx.line, end: lx.line})
			lx.i++
			lastLine = lx.line
		case c == '\'' || c == '"':
			*toks = append(*toks, jsTok{kind: jsString, text: lx.readString(c), line: lx.line, end: lx.line})
			lastLine = lx.line
		case c == '`':
			start := lx.line
			text := lx.readTemplate()
			*toks = append(*toks, jsTok{kind: jsTemplate, text: text, line: start, end: lx.line})
			lastLine = lx.line
		case c == '/' && lx.i > 0 && lx.src[lx.i-1] == '<':
			// A JSX closing tag `</p>`, not a regular expression.
			*toks = append(*toks, jsTok{kind: jsPunct, text: "/", line: lx.line, end: lx.line})
			lx.i++
			lastLine = lx.line
		case c == '/' && regexAllowed(*toks):
			*toks = append(*toks, jsTok{kind: jsRegex, text: lx.readRegex(), line: lx.line, end: lx.line})
			lastLine = lx.line
		case isIdentStart(c):
			j := lx.i
			for j < len(lx.src) && isIdentChar(lx.src[j]) {
				j++
			}
			*toks = append(*toks, jsTok{kind: jsIdent, text: lx.src[lx.i:j], line: lx.line, end: lx.line})
			lx.i = j
			lastLine = lx.line
		case c >= '0' && c <= '9':
			j := lx.i
			for j < len(lx.src) && (isIdentChar(lx.src[j]) || lx.src[j] == '.') {
				j++
			}
			*toks = append(*toks, jsTok{kind: jsNumber, text: lx.src[lx.i:j], line: lx.line, end: lx.line})
			lx.i = j
			lastLine = lx.line
		default:
			if nested {
				switch c {
				case '{':
					depth++
				case '}':
					if depth == 0 {
						lx.i++
						return
					}
					depth--
				}
			}
			*toks = append(*toks, jsTok{kind: jsPunct, text: string(c), line: lx.line, end: lx.line})
			lx.i++
			lastLine = lx.line
		}
	}
}

func (lx *jsLexer) peek(n int) byte {
	if lx.i+n < len(lx.src) {
		return lx.src[lx.i+n]
	}
	return 0
}

// readString reads a quoted string; an unterminated one ends at the line.
func (lx *jsLexer) readString(q byte) string {
	start := lx.i
	lx.i++
	for lx.i < len(lx.src) {
		switch c := lx.src[lx.i]; c {
		case '\\':
			if lx.peek(1) == '\n' {
				lx.line++
			}
			lx.i += 2
		case q:
			lx.i++
			return lx.src[start:lx.i]
		case '\n':
			return lx.src[start:lx.i]
		default:
			lx.i++
		}
	}
	if lx.i > len(lx.src) {
		lx.i = len(lx.src)
	}
	return lx.src[start:lx.i]
}

func (lx *jsLexer) readTemplate() string {
	start := lx.i
	lx.i++
	for lx.i < len(lx.src) {
		switch c := lx.src[lx.i]; {
		case c == '\\':
			if lx.peek(1) == '\n' {
				lx.line++
			}
			lx.i += 2
		case c == '`':
			lx.i++
			return lx.src[start:lx.i]
		case c == '$' && lx.peek(1) == '{':
			lx.i += 2
			var scratch []jsTok
			lx.lex(&scratch, true)
		case c == '\n':
			lx.line++
			lx.i++
		default:
			lx.i++
		}
	}
	if lx.i > len(lx.src) {
		lx.i = len(lx.src)
	}
	return lx.src[start:lx.i]
}

func (lx *jsLexer) readRegex() string {
	start := lx.i
	lx.i++
	class := false
	for lx.i < len(lx.src) {
		c := lx.src[lx.i]
		switch {
		case c == '\n':
			return lx.src[start:lx.i]
		case c == '\\':
			lx.i += 2
			continue
		case c == '[':
			class = true
		case c == ']':
			class = false
		case c == '/' && !class:
			lx.i++
			for lx.i < len(lx.src) && isIdentChar(lx.src[lx.i]) {
				lx.i++
			}
			return lx.src[start:lx.i]
		}
		lx.i++
	}
	if lx.i > len(lx.src) {
		lx.i = len(lx.src)
	}
	return lx.src[start:lx.i]
}

var regexKeywords = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "of": true,
	"new": true, "delete": true, "void": true, "throw": true, "case": true,
	"do": true, "else": true, "yield": true, "await": true,
}

// regexAllowed decides whether a `/` starts a regular expression literal
// from the token before it.
func regexAllowed(toks []jsTok) bool {
	if len(toks) == 0 {
		return true
	}
	p := toks[len(toks)-1]
	switch p.kind {
	case jsPunct:
		return p.text != ")" && p.text != "]"
	case jsIdent:
		return regexKeywords[p.text]
	default:
		return false
	}
}

// Test modifiers of Playwright, Vitest and node:test that keep a call a
// test declaration; `test.describe`, `test.step`, hooks and `test.use` are
// not tests. The group modifiers take their own argument list first
// (`it.each(table)("title", fn)`).
var (
	jsTestModifiers = map[string]bool{
		"only": true, "skip": true, "fixme": true, "fail": true, "slow": true,
		"concurrent": true, "sequential": true, "todo": true,
	}
	jsGroupModifiers = map[string]bool{"each": true, "for": true, "skipIf": true, "runIf": true}
)

// scanJS returns the test declarations and line comments of a JS/TS test
// file. A declaration is `test(…)` or `it(…)` (with modifiers) whose first
// argument is a title literal, or whose second argument is a function or
// options object; `test.skip(condition, "reason")` inside a body is an
// annotation, not a test.
func scanJS(rel, src string) ([]*TestDecl, []comment) {
	toks, comments := lexJS(src)
	var decls []*TestDecl
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind != jsIdent || (t.text != "test" && t.text != "it") {
			continue
		}
		// `t.test("name", fn)` is a node:test subtest: a declaration of its
		// own inside its parent (`re.test(s)` has one argument and no
		// literal title, so it is no declaration).
		nested := false
		if i > 0 {
			p := toks[i-1]
			if p.kind == jsIdent && p.text == "function" {
				continue
			}
			if p.kind == jsPunct && p.text == "." {
				if t.text != "test" || i < 2 || toks[i-2].kind != jsIdent {
					continue
				}
				nested = true
			}
		}
		j := i + 1
		ok := true
		for ok && j+1 < len(toks) && toks[j].kind == jsPunct && toks[j].text == "." && toks[j+1].kind == jsIdent {
			mod := toks[j+1].text
			j += 2
			switch {
			case jsTestModifiers[mod]:
			case jsGroupModifiers[mod]:
				k := matchParen(toks, j)
				if k < 0 {
					ok = false
				}
				j = k + 1
			default:
				ok = false
			}
		}
		if !ok || j >= len(toks) || toks[j].kind != jsPunct || toks[j].text != "(" {
			continue
		}
		k := matchParen(toks, j)
		if k < 0 {
			// Unbalanced (a misread): the body runs to the end, bounded
			// below by the next declaration.
			k = len(toks) - 1
		}
		args := splitArgs(toks[j+1 : k])
		if !isDeclaration(args) || (nested && !isSubtest(args)) {
			continue
		}
		decls = append(decls, &TestDecl{Kind: "js", File: rel, Line: t.line, TitleLine: toks[j].line, End: toks[k].end, Name: jsTitle(args[0]), Dynamic: nested})
	}
	// Top-level tests do not nest: a body ends before the next top-level
	// declaration, which bounds a misread (a parenthesis in JSX text). A
	// subtest belongs to the innermost test that holds it and ends with it.
	var top []*TestDecl
	for _, d := range decls {
		if !d.Dynamic {
			top = append(top, d)
		}
	}
	for i := 0; i+1 < len(top); i++ {
		if top[i].End >= top[i+1].Line {
			top[i].End = top[i+1].Line - 1
		}
	}
	for _, d := range decls {
		if !d.Dynamic {
			continue
		}
		d.Dynamic = false // only a marker while scanning; JS subtests match by line
		for _, p := range decls {
			if p != d && p.Line <= d.Line && d.Line <= p.End && (d.Parent == nil || p.Line >= d.Parent.Line) && p.Parent != d {
				d.Parent = p
			}
		}
		if d.Parent == nil {
			// A `x.test(…)` outside any test is no subtest.
			d.Kind = ""
			continue
		}
		if d.End > d.Parent.End {
			d.End = d.Parent.End
		}
	}
	out := decls[:0]
	for _, d := range decls {
		if d.Kind != "" {
			out = append(out, d)
		}
	}
	return out, comments
}

// isSubtest: a literal title and a function as the second argument.
func isSubtest(args [][]jsTok) bool {
	if len(args) < 2 || len(args[0]) != 1 || (args[0][0].kind != jsString && args[0][0].kind != jsTemplate) || len(args[1]) == 0 {
		return false
	}
	s := args[1][0]
	return (s.kind == jsIdent && (s.text == "async" || s.text == "function")) || (s.kind == jsPunct && s.text == "(")
}

// matchParen returns the index of the `)` closing the `(` at toks[open].
func matchParen(toks []jsTok, open int) int {
	if open >= len(toks) || toks[open].kind != jsPunct || toks[open].text != "(" {
		return -1
	}
	depth := 0
	for k := open; k < len(toks); k++ {
		if toks[k].kind != jsPunct {
			continue
		}
		switch toks[k].text {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return -1
}

func splitArgs(toks []jsTok) [][]jsTok {
	var args [][]jsTok
	depth, start := 0, 0
	for k, t := range toks {
		if t.kind != jsPunct {
			continue
		}
		switch t.text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		case ",":
			if depth == 0 {
				args = append(args, toks[start:k])
				start = k + 1
			}
		}
	}
	if start < len(toks) {
		args = append(args, toks[start:])
	}
	return args
}

func isDeclaration(args [][]jsTok) bool {
	if len(args) == 0 || len(args[0]) == 0 {
		return false
	}
	if a := args[0]; len(a) == 1 && (a[0].kind == jsString || a[0].kind == jsTemplate) {
		return true
	}
	if len(args) < 2 || len(args[1]) == 0 {
		return false
	}
	switch s := args[1][0]; {
	case s.kind == jsIdent && (s.text == "async" || s.text == "function"):
		return true
	case s.kind == jsPunct && (s.text == "(" || s.text == "{"):
		return true
	}
	return false
}

// jsTitle returns a literal title without its quotes, else "".
func jsTitle(arg []jsTok) string {
	if len(arg) != 1 {
		return ""
	}
	t := arg[0]
	switch t.kind {
	case jsString:
		if len(t.text) >= 2 {
			return t.text[1 : len(t.text)-1]
		}
	case jsTemplate:
		if !strings.Contains(t.text, "${") && len(t.text) >= 2 {
			return t.text[1 : len(t.text)-1]
		}
	}
	return ""
}

// scanBats returns the `@test "name" {` blocks (to the next line holding
// only `}`) and the `#` comments of a bats file.
func scanBats(rel, src string) ([]*TestDecl, []comment) {
	var decls []*TestDecl
	var comments []comment
	var open *TestDecl
	for n, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			comments = append(comments, comment{Line: n + 1, Text: strings.TrimLeft(strings.TrimPrefix(trimmed, "#"), " \t"), Full: true})
			continue
		}
		if open != nil {
			if strings.TrimRight(line, " \t\r") == "}" {
				open.End = n + 1
				open = nil
			}
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, "@test "); ok {
			d := &TestDecl{Kind: "bats", File: rel, Line: n + 1, End: n + 1, Name: batsName(rest)}
			decls = append(decls, d)
			if strings.HasSuffix(trimmed, "{") {
				open = d
			}
		}
	}
	if open != nil {
		open.End = strings.Count(src, "\n") + 1
	}
	return decls, comments
}

func batsName(rest string) string {
	rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "{"))
	if len(rest) >= 2 && (rest[0] == '"' || rest[0] == '\'') && rest[len(rest)-1] == rest[0] {
		if rest[0] == '"' {
			// bats prints the title the shell made of it: inside double
			// quotes a backslash escapes only $, `, " and \ (TASK-0431).
			return batsUnescape.Replace(rest[1 : len(rest)-1])
		}
		return rest[1 : len(rest)-1]
	}
	return rest
}

var batsUnescape = strings.NewReplacer(`\$`, `$`, "\\`", "`", `\"`, `"`, `\\`, `\`)
