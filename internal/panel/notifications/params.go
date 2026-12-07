// Package notifications holds the in-app notifications and banners of the
// panel (SPEC-0013 D13, D14, D30, D31(2); P-UI-16; TASK-0123).
//
// A notification stores its kind, its catalog parameters and a relative
// SPA link, never rendered text (the client renders the kind's catalog
// text in its language); one row per recipient. Catalog events reach it
// through the Recorder's outbox (activity.RegisterOutbox, SPEC-0008 D57),
// system states through direct calls of the periodic evaluator. Server
// and node kinds are re-filtered by the reader's current access on every
// read and deleted with their server or node.
package notifications

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Bounds of NotificationParams (SPEC-0013 D30(3)) and the per-user list
// (D13).
const (
	MaxParams         = 16
	MaxParamBytes     = 256
	MaxParamsBytes    = 2048
	MaxPerUser        = 500
	MaxLinkBytes      = 512
	RetentionDays     = 90
	MaxPage           = 100
	DefaultPage       = 50
	MaxReadIDs        = 100
	ReadBodyLimit     = 8 << 10
	BannersBodyLimit  = 64 << 10
	MaxAdminBanners   = 10
	MaxBannerRunes    = 500
	MaxGuardBanners   = 16
	MaxListedBanners  = 32
	MaxDismissalBytes = 80
)

var paramKey = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// truncateUTF8 cuts s to at most n bytes at the last complete code point
// (no marker, as SPEC-0008 D65).
func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// paramsJSONLen is the length of params as stored JSON.
func paramsJSONLen(p map[string]string) int {
	b, err := json.Marshal(p)
	if err != nil {
		return 0
	}
	return len(b)
}

// BoundParams applies the D30(3) bounds and never refuses: keys that are
// not placeholder names are dropped, at most 16 keys are kept (in key
// order), control characters are replaced by spaces and invalid UTF-8 is
// repaired, every value is cut to 256 bytes at the last complete code
// point, and while the object exceeds 2 KiB as JSON the longest value
// (ties in key order) is cut down to the remaining budget.
func BoundParams(in map[string]string) map[string]string {
	keys := make([]string, 0, len(in))
	for k := range in {
		if paramKey.MatchString(k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	if len(keys) > MaxParams {
		keys = keys[:MaxParams]
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		v := strings.ToValidUTF8(in[k], "�")
		v = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return ' '
			}
			return r
		}, v)
		out[k] = truncateUTF8(v, MaxParamBytes)
	}
	for {
		over := paramsJSONLen(out) - MaxParamsBytes
		if over <= 0 {
			return out
		}
		longest := ""
		for _, k := range keys {
			if len(out[k]) > len(out[longest]) || longest == "" {
				longest = k
			}
		}
		if longest == "" || out[longest] == "" {
			return out // only keys left; 16 keys of 32 bytes always fit
		}
		cut := max(len(out[longest])-over, 0)
		next := truncateUTF8(out[longest], cut)
		if next == out[longest] {
			next = truncateUTF8(next, len(next)-1)
		}
		out[longest] = next
	}
}

var spaLink = regexp.MustCompile(`^/([A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*)?$`)

// ValidLink reports whether link is a SpaLink (SPEC-0009 D80, SPEC-0013
// D30(3)): a relative SPA path without scheme, host, query, fragment or
// dot segment, so it never carries a token.
func ValidLink(link string) bool {
	if link == "" || len(link) > MaxLinkBytes || !spaLink.MatchString(link) {
		return false
	}
	for seg := range strings.SplitSeq(link[1:], "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}
