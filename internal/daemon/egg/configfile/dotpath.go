package configfile

import (
	"context"
	"strconv"
	"strings"
)

// segment is one dot-path segment. wildcard is `*`; index is set for a
// segment of decimal digits (an array index, or a key on an object).
type segment struct {
	text     string
	wildcard bool
	index    int // -1 unless the segment is all digits
}

// splitPath splits a dot path: `.` separates, `\.` is a literal dot and `\\`
// a backslash; any other backslash, an empty segment or more than MaxDepth
// segments is an invalid key.
func splitPath(key string) ([]segment, error) {
	if key == "" {
		return nil, ErrInvalidKey
	}
	var segments []segment
	var cur strings.Builder
	escaped := false
	flush := func() error {
		text := cur.String()
		cur.Reset()
		if text == "" {
			return ErrInvalidKey
		}
		s := segment{text: text, index: -1}
		if text == "*" && !escaped {
			s.wildcard = true
		}
		if allDigits(text) {
			if n, err := strconv.Atoi(text); err == nil {
				s.index = n
			}
		}
		segments = append(segments, s)
		escaped = false
		return nil
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch c {
		case '\\':
			if i+1 >= len(key) || (key[i+1] != '.' && key[i+1] != '\\') {
				return nil, ErrInvalidKey
			}
			cur.WriteByte(key[i+1])
			escaped = true
			i++
		case '.':
			if err := flush(); err != nil {
				return nil, err
			}
		default:
			cur.WriteByte(c)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(segments) > MaxDepth {
		return nil, ErrInvalidKey
	}
	return segments, nil
}

func allDigits(s string) bool {
	if s == "" || len(s) > 9 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// tree abstracts the JSON and YAML node trees for dot-path edits.
type tree[N any] interface {
	kind(N) nodeKind
	// member returns the member of an object by key.
	member(N, string) (N, bool)
	// keys returns the member keys of an object in order.
	keys(N) []string
	elements(N) []N
	// setMember sets (or appends) an object member.
	setMember(obj N, key string, value N)
	setElement(arr N, index int, value N)
	newObject() N
	newScalar(kind, value string) N
	// scalarText is the comparable text of a scalar (false for null).
	scalarText(N) (string, bool)
}

type nodeKind int

const (
	kindObject nodeKind = iota + 1
	kindArray
	kindScalar
	kindNull
)

// expand resolves an edit path against the snapshot root into concrete
// targets. `*` matches every member or element and never creates; matching
// nothing yields no targets. Intermediate missing object members are
// reported with create=true so that set can create them.
func expand[N any](ctx context.Context, t tree[N], root N, segments []segment) ([]string, error) {
	var out []string
	var walk func(n N, i int, prefix []string, exists bool) error
	walk = func(n N, i int, prefix []string, exists bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(out) > MaxNodes {
			return fail("too many targets")
		}
		s := segments[i]
		last := i == len(segments)-1
		if !exists {
			// Below a member that will be created: only literal segments.
			if s.wildcard {
				return nil
			}
			p := append(append([]string{}, prefix...), escapeSegment(s.text))
			if last {
				out = append(out, strings.Join(p, "."))
				return nil
			}
			var zero N
			return walk(zero, i+1, p, false)
		}
		switch t.kind(n) {
		case kindObject:
			if s.wildcard {
				for _, k := range t.keys(n) {
					child, _ := t.member(n, k)
					p := append(append([]string{}, prefix...), escapeSegment(k))
					if last {
						out = append(out, strings.Join(p, "."))
					} else if err := walk(child, i+1, p, true); err != nil {
						return err
					}
				}
				return nil
			}
			child, ok := t.member(n, s.text)
			p := append(append([]string{}, prefix...), escapeSegment(s.text))
			if last {
				out = append(out, strings.Join(p, "."))
				return nil
			}
			return walk(child, i+1, p, ok)
		case kindArray:
			elements := t.elements(n)
			if s.wildcard {
				for idx, child := range elements {
					p := append(append([]string{}, prefix...), strconv.Itoa(idx))
					if last {
						out = append(out, strings.Join(p, "."))
					} else if err := walk(child, i+1, p, true); err != nil {
						return err
					}
				}
				return nil
			}
			if s.index < 0 {
				return fail("non-index segment on an array")
			}
			if s.index >= len(elements) {
				return fail("array index out of range")
			}
			p := append(append([]string{}, prefix...), s.text)
			if last {
				out = append(out, strings.Join(p, "."))
				return nil
			}
			return walk(elements[s.index], i+1, p, true)
		default:
			return fail("path through a scalar")
		}
	}
	if err := walk(root, 0, nil, true); err != nil {
		return nil, err
	}
	return out, nil
}

func escapeSegment(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, ".", `\.`)
}

// lookup returns the snapshot scalar text at a concrete path.
func lookup[N any](t tree[N], root N, path string) (string, bool) {
	segments, err := splitPath(path)
	if err != nil {
		return "", false
	}
	n := root
	for _, s := range segments {
		switch t.kind(n) {
		case kindObject:
			child, ok := t.member(n, s.text)
			if !ok {
				return "", false
			}
			n = child
		case kindArray:
			e := t.elements(n)
			if s.index < 0 || s.index >= len(e) {
				return "", false
			}
			n = e[s.index]
		default:
			return "", false
		}
	}
	if t.kind(n) != kindScalar {
		return "", false
	}
	return t.scalarText(n)
}

// set writes a scalar at a concrete path in the working tree: a missing
// member is created (an object in the middle); an index never extends an
// array; a scalar or null in the middle and a container at the last segment
// fail.
func set[N any](t tree[N], root N, path string, kind, value string) error {
	segments, err := splitPath(path)
	if err != nil {
		return fail("invalid path")
	}
	n := root
	for i, s := range segments {
		last := i == len(segments)-1
		switch t.kind(n) {
		case kindObject:
			child, ok := t.member(n, s.text)
			if last {
				if ok && (t.kind(child) == kindObject || t.kind(child) == kindArray) {
					return fail("container at the last segment")
				}
				t.setMember(n, s.text, t.newScalar(kind, value))
				return nil
			}
			if !ok {
				child = t.newObject()
				t.setMember(n, s.text, child)
			}
			n = child
		case kindArray:
			e := t.elements(n)
			if s.index < 0 || s.index >= len(e) {
				return fail("array index out of range")
			}
			if last {
				if k := t.kind(e[s.index]); k == kindObject || k == kindArray {
					return fail("container at the last segment")
				}
				t.setElement(n, s.index, t.newScalar(kind, value))
				return nil
			}
			n = e[s.index]
		default:
			return fail("path through a scalar")
		}
	}
	return nil
}

// applyTree is the shared edit evaluation of json and yaml: every edit path
// is expanded against the snapshot, the first matching edit per concrete
// path wins, and the winners are written in edit order.
func applyTree[N any](ctx context.Context, t tree[N], snapshot, working N, edits []Edit) error {
	type planned struct {
		edit Edit
		path string
	}
	var expanded []planned
	for _, e := range edits {
		segments, err := splitPath(e.Key)
		if err != nil {
			return fail("invalid key")
		}
		paths, err := expand(ctx, t, snapshot, segments)
		if err != nil {
			return err
		}
		for _, p := range paths {
			expanded = append(expanded, planned{edit: e, path: p})
		}
	}
	decided := map[string]bool{}
	for _, p := range expanded {
		if err := ctx.Err(); err != nil {
			return err
		}
		if decided[p.path] {
			continue
		}
		if p.edit.When != nil {
			v, ok := lookup(t, snapshot, p.path)
			if !ok || v != *p.edit.When {
				continue
			}
		}
		decided[p.path] = true
		kind, err := scalarKind(p.edit)
		if err != nil {
			return err
		}
		if err = set(t, working, p.path, kind, p.edit.Value); err != nil {
			return err
		}
	}
	return nil
}
