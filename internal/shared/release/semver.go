package release

import (
	"strconv"
	"strings"
)

// maxVersionBytes bounds a version string.
const maxVersionBytes = 64

// Version is a parsed Semantic Versioning 2.0.0 version without build
// metadata. One leading "v" is accepted (Git tags and internal/shared/version
// use it) and ignored for comparison.
type Version struct {
	major, minor, patch uint64
	pre                 []string
}

// ParseVersion parses MAJOR.MINOR.PATCH[-PRERELEASE] with an optional
// leading "v". Build metadata ("+…") is refused so that equal precedence
// means equal versions.
func ParseVersion(s string) (Version, error) {
	var v Version
	if len(s) == 0 || len(s) > maxVersionBytes {
		return v, malformed("version has a bad length")
	}
	s = strings.TrimPrefix(s, "v")
	if strings.ContainsRune(s, '+') {
		return v, malformed("version must not carry build metadata")
	}
	core, pre, hasPre := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return v, malformed("version must be MAJOR.MINOR.PATCH")
	}
	nums := [3]*uint64{&v.major, &v.minor, &v.patch}
	for i, p := range parts {
		n, ok := numericIdent(p)
		if !ok {
			return v, malformed("version component %d is not a number without leading zeros", i)
		}
		*nums[i] = n
	}
	if hasPre {
		ids := strings.Split(pre, ".")
		for _, id := range ids {
			if !validPreIdent(id) {
				return v, malformed("invalid pre-release identifier")
			}
		}
		v.pre = ids
	}
	return v, nil
}

// String returns the canonical form without the "v" prefix.
func (v Version) String() string {
	s := strconv.FormatUint(v.major, 10) + "." + strconv.FormatUint(v.minor, 10) + "." + strconv.FormatUint(v.patch, 10)
	if len(v.pre) > 0 {
		s += "-" + strings.Join(v.pre, ".")
	}
	return s
}

// Compare returns -1, 0 or +1 by SemVer precedence.
func (v Version) Compare(w Version) int {
	for _, c := range [3][2]uint64{{v.major, w.major}, {v.minor, w.minor}, {v.patch, w.patch}} {
		if c[0] != c[1] {
			if c[0] < c[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(v.pre) == 0 && len(w.pre) == 0:
		return 0
	case len(v.pre) == 0:
		return 1
	case len(w.pre) == 0:
		return -1
	}
	for i := 0; i < len(v.pre) && i < len(w.pre); i++ {
		if c := comparePreIdent(v.pre[i], w.pre[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(v.pre) < len(w.pre):
		return -1
	case len(v.pre) > len(w.pre):
		return 1
	}
	return 0
}

func comparePreIdent(a, b string) int {
	an, aNum := numericIdent(a)
	bn, bNum := numericIdent(b)
	switch {
	case aNum && bNum:
		switch {
		case an < bn:
			return -1
		case an > bn:
			return 1
		}
		return 0
	case aNum:
		return -1
	case bNum:
		return 1
	}
	return strings.Compare(a, b)
}

// numericIdent parses a non-empty decimal number without leading zeros.
func numericIdent(s string) (uint64, bool) {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

func validPreIdent(s string) bool {
	if s == "" {
		return false
	}
	digits := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case '0' <= c && c <= '9':
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', c == '-':
			digits = false
		default:
			return false
		}
	}
	if digits {
		_, ok := numericIdent(s)
		return ok
	}
	return true
}
