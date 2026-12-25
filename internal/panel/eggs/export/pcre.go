package export

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

// PCRE2 10.43 also reads {,n} and blanks inside the braces as a quantifier;
// RE2 reads those as literal text.
var (
	pcreQuantifier = regexp.MustCompile(`^\{[ \t]*(\d+[ \t]*(,[ \t]*\d*[ \t]*)?|,[ \t]*\d+[ \t]*)\}`)
	re2Quantifier  = regexp.MustCompile(`^\{\d+(,\d*)?\}`)
)

// pcreSyntax scans a valid RE2 pattern. asciiOnly: it uses \w, \d, \s, \b or
// one of their opposites. differs: it holds syntax PCRE reads differently,
// which is \v (any vertical space there), {,n}, and [. [= [: in a class.
func pcreSyntax(p string) (asciiOnly, differs bool) {
	inClass := false
	for i := 0; i < len(p); i++ {
		next := ""
		if i+1 < len(p) {
			next = p[i+1 : i+2]
		}
		switch c := p[i]; {
		case c == '\\' && next == "Q" && !inClass:
			end := strings.Index(p[i:], `\E`)
			if end < 0 {
				return asciiOnly, differs
			}
			i += end + 1
		case c == '\\':
			asciiOnly = asciiOnly || (next != "" && strings.Contains("wWdDsSbB", next))
			differs = differs || next == "v"
			i++
		case inClass:
			differs = differs || (c == '[' && next != "" && strings.Contains(".=:", next))
			inClass = c != ']'
		case c == '[':
			inClass = true
			// A ] right after [ or [^ is literal.
			if next == "^" {
				i++
			}
			if strings.HasPrefix(p[i+1:], "]") {
				i++
			}
		case c == '{':
			differs = differs || (pcreQuantifier.MatchString(p[i:]) && !re2Quantifier.MatchString(p[i:]))
		}
	}
	return asciiOnly, differs
}

// bytewise reports whether p accepts the same UTF-8 texts when it is matched
// byte by byte. That holds if everything that matches non-ASCII characters
// matches all of them and is repeated freely (.*, \S*), because then the
// bytes of one character can always go to the same repetition. One + is
// fine too; two could share one character, and so could a \B.
//
// The two non-ASCII letters that (?i) folds to k and s are not counted:
// without u they are refused, and no real value has them.
func bytewise(p string) bool {
	re, err := syntax.Parse(p, syntax.Perl)
	if err != nil {
		return false
	}
	ok, plus, inner := true, 0, false
	var walk func(re *syntax.Regexp, nested bool)
	walk = func(re *syntax.Regexp, nested bool) {
		switch re.Op {
		case syntax.OpStar, syntax.OpPlus, syntax.OpRepeat:
			sub := re.Sub[0]
			for sub.Op == syntax.OpCapture {
				sub = sub.Sub[0]
			}
			if _, all := nonASCII(sub); !all {
				nested = true
				break
			}
			lo, hi := re.Min, re.Max
			switch re.Op {
			case syntax.OpStar:
				lo, hi = 0, -1
			case syntax.OpPlus:
				lo, hi = 1, -1
			}
			if lo == 1 {
				plus++
			}
			ok = ok && hi == -1 && (lo == 0 || (lo == 1 && !nested))
			return
		case syntax.OpNoWordBoundary:
			inner = true
		}
		if some, _ := nonASCII(re); some {
			ok = false
		}
		for _, sub := range re.Sub {
			walk(sub, nested)
		}
	}
	walk(re, false)
	return ok && plus <= 1 && !inner
}

// nonASCII reports whether a node itself matches some, and whether it
// matches all, non-ASCII characters.
func nonASCII(re *syntax.Regexp) (some, all bool) {
	switch re.Op {
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true, true
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			some = some || r >= utf8.RuneSelf
		}
	case syntax.OpCharClass:
		for i := 0; i+1 < len(re.Rune); i += 2 {
			lo, hi := re.Rune[i], re.Rune[i+1]
			if hi < utf8.RuneSelf || (lo == hi && (lo == 'ſ' || lo == '\u212a')) {
				continue
			}
			some, all = true, lo <= utf8.RuneSelf && hi == utf8.MaxRune
		}
	}
	return some, all
}

// needsUTF: PCRE compiles a code point above FF only with the flag u.
var needsUTF = regexp.MustCompile(`\\x\{0*[0-9A-Fa-f]{3,}\}`)
