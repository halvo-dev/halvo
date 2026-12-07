// Package envfile is the one bounded parser of Halvo's operator env files
// (/etc/halvo/halvo.env, /etc/halvo/halvod.env; SPEC-0014 D52, SPEC-0012
// D42) and the file checks and secret indirection around them (SPEC-0014
// D5, D43; S-07, S-13).
//
// The grammar is a strict subset of what systemd's EnvironmentFile= reads:
// every file this package accepts means the same to systemd and to Halvo.
// Anything systemd would interpret (expansion, escapes, line continuations,
// unquoted whitespace) is refused instead of guessed.
package envfile

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of one env file (D52, S-07).
const (
	MaxBytes      = 16 << 10
	MaxKeys       = 64
	MaxValueBytes = 4096
)

// ErrInvalid matches every refusal of Parse and ReadFile.
var ErrInvalid = errors.New("envfile: invalid env file")

var keyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// Error is a refusal of one line. It names the line and, once the key is
// known, the key; never the value, which may be a mistakenly placed secret
// (S-13).
type Error struct {
	Line   int
	Key    string
	Reason string
}

func (e *Error) Error() string {
	switch {
	case e.Key != "":
		return fmt.Sprintf("envfile: line %d (%s): %s", e.Line, e.Key, e.Reason)
	case e.Line > 0:
		return fmt.Sprintf("envfile: line %d: %s", e.Line, e.Reason)
	default:
		return "envfile: " + e.Reason
	}
}

// Is makes every *Error match ErrInvalid.
func (e *Error) Is(target error) bool { return target == ErrInvalid }

// Entry is one assignment, in file order.
type Entry struct {
	Key   string
	Value string
	Line  int
}

// Parse parses a KEY=VALUE file: at most MaxBytes and MaxKeys, UTF-8
// without NUL, one assignment per line (LF or CRLF), keys
// [A-Z][A-Z0-9_]{0,63} at the start of the line, blank lines and lines
// starting with # ignored (a ; comment, which systemd also knows, and a
// comment ending in a backslash are refused). No line holds a control
// character other than tab (a CR only as the CRLF line end) or a byte order
// mark. A value is bare (no whitespace, no quotes) or
// wrapped in exactly one pair of matching single or double quotes with no
// quote inside; it is at most MaxValueBytes and holds no control
// character, no $ (expansion), no backslash (escapes, continuations) and no
// backtick. A duplicate key is refused.
func Parse(data []byte) ([]Entry, error) {
	if len(data) > MaxBytes {
		return nil, &Error{Reason: fmt.Sprintf("larger than %d bytes", MaxBytes)}
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, &Error{Reason: "not UTF-8 text"}
	}
	var out []Entry
	seen := map[string]bool{}
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		n := i + 1
		if i < len(lines)-1 {
			line = strings.TrimSuffix(line, "\r") // CRLF; a CR at the end of the file is refused below
		}
		// Every line, comments and blank lines included: systemd ends a
		// line at a lone CR too, so a CR inside a comment would start an
		// assignment only systemd sees (review M1).
		if reason := badCharacter(line, n); reason != "" {
			key, _, _ := strings.Cut(line, "=")
			if !keyPattern.MatchString(key) {
				key = ""
			}
			return nil, &Error{Line: n, Key: key, Reason: reason}
		}
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, ";") {
			// systemd before 254 continues a comment ending in a
			// backslash onto the next line.
			if strings.HasSuffix(trim, "\\") {
				return nil, &Error{Line: n, Reason: "comment ends in a backslash"}
			}
			if strings.HasPrefix(trim, ";") {
				return nil, &Error{Line: n, Reason: "not KEY=VALUE (comments start with #)"}
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || !keyPattern.MatchString(key) {
			return nil, &Error{Line: n, Reason: "not KEY=VALUE (keys are upper snake case at the start of the line, no export)"}
		}
		if seen[key] {
			return nil, &Error{Line: n, Key: key, Reason: "duplicate key"}
		}
		if len(out) == MaxKeys {
			return nil, &Error{Line: n, Key: key, Reason: fmt.Sprintf("more than %d keys", MaxKeys)}
		}
		v, err := parseValue(value)
		if err != nil {
			return nil, &Error{Line: n, Key: key, Reason: err.Error()}
		}
		seen[key] = true
		out = append(out, Entry{Key: key, Value: v, Line: n})
	}
	return out, nil
}

// badCharacter reports a character Parse refuses anywhere in a line: a
// control character other than tab (CR inside a line, C0, DEL, C1) and a
// byte order mark.
func badCharacter(line string, n int) string {
	for _, r := range line {
		switch {
		case r == '\t':
		case r == '\r':
			return "control character (carriage return inside a line)"
		case unicode.IsControl(r):
			return "control character"
		case r == '\uFEFF':
			if n == 1 {
				return "byte order mark (save the file as UTF-8 without BOM)"
			}
			return "byte order mark inside the file"
		}
	}
	return ""
}

func parseValue(v string) (string, error) {
	if len(v) > MaxValueBytes+2 {
		return "", fmt.Errorf("value longer than %d bytes", MaxValueBytes)
	}
	for _, r := range v {
		switch {
		case r < 0x20 && r != '\t' || r == 0x7f:
			return "", errors.New("control character in the value")
		case r == '$':
			return "", errors.New("$ in the value (no expansion)")
		case r == '\\':
			return "", errors.New("backslash in the value (no escapes)")
		case r == '`':
			return "", errors.New("backtick in the value")
		}
	}
	inner := v
	if len(v) >= 1 && (v[0] == '"' || v[0] == '\'') {
		q := v[0]
		if len(v) < 2 || v[len(v)-1] != q {
			return "", errors.New("unterminated quote")
		}
		inner = v[1 : len(v)-1]
		if strings.ContainsAny(inner, `"'`) {
			return "", errors.New("quote inside a quoted value")
		}
	} else {
		if strings.ContainsAny(v, `"'`) {
			return "", errors.New("quote inside a bare value")
		}
		if strings.ContainsAny(v, " \t") {
			return "", errors.New("whitespace in a bare value (quote it)")
		}
	}
	if len(inner) > MaxValueBytes {
		return "", fmt.Errorf("value longer than %d bytes", MaxValueBytes)
	}
	return inner, nil
}
