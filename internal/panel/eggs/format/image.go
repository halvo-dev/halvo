package format

import (
	"regexp"
	"strings"
)

// Image references (§ Egg validation rules, rule 7):
// [registry/]path(:tag)?(@sha256:<64 hex>)? with a tag or a digest. The
// registry is host[:port], recognized as a first component with "." or
// ":" or "localhost"; path components are
// [a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*; the tag is
// [A-Za-z0-9_][A-Za-z0-9_.-]{0,127}.
var (
	pathComponent = regexp.MustCompile(`^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*$`)
	tagPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	hostPattern   = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)(\.([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?))*(:[0-9]{1,5})?$`)
)

// ValidImageRef reports whether ref follows rule 7.
func ValidImageRef(ref string) bool {
	if ref == "" || len(ref) > MaxImageRefBytes {
		return false
	}
	name, digest, hasDigest := strings.Cut(ref, "@")
	if hasDigest && !digestPattern.MatchString(digest) {
		return false
	}
	// The tag is after the last ":" that follows the last "/".
	tag := ""
	hasTag := false
	slash := strings.LastIndexByte(name, '/')
	if colon := strings.LastIndexByte(name, ':'); colon > slash {
		tag, name, hasTag = name[colon+1:], name[:colon], true
	}
	if hasTag && !tagPattern.MatchString(tag) {
		return false
	}
	if !hasTag && !hasDigest {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 1 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		if !hostPattern.MatchString(parts[0]) {
			return false
		}
		parts = parts[1:]
	}
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		if !pathComponent.MatchString(p) {
			return false
		}
	}
	return true
}
