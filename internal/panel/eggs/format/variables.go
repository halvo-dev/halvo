package format

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"unicode/utf8"
)

// Value errors (§ Variable semantics); all map to validation_failed.
var (
	ErrValueInvalid  = errors.New("format: value is not valid UTF-8, too long or has a control character")
	ErrValueRequired = errors.New("format: the variable is required")
	ErrValueRule     = errors.New("format: the value violates the variable's rules")
)

var canonicalInteger = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

// ValidValueText is D19: ≤ 4 KiB of valid UTF-8 without control
// characters (U+0000–U+001F, U+007F).
func ValidValueText(s string) bool {
	if len(s) > MaxValueBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// CheckValue checks a variable value per § Variable semantics. Patterns are
// RE2 and matched unanchored (they compiled at validation). The work of one
// pattern is at most MaxPatternProgram times the length of the value, which is
// at most MaxValueBytes.
func CheckValue(r Rules, value string) error {
	return checkValue(r, value, func(pattern string) (bool, error) { return regexp.MatchString(pattern, value) })
}

func checkValue(r Rules, value string, matches func(pattern string) (bool, error)) error {
	if !ValidValueText(value) {
		return ErrValueInvalid
	}
	if value == "" {
		if r.Required {
			return ErrValueRequired
		}
		return nil // no other rule is checked for an empty optional value
	}
	switch r.Type {
	case "string":
		n := int64(utf8.RuneCountInString(value))
		if (r.MinLength != nil && n < *r.MinLength) || (r.MaxLength != nil && n > *r.MaxLength) {
			return ErrValueRule
		}
		for _, p := range r.Patterns {
			if ok, err := matches(p); err != nil || !ok {
				return ErrValueRule
			}
		}
	case "integer":
		if !canonicalInteger.MatchString(value) {
			return ErrValueRule
		}
		i, err := strconv.ParseInt(value, 10, 64)
		if err != nil || i > MaxSafeInteger || i < -MaxSafeInteger {
			return ErrValueRule
		}
		if (r.Minimum != nil && i < *r.Minimum) || (r.Maximum != nil && i > *r.Maximum) {
			return ErrValueRule
		}
	case "boolean":
		if (r.TrueValue == nil || value != *r.TrueValue) && (r.FalseValue == nil || value != *r.FalseValue) {
			return ErrValueRule
		}
	case "enum":
		if !slices.Contains(r.Values, value) {
			return ErrValueRule
		}
	default:
		return ErrValueRule
	}
	return nil
}

// EffectiveValue is the value a server stores for v: the given one, or the
// default when none is given (§ Variable semantics, "value missing").
func EffectiveValue(v Variable, given *string) string {
	if given != nil {
		return *given
	}
	return v.Default
}
