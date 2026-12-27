// Package i18n is the panel's locale choice (SPEC-0013 D15, D16): the
// supported locales and the precedence account language → stored choice →
// Accept-Language → app.default_locale → "en". The stored choice lives in
// the browser (TASK-0125), so the panel itself resolves mails by recipient
// (account language, then the instance default) and a signed-out page load
// by Accept-Language, then the instance default.
//
// Accept-Language is parsed here, bounded, without golang.org/x/text: the
// panel ships one catalog per language (de-AT and de-CH read as de), and only
// Portuguese and Chinese have one per region or script.
//
// A locale's files live in the directory named by Directory. The panel's own
// texts are the mail templates; a locale is Supported once it has them.
package i18n

import (
	"embed"
	"io/fs"
	"slices"
	"strconv"
	"strings"
)

//go:embed */mail.*.tmpl
var files embed.FS

// Files holds <directory>/mail.{txt,html}.tmpl of every translated locale.
func Files() fs.FS { return files }

// Default is the fallback locale when nothing else matches.
const Default = "en"

// Locales are the languages of Halvo (ADR-0046 §8) as BCP 47 tags, English
// and German first. The web app has the same list
// (web/app/src/locales/locales.json); a test compares the two.
var Locales = []string{
	"en", "de",
	"ar", "be", "bg", "cs", "da", "el", "es", "fi", "fr", "hu", "id", "it", "ja", "ko", "lt",
	"nl", "no", "pl", "pt", "pt-BR", "ro", "ru", "sk", "sr", "sv", "tr", "uk", "vi", "zh-CN", "zh-TW",
}

// Supported are the Locales whose texts are translated (both mail files
// exist), in the same order.
// Only these are chosen for a mail or a page; everything else ends at Default.
var Supported = supported(files)

func supported(fsys fs.FS) []string {
	var out []string
	for _, l := range Locales {
		found, err := fs.Glob(fsys, Directory(l)+"/mail.*.tmpl")
		if err == nil && len(found) == 2 {
			out = append(out, l)
		}
	}
	return out
}

// Directory names the directory of a locale's files: pt-BR is in pt_BR.
func Directory(locale string) string { return strings.ReplaceAll(locale, "-", "_") }

// Bounds of the Accept-Language parser (S-07): at most MaxHeaderBytes of
// the header and MaxRanges language ranges are read; the rest is ignored.
const (
	MaxHeaderBytes = 1024
	MaxRanges      = 32
)

// Match returns the locale of a language tag, translated or not: "de-AT" is
// "de", "pt_br" is "pt-BR", "nb" is "no" and "zh-Hant-HK" is "zh-TW". ok is
// false for an unknown or malformed tag.
func Match(tag string) (string, bool) {
	matches := match(tag)
	if len(matches) == 0 {
		return "", false
	}
	return matches[0], true
}

// Normalize returns the supported locale of a language tag: the one Match
// finds, or the general one when only that is translated ("pt" for "pt-BR").
func Normalize(tag string) (string, bool) {
	for _, l := range match(tag) {
		if slices.Contains(Supported, l) {
			return l, true
		}
	}
	return "", false
}

// match lists the Locales a tag stands for, the closest first.
func match(tag string) []string {
	subtags := strings.Split(strings.ToLower(strings.ReplaceAll(strings.TrimSpace(tag), "_", "-")), "-")
	primary, rest := subtags[0], subtags[1:]
	switch primary {
	case "pt":
		if slices.Contains(rest, "br") {
			return []string{"pt-BR", "pt"}
		}
	case "zh":
		if slices.Contains(rest, "hant") || !slices.Contains(rest, "hans") &&
			slices.ContainsFunc(rest, func(s string) bool { return s == "tw" || s == "hk" || s == "mo" }) {
			return []string{"zh-TW"}
		}
		return []string{"zh-CN"}
	case "nb", "nn":
		primary = "no"
	}
	if slices.Contains(Locales, primary) {
		return []string{primary}
	}
	return nil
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
