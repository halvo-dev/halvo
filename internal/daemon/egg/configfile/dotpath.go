package configfile

import (
	"context"
	"iter"
	"strconv"
	"strings"
)

// segment is one dot-path segment. wildcard is `*`; index is set for a
// segment of decimal digits (an array index, or a key on an object). array
// marks the forms `[n]` and `[]` of tree paths, which only address arrays;
// `[]` is a wildcard and their text is empty.
type segment struct {
	text     string
	wildcard bool
	array    bool
	index    int // -1 unless the segment is all digits
}

// maxPathBytes bounds the concrete paths of one file: under wildcards every
// target repeats the member names above it, which come from the file (S-07).
const maxPathBytes = 64 << 20

// splitPath splits a dot path: `.` separates, `\.` is a literal dot and `\\`
// a backslash; any other backslash, an empty segment or more than MaxDepth
// segments is an invalid key. Brackets are ordinary characters.
func splitPath(key string) ([]segment, error) { return splitSegments(key, false) }

// splitTreePath splits a json or yaml path. A segment may end in array
// segments, `name[0]`, `name[]` or `name[0][1]`, or consist of them; `\[` and
// `\]` are literal brackets. Brackets of any other form (`a[b]`, `a[0]b`)
// belong to the name.
func splitTreePath(key string) ([]segment, error) { return splitSegments(key, true) }

// arraySegments parses the array segments that s starts with, up to the end
// of the dot-path segment; n is 0 if there are none. No array has MaxNodes
// elements, so a larger index becomes MaxNodes and stays out of range.
func arraySegments(s string) (segments []segment, n int) {
	for n < len(s) && s[n] == '[' {
		end := strings.IndexByte(s[n:], ']')
		if end < 0 {
			return nil, 0
		}
		digits := s[n+1 : n+end]
		if strings.Trim(digits, "0123456789") != "" {
			return nil, 0
		}
		seg := segment{array: true, index: -1, wildcard: digits == ""}
		if !seg.wildcard {
			index, err := strconv.Atoi(digits)
			if err != nil || index > MaxNodes {
				index = MaxNodes
			}
			seg.index = index
		}
		segments = append(segments, seg)
		n += end + 1
	}
	if n < len(s) && s[n] != '.' {
		return nil, 0
	}
	return segments, n
}

func splitSegments(key string, tree bool) ([]segment, error) {
	if key == "" {
		return nil, ErrInvalidKey
	}
	var segments []segment
	var cur strings.Builder
	escaped := false
	arrays := false // the current segment ended in array segments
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
			if i+1 >= len(key) {
				return nil, ErrInvalidKey
			}
			switch next := key[i+1]; {
			case next == '.', next == '\\', tree && (next == '[' || next == ']'):
			default:
				return nil, ErrInvalidKey
			}
			cur.WriteByte(key[i+1])
			escaped = true
			i++
		case '.':
			if arrays {
				arrays = false // the array segments ended the segment
				continue
			}
			if err := flush(); err != nil {
				return nil, err
			}
		default:
			if tree && c == '[' {
				if found, n := arraySegments(key[i:]); n > 0 {
					if cur.Len() > 0 {
						if err := flush(); err != nil {
							return nil, err
						}
					}
					segments = append(segments, found...)
					arrays = true
					i += n - 1
					continue
				}
			}
			cur.WriteByte(c)
		}
	}
	if !arrays {
		if err := flush(); err != nil {
			return nil, err
		}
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
	// members yields the members of an object in order.
	members(N) iter.Seq2[string, N]
	elements(N) []N
	// setMember sets (or appends) an object member.
	setMember(obj N, key string, value N)
	setElement(arr N, index int, value N)
	newObject() N
	newArray(element N) N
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
// nothing yields no targets. Members that do not exist keep their segments,
// so that set can create them; an array index becomes its digits, and the
// path of the missing array is added to arrays. room is the rest of
// maxPathBytes.
func expand[N any](ctx context.Context, t tree[N], root N, segments []segment, arrays map[string]bool, room *int) ([]string, error) {
	var out []string
	join := func(p []string) (string, error) {
		for _, s := range p {
			*room -= len(s) + 1
		}
		if *room < 0 {
			return "", fail("too many targets")
		}
		return strings.Join(p, "."), nil
	}
	emit := func(p []string) error {
		path, err := join(p)
		if err == nil {
			out = append(out, path)
		}
		return err
	}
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
			name := escapeTreeSegment(s.text)
			if s.array {
				array, err := join(prefix)
				if err != nil {
					return err
				}
				arrays[array] = true
				name = strconv.Itoa(s.index)
			}
			p := append(append([]string{}, prefix...), name)
			if last {
				return emit(p)
			}
			var zero N
			return walk(zero, i+1, p, false)
		}
		switch t.kind(n) {
		case kindObject:
			if s.array {
				return fail("array index on an object")
			}
			if s.wildcard {
				for k, child := range t.members(n) {
					if err := ctx.Err(); err != nil {
						return err
					}
					p := append(append([]string{}, prefix...), escapeTreeSegment(k))
					if last {
						if err := emit(p); err != nil {
							return err
						}
					} else if err := walk(child, i+1, p, true); err != nil {
						return err
					}
				}
				return nil
			}
			child, ok := t.member(n, s.text)
			p := append(append([]string{}, prefix...), escapeTreeSegment(s.text))
			if last {
				return emit(p)
			}
			return walk(child, i+1, p, ok)
		case kindArray:
			elements := t.elements(n)
			if s.wildcard {
				for idx, child := range elements {
					if err := ctx.Err(); err != nil {
						return err
					}
					p := append(append([]string{}, prefix...), strconv.Itoa(idx))
					if last {
						if err := emit(p); err != nil {
							return err
						}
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
			p := append(append([]string{}, prefix...), strconv.Itoa(s.index))
			if last {
				return emit(p)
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

// escapeTreeSegment escapes a member name for splitTreePath: a name of the
// file such as "a[0]" must not become an array segment.
func escapeTreeSegment(s string) string {
	return strings.ReplaceAll(escapeSegment(s), "[", `\[`)
}

// concrete splits a path of expand. Digits below one of the missing arrays
// are an index however the edit wrote them, so that `l[0]` and `l.0` are the
// same element; key is equal for equal elements.
func concrete(path string, arrays map[string]bool) (segments []segment, key string, err error) {
	segments, err = splitTreePath(path)
	if err != nil || len(arrays) == 0 {
		return segments, path, err
	}
	var prefix strings.Builder
	for i := range segments {
		s := &segments[i]
		name := escapeTreeSegment(s.text)
		if s.index >= 0 && arrays[prefix.String()] {
			s.array = true
			name = strconv.Itoa(s.index)
		}
		if i > 0 {
			prefix.WriteByte('.')
		}
		prefix.WriteString(name)
	}
	return segments, prefix.String(), nil
}

// lookup returns the snapshot scalar text at a concrete path.
func lookup[N any](t tree[N], root N, segments []segment) (string, bool) {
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

// create builds the missing nodes below segments with value at the end: an
// object per name and, for `[0]`, an array with one element. A higher index
// would leave a gap and fails.
func create[N any](t tree[N], segments []segment, value N) (N, error) {
	for i := len(segments) - 1; i >= 0; i-- {
		s := segments[i]
		if s.array {
			if s.index != 0 {
				return value, fail("array index out of range")
			}
			value = t.newArray(value)
			continue
		}
		obj := t.newObject()
		t.setMember(obj, s.text, value)
		value = obj
	}
	return value, nil
}

// set writes a scalar at a concrete path in the working tree: a missing
// member is created with everything below it (create); an index never extends
// an existing array; a scalar or null in the middle and a container at the
// last segment fail.
func set[N any](t tree[N], root N, segments []segment, kind, value string) error {
	n := root
	for i, s := range segments {
		last := i == len(segments)-1
		switch t.kind(n) {
		case kindObject:
			if s.array {
				return fail("array index on an object")
			}
			child, ok := t.member(n, s.text)
			if !ok {
				created, err := create(t, segments[i+1:], t.newScalar(kind, value))
				if err != nil {
					return err
				}
				t.setMember(n, s.text, created)
				return nil
			}
			if last {
				if k := t.kind(child); k == kindObject || k == kindArray {
					return fail("container at the last segment")
				}
				t.setMember(n, s.text, t.newScalar(kind, value))
				return nil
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
// path wins, and the winners are written in edit order. A regex edit matches
// and replaces the value of the snapshot.
func applyTree[N any](ctx context.Context, t tree[N], snapshot, working N, edits []Edit) error {
	type planned struct {
		edit  Edit
		regex *regexEdit
		path  string
	}
	var expanded []planned
	arrays := map[string]bool{}
	room := maxPathBytes
	for _, e := range edits {
		if err := ctx.Err(); err != nil {
			return err
		}
		segments, err := splitTreePath(e.Key)
		if err != nil {
			return fail("invalid key")
		}
		regex, err := compileRegexEdit(e)
		if err != nil {
			return keyFail(e.Key, err)
		}
		paths, err := expand(ctx, t, snapshot, segments, arrays, &room)
		if err != nil {
			return err
		}
		for _, p := range paths {
			expanded = append(expanded, planned{edit: e, regex: regex, path: p})
		}
	}
	decided := map[string]bool{}
	written := 0
	for _, p := range expanded {
		if err := ctx.Err(); err != nil {
			return err
		}
		segments, key, err := concrete(p.path, arrays)
		if err != nil {
			if p.edit.When != nil {
				continue // nothing to compare with
			}
			return fail("invalid path")
		}
		if decided[key] {
			continue
		}
		if p.edit.When != nil {
			v, ok := lookup(t, snapshot, segments)
			if !ok {
				continue
			}
			if p.regex != nil {
				result, matched, err := p.regex.replace(v)
				if err != nil {
					return keyFail(p.edit.Key, err)
				}
				if !matched {
					continue
				}
				if result == v {
					decided[key] = true // the scalar keeps its type and style
					continue
				}
				p.edit.Value = result
			} else if v != *p.edit.When {
				continue
			}
		}
		decided[key] = true
		// The result holds every written value; stop before the tree grows
		// far beyond the limit that Apply enforces on it.
		if written += len(p.edit.Value); written > MaxFileBytes {
			return fail("result too large")
		}
		kind, err := scalarKind(p.edit)
		if err != nil {
			return err
		}
		if err = set(t, working, segments, kind, p.edit.Value); err != nil {
			return err
		}
	}
	return nil
}
