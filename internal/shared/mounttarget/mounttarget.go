// Package mounttarget is the rule for the target of an admin mount: the path in
// the container of a server at which a directory of the host appears (SPEC-0017
// D6). The daemon applies it at every start itself, whatever the panel sent
// (T-P04), to the target as configured and to the place where the image puts
// it. The panel still has a rule of its own for what an admin may enter; the
// package is shared so that it can use this one.
package mounttarget

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bounds of a mount path (SPEC-0011 D47(5)).
const (
	MaxPathBytes    = 4096
	MaxSegmentBytes = 255
)

// DataDir is the data directory of a server in its container. A target below
// it needs the consent of the node's operator (InDataDir).
const DataDir = "/home/container"

var (
	// deniedTrees are refused with everything below them: the kernel's file
	// systems, the tmpfs at /tmp and the files that the daemon or Docker mounts.
	deniedTrees = []string{"/proc", "/sys", "/dev", "/tmp",
		"/etc/passwd", "/etc/group", "/etc/machine-id", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf"}
	// deniedTargets are refused themselves: they contain such a file or the
	// data directory, or are that directory. / is no valid path at all.
	deniedTargets = []string{"/etc", "/home", DataDir}
)

// ValidPath reports whether p is an absolute, normalized UTF-8 path: no empty,
// "." or ".." segment, no trailing slash, no control character (C0, DEL, C1),
// every segment and the whole path within their bounds. It holds for the
// source of a mount too. A path in any other spelling is refused, never
// cleaned.
func ValidPath(p string) bool {
	if len(p) < 2 || len(p) > MaxPathBytes || p[0] != '/' || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) {
		return false
	}
	for segment := range strings.SplitSeq(p[1:], "/") {
		if segment == "" || segment == "." || segment == ".." || len(segment) > MaxSegmentBytes {
			return false
		}
	}
	return true
}

// Valid reports whether p may be the target of a mount. A target below DataDir
// is valid here; whether a node accepts it is the decision of its operator.
func Valid(p string) bool {
	return ValidPath(p) && !slices.Contains(deniedTargets, p) &&
		!slices.ContainsFunc(deniedTrees, func(tree string) bool { return p == tree || below(p, tree) })
}

// InDataDir reports whether the valid target p lies below DataDir.
func InDataDir(p string) bool { return below(p, DataDir) }

// Reserved returns the paths at which the daemon, Docker and the kernel mount
// something themselves. If the image leads one of them somewhere else, that
// place is as closed to a mount as the path itself.
func Reserved() []string { return append([]string{DataDir}, deniedTrees...) }

// Overlap reports whether two valid targets are equal or one lies below the
// other. No two mounts of a server may overlap.
func Overlap(a, b string) bool { return a == b || below(a, b) || below(b, a) }

func below(p, dir string) bool { return strings.HasPrefix(p, dir+"/") }
