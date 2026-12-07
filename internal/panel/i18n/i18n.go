// Package i18n is the panel's locale choice (SPEC-0013 D15, D16): the
// supported locales and the precedence account language → stored choice →
// Accept-Language → app.default_locale → "en". The stored choice lives in
// the browser (TASK-0125), so the panel itself resolves mails by recipient
// (account language, then the instance default) and a signed-out page load
// by Accept-Language, then the instance default.
//
// Accept-Language is parsed here, bounded, without golang.org/x/text: only
// the primary language subtag decides, since the panel ships one catalog
// per language (de-AT and de-CH read as de).
package i18n

import (
	"strconv"
	"strings"
)

// Default is the fallback locale when nothing else matches.
const Default = "en"

// Supported are the shipped locales in catalog order.
var Supported = []string{"en", "de"}

// Bounds of the Accept-Language parser (S-07): at most MaxHeaderBytes of
// the header and MaxRanges language ranges are read; the rest is ignored.
const (
	MaxHeaderBytes = 1024
	MaxRanges      = 32
)

// Normalize returns the supported locale of a language tag ("de-DE" is
// "de", "EN" is "en"); ok is false for an unsupported or malformed tag.
func Normalize(tag string) (string, bool) {
	primary, _, _ := strings.Cut(strings.TrimSpace(tag), "-")
	primary, _, _ = strings.Cut(primary, "_")
	if len(primary) < 2 || len(primary) > 8 {
		return "", false
	}
	primary = strings.ToLower(primary)
	for _, l := range Supported {
		if l == primary {
			return l, true
		}
	}
	return "", false
}

// Resolve returns the first candidate that is a supported locale, else
// Default. Callers pass the candidates in D16 order: account language,
// stored choice, the Accept-Language match, app.default_locale.
func Resolve(candidates ...string) string {
	for _, c := range candidates {
		if l, ok := Normalize(c); ok {
			return l
		}
	}
	return Default
}

// FromAcceptLanguage returns the supported locale the header prefers most
// (highest q, the earlier range on a tie), or "" when it names none. A
// wildcard or a range with q=0 never selects a locale; a malformed range
// is skipped.
func FromAcceptLanguage(header string) string {
	if len(header) > MaxHeaderBytes {
		// A range cut by the bound is incomplete and dropped; one that
		// ends exactly at the bound is kept.
		cut := header[MaxHeaderBytes] != ','
		header = header[:MaxHeaderBytes]
		if cut {
			i := strings.LastIndexByte(header, ',')
			if i < 0 {
				return ""
			}
			header = header[:i]
		}
	}
	best, bestQ := "", 0
	for i, part := range strings.SplitN(header, ",", MaxRanges+1) {
		if i == MaxRanges {
			break
		}
		tag, params, _ := strings.Cut(part, ";")
		tag = strings.TrimSpace(tag)
		if tag == "" || tag == "*" || !validRange(tag) {
			continue
		}
		q, ok := quality(params)
		if !ok || q == 0 {
			continue
		}
		l, ok := Normalize(tag)
		if ok && q > bestQ {
			best, bestQ = l, q
		}
	}
	return best
}

// validRange accepts 1*8ALPHA *("-" 1*8alphanum) (RFC 4647 basic range).
func validRange(tag string) bool {
	for i, sub := range strings.Split(tag, "-") {
		if len(sub) == 0 || len(sub) > 8 {
			return false
		}
		for _, r := range sub {
			alpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
			digit := r >= '0' && r <= '9'
			if !alpha && (!digit || i == 0) {
				return false
			}
		}
	}
	return true
}

// quality parses the weight of a range in thousandths (RFC 9110 §12.4.2);
// no q parameter is 1000. ok is false for a malformed or repeated weight.
func quality(params string) (int, bool) {
	q, seen := 1000, false
	for p := range strings.SplitSeq(params, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(p), "=")
		if !found || !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		if seen {
			return 0, false
		}
		seen = true
		value = strings.TrimSpace(value)
		if len(value) == 0 || len(value) > 5 {
			return 0, false
		}
		whole, frac, _ := strings.Cut(value, ".")
		if (whole != "0" && whole != "1") || len(frac) > 3 {
			return 0, false
		}
		for _, r := range frac {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
		n, _ := strconv.Atoi((frac + "000")[:3])
		if whole == "1" {
			if n != 0 {
				return 0, false
			}
			n = 1000
		}
		q = n
	}
	return q, true
}
