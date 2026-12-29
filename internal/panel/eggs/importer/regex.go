package importer

import (
	"errors"
	"strings"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/shared/units"
)

// MaxPatternBytes bounds a translated pattern (§ Regex translation).
const MaxPatternBytes = 1024

// RegexError names why a PCRE pattern cannot be translated.
type RegexError struct{ Reason string }

func (e *RegexError) Error() string { return "untranslatable regex: " + e.Reason }

func untranslatable(reason string) error { return &RegexError{Reason: reason} }

var closers = map[byte]byte{'(': ')', '[': ']', '{': '}', '<': '>'}

// splitDelimited reads a delimited PCRE literal /p/flags: the delimiter is
// the first character (non-alphanumeric, no backslash or blank); the
// closer is the same character or the matching bracket; a backslash
// escapes the delimiter. It returns the pattern, the flags and the length
// consumed (pattern and delimiters, without the flags).
func splitDelimited(s string) (pattern string, rest string, err error) {
	if s == "" {
		return "", "", untranslatable("empty pattern")
	}
	open := s[0]
	if isAlnum(open) || open == '\\' || open == ' ' || open == '\t' {
		return "", "", untranslatable("invalid delimiter")
	}
	closer := open
	if c, ok := closers[open]; ok {
		closer = c
	}
	depth := 0
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			i++
		case closer != open && s[i] == open:
			depth++
		case s[i] == closer:
			if depth > 0 {
				depth--
				continue
			}
			return s[1:i], s[i+1:], nil
		}
	}
	return "", "", untranslatable("missing closing delimiter")
}

func isAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// tooCostly is why a pattern beyond format.MaxPatternCost is dropped.
const tooCostly = "too complex, or too much together with the other patterns of the egg"

// TranslateRegex translates a delimited PCRE pattern (/p/flags) into an RE2
// pattern that compiles with Go regexp and is at most 1 KiB.
func TranslateRegex(src string) (string, error) { return translateRegex(src, &format.Patterns{}) }

// translateRegex is TranslateRegex for one of the patterns of an egg.
func translateRegex(src string, patterns *format.Patterns) (string, error) {
	body, flags, err := splitDelimited(src)
	if err != nil {
		return "", err
	}
	// An escaped delimiter (\/) stays escaped: RE2 accepts an escaped
	// punctuation character as that literal character.
	prefix := ""
	for _, f := range flags {
		switch f {
		case 'i', 'm', 's':
			if !strings.ContainsRune(prefix, f) {
				prefix += string(f)
			}
		case 'u':
		default:
			return "", untranslatable("flag " + string(f))
		}
	}
	if err := checkPCRE(body); err != nil {
		return "", err
	}
	out := body
	if prefix != "" {
		out = "(?" + prefix + ")" + body
	}
	if len(out) > MaxPatternBytes {
		return "", untranslatable("longer than " + units.Bound(MaxPatternBytes))
	}
	switch err := patterns.Check(out); {
	case errors.Is(err, format.ErrPatternCost):
		return "", untranslatable(tooCostly)
	case err != nil:
		return "", untranslatable("does not compile as RE2")
	}
	return out, nil
}

var errPossessive = untranslatable("possessive quantifier")

// checkPCRE rejects the PCRE constructs RE2 has no equivalent for:
// lookarounds, backreferences, atomic groups, possessive quantifiers,
// recursion, conditionals, \G, \K, \Z, callouts and (?x).
func checkPCRE(p string) error {
	inClass := false
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c == '\\' {
			if i+1 >= len(p) {
				return untranslatable("trailing backslash")
			}
			n := p[i+1]
			if !inClass {
				switch {
				case n >= '1' && n <= '9':
					return untranslatable("backreference")
				case n == 'k' || n == 'g':
					return untranslatable("backreference")
				case n == 'G' || n == 'K' || n == 'Z':
					return untranslatable(`\` + string(n))
				}
			}
			i++
			continue
		}
		if inClass {
			if c == ']' {
				inClass = false
			}
			continue
		}
		switch c {
		case '[':
			inClass = true
			// A ] right after [ or [^ is literal.
			if i+1 < len(p) && p[i+1] == '^' {
				i++
			}
			if i+1 < len(p) && p[i+1] == ']' {
				i++
			}
		case '(':
			if i+1 < len(p) && p[i+1] == '?' {
				if err := checkGroup(p[i+2:]); err != nil {
					return err
				}
			}
			if i+1 < len(p) && p[i+1] == '*' {
				return untranslatable("verb")
			}
		case '*', '+', '?', '}':
			if i+1 < len(p) && p[i+1] == '+' {
				return errPossessive
			}
		}
	}
	return nil
}

func checkGroup(g string) error {
	switch {
	case strings.HasPrefix(g, "="), strings.HasPrefix(g, "!"), strings.HasPrefix(g, "<="), strings.HasPrefix(g, "<!"):
		return untranslatable("lookaround")
	case strings.HasPrefix(g, ">"):
		return untranslatable("atomic group")
	case strings.HasPrefix(g, "("):
		return untranslatable("conditional")
	case strings.HasPrefix(g, "R"), strings.HasPrefix(g, "&"), strings.HasPrefix(g, "P>"),
		len(g) > 0 && (g[0] >= '0' && g[0] <= '9' || g[0] == '+' || g[0] == '-' && len(g) > 1 && g[1] >= '0' && g[1] <= '9'):
		return untranslatable("recursion")
	case strings.HasPrefix(g, "C"):
		return untranslatable("callout")
	case strings.HasPrefix(g, "P="):
		return untranslatable("backreference")
	case strings.HasPrefix(g, "|"):
		return untranslatable("branch reset")
	case strings.HasPrefix(g, "#"):
		return untranslatable("comment")
	}
	// Inline flags (?imsx-imsx) or (?flags:...): x is not supported.
	for i := 0; i < len(g); i++ {
		switch g[i] {
		case ')', ':':
			return nil
		case 'x', 'X', 'J', 'U', 'n':
			return untranslatable("flag (?" + string(g[i]) + ")")
		}
		if !strings.ContainsRune("imsx-^", rune(g[i])) && g[i] != 'P' && g[i] != '<' && g[i] != '\'' {
			return nil
		}
		if g[i] == 'P' || g[i] == '<' || g[i] == '\'' {
			return nil // named group
		}
	}
	return nil
}
