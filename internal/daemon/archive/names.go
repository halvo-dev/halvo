//go:build linux || darwin

package archive

import (
	"crypto/sha256"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// entryName validates an archive entry name (S3) and returns it without its
// directory slash. Names are '/'-separated; exactly one trailing '/' is
// allowed, and only on a directory entry. zipName additionally refuses '\'
// (zip writers on Windows use it as a separator).
func entryName(raw string, isDir, zipName bool) (string, error) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return "", errorf(ErrUnsafeEntry, "name is not valid UTF-8 or contains NUL")
	}
	if zipName && strings.ContainsRune(raw, '\\') {
		return "", errorf(ErrUnsafeEntry, "backslash in a zip name")
	}
	if strings.HasPrefix(raw, "/") {
		return "", errorf(ErrUnsafeEntry, "absolute name")
	}
	if len(raw) >= 2 && raw[1] == ':' && (raw[0]|0x20 >= 'a' && raw[0]|0x20 <= 'z') {
		return "", errorf(ErrUnsafeEntry, "drive letter")
	}
	name := raw
	if strings.HasSuffix(name, "/") {
		if !isDir {
			return "", errorf(ErrUnsafeEntry, "trailing slash on a non-directory")
		}
		name = strings.TrimSuffix(name, "/")
		if strings.HasSuffix(name, "/") {
			return "", errorf(ErrUnsafeEntry, "two trailing slashes")
		}
	}
	if name == "" {
		return "", errorf(ErrUnsafeEntry, "empty name")
	}
	if len(name) > maxNameBytes {
		return "", errorf(ErrLimit, "name longer than %d bytes", maxNameBytes)
	}
	parts := strings.Split(name, "/")
	if len(parts) > maxDepth {
		return "", errorf(ErrLimit, "name deeper than %d components", maxDepth)
	}
	for _, p := range parts {
		switch {
		case p == "", p == ".", p == "..":
			return "", errorf(ErrUnsafeEntry, "empty, . or .. component")
		case len(p) > maxComponentBytes:
			return "", errorf(ErrLimit, "component longer than %d bytes", maxComponentBytes)
		}
	}
	// Finally the fs rules, relative to the staging directory.
	if err := fs.ValidatePath(name); err != nil {
		return "", errorf(ErrUnsafeEntry, "name violates the path rules")
	}
	return name, nil
}

// node kinds in the collision table.
const (
	kindFile uint8 = iota + 1
	kindImplicitDir
	kindExplicitDir
)

// names tracks every created name to detect collisions (S3): the same name
// twice, a file and a directory with the same name, a file used as a parent.
// Keys are SHA-256 prefixes, so memory stays bounded by the entry limit, not
// by name lengths.
type names struct {
	seen  map[[16]byte]uint8
	limit int
}

func newNames(limit int) *names { return &names{seen: make(map[[16]byte]uint8), limit: limit} }

func key(name string) [16]byte {
	sum := sha256.Sum256([]byte(name))
	var k [16]byte
	copy(k[:], sum[:16])
	return k
}

// parents registers the implied parent directories of name and returns the
// ones not seen before, outermost first.
func (n *names) parents(name string) ([]string, error) {
	var created []string
	for i := 0; i < len(name); i++ {
		if name[i] != '/' {
			continue
		}
		p := name[:i]
		k := key(p)
		switch n.seen[k] {
		case kindFile:
			return nil, errorf(ErrInvalid, "a file is used as a parent directory")
		case 0:
			if len(n.seen) >= n.limit {
				return nil, errorf(ErrLimit, "more than %d entries and directories", n.limit)
			}
			n.seen[k] = kindImplicitDir
			created = append(created, p)
		}
	}
	return created, nil
}

// add registers name as a file or an explicit directory.
func (n *names) add(name string, isDir bool) (exists bool, err error) {
	k := key(name)
	prev := n.seen[k]
	switch {
	case prev == 0:
		if len(n.seen) >= n.limit {
			return false, errorf(ErrLimit, "more than %d entries and directories", n.limit)
		}
	case isDir && prev == kindImplicitDir:
		n.seen[k] = kindExplicitDir
		return true, nil // already created implicitly: a no-op
	default:
		return false, errorf(ErrInvalid, "duplicate or colliding entry name")
	}
	if isDir {
		n.seen[k] = kindExplicitDir
	} else {
		n.seen[k] = kindFile
	}
	return false, nil
}
