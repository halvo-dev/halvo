package importer

import (
	"fmt"
	"strings"
)

// TokenError is a startup string that § Startup tokenization rejects: the
// construct and its byte offset in the source string.
type TokenError struct {
	Construct string
	Offset    int
	Hint      string
}

func (e *TokenError) Error() string {
	msg := fmt.Sprintf("%s at byte %d", e.Construct, e.Offset)
	if e.Hint != "" {
		msg += " (" + e.Hint + ")"
	}
	return msg
}

// ErrEmptyStartup is a startup string without any word (field_missing).
var ErrEmptyStartup = &TokenError{Construct: "empty startup command"}

// Tokenize turns a source startup string into an argv of templates with
// strict POSIX word rules (§ Startup tokenization, D34). Placeholders
// {{…}} are kept verbatim for the rewrite; anything a shell would
// interpret is an error. It never runs a shell or evaluates anything.
func Tokenize(s string) ([]string, error) {
	words, err := tokenize(s)
	if err != nil {
		return nil, err
	}
	argv := make([]string, len(words))
	for i, w := range words {
		argv[i] = w.text
	}
	return argv, nil
}

// token is one word of a startup string. quoted says that a part of it was in
// quotes, so a shell would keep it one word even with an empty value.
type token struct {
	text   string
	quoted bool
}

func tokenize(s string) ([]token, error) {
	var words []token
	var word strings.Builder
	inWord, quoted := false, false
	end := func() {
		if inWord {
			words = append(words, token{word.String(), quoted})
		}
		word.Reset()
		inWord, quoted = false, false
	}
	fail := func(construct string, off int, hint string) error {
		return &TokenError{Construct: construct, Offset: off, Hint: hint}
	}
	// placeholder copies {{…}} starting at i and returns the index after
	// "}}".
	placeholder := func(i int) (int, error) {
		closeAt := strings.Index(s[i+2:], "}}")
		if closeAt < 0 {
			return 0, fail("unterminated placeholder", i, "")
		}
		j := i + 2 + closeAt + 2
		if off := controlAt(s[i:j]); off >= 0 {
			return 0, fail("control character", i+off, "")
		}
		word.WriteString(s[i:j])
		inWord = true
		return j, nil
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			end()
			i++
		case c == '\'':
			closeAt := strings.IndexByte(s[i+1:], '\'')
			if closeAt < 0 {
				return nil, fail("unterminated single quote", i, "")
			}
			lit := s[i+1 : i+1+closeAt]
			if p := strings.Index(lit, "{{"); p >= 0 {
				return nil, fail("placeholder inside single quotes", i+1+p, "")
			}
			if off := controlAt(lit); off >= 0 {
				return nil, fail("control character", i+1+off, "")
			}
			word.WriteString(lit)
			inWord, quoted = true, true
			i += closeAt + 2
		case c == '"':
			j := i + 1
			closed := false
			for j < len(s) && !closed {
				d := s[j]
				switch {
				case d == '"':
					closed = true
					j++
				case d == '\\':
					if j+1 < len(s) && (s[j+1] == '"' || s[j+1] == '\\') {
						word.WriteByte(s[j+1])
						j += 2
						continue
					}
					return nil, fail("backslash escape inside double quotes", j, "only \\\" and \\\\ are allowed")
				case d == '$':
					return nil, fail(dollarConstruct(s, j), j, dollarHint(s, j))
				case d == '`':
					return nil, fail("command substitution (backtick)", j, "")
				case d == '{' && strings.HasPrefix(s[j:], "{{"):
					next, err := placeholder(j)
					if err != nil {
						return nil, err
					}
					j = next
				case d < 0x20 || d == 0x7f:
					return nil, fail("control character", j, "")
				default:
					word.WriteByte(d)
					j++
				}
			}
			if !closed {
				return nil, fail("unterminated double quote", i, "")
			}
			inWord, quoted = true, true
			i = j
		case c == '\\':
			if i+1 >= len(s) {
				return nil, fail("backslash at the end", i, "")
			}
			switch n := s[i+1]; n {
			case ' ', '\t', '\'', '"', '\\':
				word.WriteByte(n)
				inWord = true
				i += 2
			default:
				return nil, fail("backslash escape", i, "only blanks, quotes and backslashes may be escaped")
			}
		case c == '{' && strings.HasPrefix(s[i:], "{{"):
			next, err := placeholder(i)
			if err != nil {
				return nil, err
			}
			i = next
		case c == '$':
			return nil, fail(dollarConstruct(s, i), i, dollarHint(s, i))
		case c == '`':
			return nil, fail("command substitution (backtick)", i, "")
		case c == ';':
			return nil, fail("command separator ;", i, "")
		case c == '|':
			return nil, fail("pipe |", i, "")
		case c == '&':
			return nil, fail("operator &", i, "")
		case c == '<' || c == '>':
			return nil, fail("redirection "+string(c), i, "")
		case c == '(' || c == ')':
			return nil, fail("subshell "+string(c), i, "")
		case c == '\n' || c == '\r':
			return nil, fail("newline", i, "")
		case c < 0x20 || c == 0x7f:
			return nil, fail("control character", i, "")
		case c == '#' && !inWord:
			return nil, fail("comment #", i, "")
		case c == '*' || c == '?' || c == '[':
			return nil, fail("globbing "+string(c), i, "")
		case c == '~' && !inWord:
			return nil, fail("tilde expansion ~", i, "")
		case c == '{' || c == '}':
			return nil, fail("brace expansion "+string(c), i, "")
		default:
			word.WriteByte(c)
			inWord = true
			i++
		}
	}
	end()
	if len(words) == 0 {
		return nil, ErrEmptyStartup
	}
	return words, nil
}

func controlAt(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return i
		}
	}
	return -1
}

func dollarConstruct(s string, i int) string {
	switch {
	case strings.HasPrefix(s[i:], "$("):
		return "command substitution $("
	case strings.HasPrefix(s[i:], "${"):
		return "parameter expansion ${"
	default:
		return "parameter expansion $"
	}
}

func dollarHint(s string, i int) string {
	if strings.HasPrefix(s[i:], "$(") {
		return ""
	}
	return "use {{NAME}}"
}
