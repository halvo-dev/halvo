package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// keyedEntry is one `key: msg`…“ line of a keyed TypeScript catalog.
type keyedEntry struct {
	Key   string
	MsgID string // the lingui message ID (the EN source text)
	Line  int
}

// keyedLine matches an entry of a code → descriptor map:
//
//	allocation_in_use: msg`The allocation is …`,
//	"node.offline": msg`…`,
var keyedLine = regexp.MustCompile("^\\s*(?:\"([^\"]+)\"|'([^']+)'|([A-Za-z_][A-Za-z0-9_]*))\\s*:\\s*msg`((?:[^`\\\\]|\\\\.)*)`\\s*,?\\s*(?://.*)?$")

// objectStart matches the declaration of the named map.
func objectStart(name string) *regexp.Regexp {
	return regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+` + regexp.QuoteMeta(name) + `\b[^=]*=\s*\{\s*$`)
}

// readKeyed reads the entries of the object literal `name` in a TypeScript
// file. Every line of the object must be an entry, a comment or blank, so
// an entry the parser cannot read fails instead of disappearing.
func readKeyed(path, name string) ([]keyedEntry, error) {
	data, err := os.ReadFile(path) //nolint:gosec // a catalog path of the repository
	if err != nil {
		return nil, err
	}
	start := objectStart(name)
	lines := strings.Split(string(data), "\n")
	in, found := false, false
	var out []keyedEntry
	for i, line := range lines {
		if !in {
			if start.MatchString(line) {
				in, found = true, true
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "}") {
			in = false
			break
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		m := keyedLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("%s:%d: not a `key: msg`…`` entry: %s", path, i+1, trimmed)
		}
		key := m[1] + m[2] + m[3]
		id, err := linguiID(m[4])
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		out = append(out, keyedEntry{Key: key, MsgID: id, Line: i + 1})
	}
	if !found {
		return nil, fmt.Errorf("%s: no object %s", path, name)
	}
	if in {
		return nil, fmt.Errorf("%s: object %s is not closed", path, name)
	}
	return out, nil
}

var simpleIdent = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// linguiID turns the raw text of a msg`…` template literal into the
// message ID lingui extracts: escapes are decoded, ${name} becomes {name}
// and any other expression a positional {0}, {1}, ….
func linguiID(raw string) (string, error) {
	var b strings.Builder
	pos := 0
	for i := 0; i < len(raw); i++ {
		switch ch := raw[i]; {
		case ch == '\\' && i+1 < len(raw):
			i++
			switch raw[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(raw[i])
			}
		case ch == '$' && i+1 < len(raw) && raw[i+1] == '{':
			end := strings.IndexByte(raw[i:], '}')
			if end < 0 {
				return "", fmt.Errorf("unclosed ${ in %q", raw)
			}
			expr := strings.TrimSpace(raw[i+2 : i+end])
			if !simpleIdent.MatchString(expr) {
				expr = strconv.Itoa(pos)
				pos++
			}
			b.WriteByte('{')
			b.WriteString(expr)
			b.WriteByte('}')
			i += end
		default:
			b.WriteByte(ch)
		}
	}
	return b.String(), nil
}

// tsLiteral is one string or template literal of a TypeScript source.
type tsLiteral struct {
	Text string
	Line int
}

// tsLiterals lexes the string and template literals of a TypeScript or
// TSX source, skipping comments and (heuristically) regular expression
// literals. Template literal text is returned without its ${…} parts,
// whose own literals are returned separately. With jsx (a .tsx file) the
// text nodes of JSX elements are returned too, whitespace collapsed.
func tsLiterals(src string, jsx bool) []tsLiteral {
	l := tsLexer{s: src, line: 1, jsx: jsx}
	l.run(false)
	return l.out
}

type tsLexer struct {
	s    string
	i    int
	line int
	out  []tsLiteral
	jsx  bool
	prev byte   // last significant character outside literals and comments
	word string // the identifier that ended at prev ("" otherwise)
}

func (l *tsLexer) next() byte {
	ch := l.s[l.i]
	l.i++
	if ch == '\n' {
		l.line++
	}
	return ch
}

// operandKeywords are the keywords after which an expression starts, so a
// slash opens a regular expression and a < a JSX element.
var operandKeywords = map[string]bool{
	"return": true, "typeof": true, "case": true, "in": true, "of": true, "throw": true, "yield": true,
	"await": true, "void": true, "delete": true, "new": true, "else": true, "do": true, "instanceof": true,
}

// operandStart reports whether the lexer is where an operand may begin.
func (l *tsLexer) operandStart() bool {
	return l.prev == 0 || strings.IndexByte("(,=:[!&|?{};~^", l.prev) >= 0 || operandKeywords[l.word]
}

func identByte(ch byte) bool {
	return ch == '_' || ch == '$' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
}

func (l *tsLexer) significant(ch byte) {
	l.prev, l.word = ch, ""
}

// run lexes until the end, or until the } that closes a ${…} or JSX
// expression when inExpr is set.
func (l *tsLexer) run(inExpr bool) {
	depth := 0
	for l.i < len(l.s) {
		ch := l.s[l.i]
		switch {
		case ch == '/' && l.i+1 < len(l.s) && l.s[l.i+1] == '/':
			for l.i < len(l.s) && l.s[l.i] != '\n' {
				l.i++
			}
		case ch == '/' && l.i+1 < len(l.s) && l.s[l.i+1] == '*':
			l.i += 2
			for l.i < len(l.s) && (l.s[l.i] != '*' || l.i+1 >= len(l.s) || l.s[l.i+1] != '/') {
				l.next()
			}
			l.i = min(l.i+2, len(l.s))
		case ch == '/' && l.operandStart():
			l.regex()
		case ch == '<' && l.jsx && l.operandStart() && l.i+1 < len(l.s) && (l.s[l.i+1] == '>' || unicodeLetter(l.s[l.i+1])):
			l.element()
			l.significant(')')
		case ch == '\'' || ch == '"':
			l.quoted(ch)
		case ch == '`':
			l.template()
		case ch == '{':
			depth++
			l.significant(l.next())
		case ch == '}':
			if inExpr && depth == 0 {
				l.next()
				return
			}
			depth--
			l.significant(l.next())
		case identByte(ch):
			start := l.i
			for l.i < len(l.s) && identByte(l.s[l.i]) {
				l.i++
			}
			l.prev, l.word = 'a', l.s[start:l.i]
		default:
			if ch > ' ' {
				l.significant(ch)
			}
			l.next()
		}
	}
}

func unicodeLetter(ch byte) bool { return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') }

// element lexes one JSX element from its <: attribute strings and
// expressions, then (unless self-closing) its children up to the matching
// closing tag. Text children are returned as literals.
func (l *tsLexer) element() {
	l.next() // <
	for l.i < len(l.s) {
		ch := l.s[l.i]
		switch {
		case ch == '"' || ch == '\'':
			l.quoted(ch)
		case ch == '{':
			l.next()
			l.prev, l.word = '(', ""
			l.run(true)
		case ch == '/' && l.i+1 < len(l.s) && l.s[l.i+1] == '>':
			l.i += 2
			return
		case ch == '>':
			l.next()
			l.children()
			return
		default:
			l.next()
		}
	}
}

// children lexes JSX children up to and including the closing tag.
func (l *tsLexer) children() {
	var text strings.Builder
	line := l.line
	flush := func() {
		if t := strings.Join(strings.Fields(text.String()), " "); t != "" {
			l.out = append(l.out, tsLiteral{Text: t, Line: line})
		}
		text.Reset()
	}
	for l.i < len(l.s) {
		ch := l.s[l.i]
		switch {
		case ch == '{':
			flush()
			l.next()
			l.prev, l.word = '(', ""
			l.run(true)
			line = l.line
		case ch == '<' && l.i+1 < len(l.s) && l.s[l.i+1] == '/':
			flush()
			for l.i < len(l.s) && l.s[l.i] != '>' {
				l.next()
			}
			if l.i < len(l.s) {
				l.next()
			}
			return
		case ch == '<':
			flush()
			l.element()
			line = l.line
		default:
			if text.Len() == 0 && ch > ' ' {
				line = l.line
			}
			text.WriteByte(l.next())
		}
	}
	flush()
}

func (l *tsLexer) regex() {
	l.next()
	inClass := false
	for l.i < len(l.s) {
		ch := l.next()
		switch {
		case ch == '\\' && l.i < len(l.s):
			l.next()
		case ch == '[':
			inClass = true
		case ch == ']':
			inClass = false
		case ch == '/' && !inClass:
			l.significant('a')
			return
		case ch == '\n':
			return
		}
	}
}

func (l *tsLexer) quoted(q byte) {
	line := l.line
	l.next()
	var b strings.Builder
	for l.i < len(l.s) {
		ch := l.next()
		if ch == '\\' && l.i < len(l.s) {
			b.WriteByte(l.next())
			continue
		}
		if ch == q || ch == '\n' {
			break
		}
		b.WriteByte(ch)
	}
	l.out = append(l.out, tsLiteral{Text: b.String(), Line: line})
	l.significant('a')
}

func (l *tsLexer) template() {
	line := l.line
	l.next()
	var b strings.Builder
	for l.i < len(l.s) {
		ch := l.next()
		switch {
		case ch == '\\' && l.i < len(l.s):
			b.WriteByte(l.next())
		case ch == '`':
			l.out = append(l.out, tsLiteral{Text: b.String(), Line: line})
			l.significant('a')
			return
		case ch == '$' && l.i < len(l.s) && l.s[l.i] == '{':
			l.next()
			b.WriteString("${…}")
			saved, savedWord := l.prev, l.word
			l.prev, l.word = '(', ""
			l.run(true)
			l.prev, l.word = saved, savedWord
		default:
			b.WriteByte(ch)
		}
	}
	l.out = append(l.out, tsLiteral{Text: b.String(), Line: line})
}
