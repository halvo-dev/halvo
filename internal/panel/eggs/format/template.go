package format

import (
	"regexp"
	"strings"

	"github.com/halvo/halvo/gen/egg"
)

var keyPattern = regexp.MustCompile(egg.KeyPattern)

// allowedKeys is the allowlist of full keys; var. is a prefix entry.
var allowedKeys, varPrefix = func() (map[string]bool, string) {
	full := map[string]bool{}
	prefix := ""
	for _, k := range egg.Keys() {
		if k.Prefix {
			prefix = k.Name
			continue
		}
		full[k.Name] = true
	}
	return full, prefix
}()

// Placeholders scans t left to right with the grammar of
// contracts/egg/template.yaml and returns the keys of its placeholders, or
// the class of its first defect. It never evaluates anything.
//
// declared reports whether a variable NAME is declared; nil declares none.
func Placeholders(t string, declared func(string) bool) ([]string, egg.ErrorKind) {
	if len(t) > egg.MaxTemplateBytes {
		return nil, egg.ErrorTooLong
	}
	var keys []string
	rest := t
	for {
		open := strings.Index(rest, egg.PlaceholderOpen)
		if open < 0 {
			return keys, ""
		}
		rest = rest[open+len(egg.PlaceholderOpen):]
		end := strings.Index(rest, egg.PlaceholderClose)
		if end < 0 {
			return nil, egg.ErrorSyntax // unterminated
		}
		key := rest[:end]
		rest = rest[end+len(egg.PlaceholderClose):]
		switch {
		case key == "":
			return nil, egg.ErrorSyntax // empty
		case strings.Contains(key, egg.PlaceholderOpen):
			return nil, egg.ErrorSyntax // nested
		case !keyPattern.MatchString(key):
			return nil, egg.ErrorUnknownKey
		}
		if name, isVar := strings.CutPrefix(key, varPrefix); isVar {
			if declared == nil || !declared(name) {
				return nil, egg.ErrorUndeclaredVariable
			}
		} else if !allowedKeys[key] {
			return nil, egg.ErrorUnknownKey
		}
		keys = append(keys, key)
		if len(keys) > egg.MaxPlaceholdersPerTemplate {
			return nil, egg.ErrorTooLong
		}
	}
}

// ValidTemplate reports whether t is a valid template for the declared
// variables.
func ValidTemplate(t string, declared func(string) bool) bool {
	_, kind := Placeholders(t, declared)
	return kind == ""
}

// HasPlaceholderOpen reports whether s contains "{{" (literal fields must
// not, D3).
func HasPlaceholderOpen(s string) bool { return strings.Contains(s, egg.PlaceholderOpen) }
