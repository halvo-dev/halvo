package configfile

import (
	"bytes"
	"context"
	"strings"
	"unicode/utf8"
)

// The ini editor (SPEC-0014 D17, D46). A key is a dot path (dotpath.go
// escaping) of one segment, a key before the first section header, or two
// segments, `section.key`. Lines are kept byte for byte except the value of a
// matched `key = value` line; comments (`;`, `#`), blank lines and lines the
// editor does not understand are never touched. Section and key names are
// compared exactly; there are no inline comments, quotes or escapes, and
// only `=` separates (a `key: value` line is not an entry): the value is the
// text after the first `=` without surrounding blanks. A line that starts
// with `[` always ends the section before it; one that is not a clean
// `[name]` header (text after `]`, no `]`) starts an opaque section whose
// lines are never matched.

// opaqueSection names the lines after a malformed header; no key can name it
// because section segments never contain `]`.
const opaqueSection = "]"

const utf8BOM = "\xef\xbb\xbf"

type iniKind int

const (
	iniOther iniKind = iota
	iniHeader
	iniEntry
)

// iniLine is one physical line plus the lines inserted after it.
type iniLine struct {
	raw     []byte
	kind    iniKind
	section string // the section the line belongs to ("" before the first header)
	name    string // header name or entry key
	value   string // entry value as read
	indent  string // entry: leading blanks
	sep     string // entry: from the end of the key to the start of the value
	valueAt int    // entry: offset of the value in raw
	ending  string
	after   []*iniLine
}

func iniTrim(s string) string { return strings.Trim(s, " \t") }

// splitINIKey returns the section ("" for the global part) and the key.
func splitINIKey(key string) (string, string, error) {
	segments, err := splitPath(key)
	if err != nil {
		return "", "", err
	}
	for _, s := range segments {
		if s.wildcard || iniTrim(s.text) != s.text || strings.ContainsAny(s.text, "\r\n") {
			return "", "", ErrInvalidKey
		}
	}
	validName := func(k string) bool {
		return !strings.Contains(k, "=") && !strings.HasPrefix(k, "[") && !strings.HasPrefix(k, ";") && !strings.HasPrefix(k, "#")
	}
	switch len(segments) {
	case 1:
		if !validName(segments[0].text) {
			return "", "", ErrInvalidKey
		}
		return "", segments[0].text, nil
	case 2:
		if strings.Contains(segments[0].text, "]") || !validName(segments[1].text) {
			return "", "", ErrInvalidKey
		}
		return segments[0].text, segments[1].text, nil
	}
	return "", "", ErrInvalidKey
}

func validINIKey(key string) error {
	_, _, err := splitINIKey(key)
	return err
}

// parseINILine classifies one line; section is the current section.
func parseINILine(raw []byte, section string) *iniLine {
	l := &iniLine{raw: raw, ending: lineEnding(raw), section: section}
	body := string(bytes.TrimRight(raw, "\r\n"))
	trimmed := iniTrim(body)
	switch {
	case trimmed == "", trimmed[0] == ';', trimmed[0] == '#':
		return l
	case trimmed[0] == '[':
		l.kind = iniHeader
		l.name, l.section = opaqueSection, opaqueSection
		end := strings.IndexByte(trimmed, ']')
		if end < 0 {
			return l
		}
		rest := iniTrim(trimmed[end+1:])
		if rest != "" && rest[0] != ';' && rest[0] != '#' {
			return l
		}
		l.name = iniTrim(trimmed[1:end])
		l.section = l.name
		return l
	}
	eq := strings.IndexByte(body, '=')
	if eq < 0 {
		return l
	}
	key := iniTrim(body[:eq])
	if key == "" {
		return l
	}
	lead := len(body) - len(strings.TrimLeft(body, " \t"))
	valueAt := eq + 1
	for valueAt < len(body) && (body[valueAt] == ' ' || body[valueAt] == '\t') {
		valueAt++
	}
	keyEnd := lead + len(key)
	l.kind = iniEntry
	l.name = key
	l.value = iniTrim(body[valueAt:])
	l.indent = body[:lead]
	l.sep = body[keyEnd:valueAt]
	l.valueAt = valueAt
	return l
}

func applyINI(ctx context.Context, content []byte, edits []Edit) ([]byte, error) {
	if !utf8.Valid(content) {
		return nil, fail("ini file is not UTF-8")
	}
	// A byte order mark stays first, before any inserted line.
	original := content
	bom := bytes.HasPrefix(content, []byte(utf8BOM))
	if bom {
		content = content[len(utf8BOM):]
	}
	head := &iniLine{} // anchor before the first line
	var lines []*iniLine
	section := ""
	for i, raw := range physicalLines(content) {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if i >= MaxNodes {
			return nil, fail("too many lines")
		}
		l := parseINILine(raw, section)
		section = l.section
		lines = append(lines, l)
	}
	type sk struct{ section, key string }
	entries := map[sk][]*iniLine{}
	snapshot := map[sk]string{}
	anchor := map[string]*iniLine{} // last entry of a section, else its last header
	var firstEntry *iniLine
	newline := ""
	firstHeader := -1
	for i, l := range lines {
		if newline == "" {
			newline = l.ending
		}
		switch l.kind {
		case iniHeader:
			if firstHeader < 0 {
				firstHeader = i
			}
			if a, ok := anchor[l.name]; !ok || a.kind == iniHeader {
				anchor[l.name] = l
			}
		case iniEntry:
			k := sk{l.section, l.name}
			entries[k] = append(entries[k], l)
			snapshot[k] = l.value // the last occurrence wins
			anchor[l.section] = l
			if firstEntry == nil {
				firstEntry = l
			}
		}
	}
	if newline == "" {
		newline = "\n"
	}
	if _, ok := anchor[""]; !ok {
		// A new global key goes before the first header.
		switch {
		case firstHeader > 0:
			anchor[""] = lines[firstHeader-1]
		case firstHeader == 0:
			anchor[""] = head
		}
	}
	var tail []*iniLine // new sections at the end of the file
	// size is the projected output size, checked before any line is built,
	// so memory stays bounded by input plus output (rv0134 H1).
	size := len(original)
	grow := func(key string, delta int) error {
		size += delta
		if size > MaxFileBytes {
			return keyFail(key, fail("result too large"))
		}
		return nil
	}
	chosen, err := winners(ctx, edits, func(e Edit) string { return e.Key }, func(key string) (string, bool) {
		s, k, err := splitINIKey(key)
		if err != nil {
			return "", false
		}
		v, ok := snapshot[sk{s, k}]
		return v, ok
	})
	if err != nil {
		return nil, err
	}
	for _, edit := range chosen {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s, k, err := splitINIKey(edit.Key)
		if err != nil {
			return nil, keyFail(edit.Key, fail("invalid key"))
		}
		// The value must read back unchanged: no line break, no surrounding
		// blanks (which a reader trims).
		if strings.ContainsAny(edit.Value, "\r\n") || iniTrim(edit.Value) != edit.Value {
			return nil, keyFail(edit.Key, fail("value cannot be written to ini"))
		}
		if found := entries[sk{s, k}]; len(found) > 0 {
			for _, l := range found {
				if l.value == edit.Value {
					continue // nothing changes
				}
				if err := grow(edit.Key, len(edit.Value)-(len(l.raw)-l.valueAt-len(l.ending))); err != nil {
					return nil, err
				}
				l.raw = append(append(append([]byte{}, l.raw[:l.valueAt]...), edit.Value...), l.ending...)
				l.value = edit.Value
			}
			continue
		}
		ref := firstEntry
		if a := anchor[s]; a != nil && a.kind == iniEntry {
			ref = a
		}
		indent, sep := "", "="
		if ref != nil {
			indent, sep = ref.indent, ref.sep
		}
		if err := grow(edit.Key, len(indent)+len(k)+len(sep)+len(edit.Value)+3*len(newline)+len(s)+2); err != nil {
			return nil, err
		}
		line := &iniLine{raw: []byte(indent + k + sep + edit.Value + newline), kind: iniEntry, section: s, name: k, value: edit.Value, indent: indent, sep: sep, valueAt: len(indent) + len(k) + len(sep), ending: newline}
		entries[sk{s, k}] = append(entries[sk{s, k}], line)
		if a := anchor[s]; a != nil {
			if a.ending == "" && a != head {
				a.raw = append(append([]byte{}, a.raw...), newline...)
				a.ending = newline
			}
			a.after = append(a.after, line)
			continue
		}
		// A new section (or a global key in a file without sections) is
		// appended at the end, after a blank line.
		prev := head
		if len(tail) > 0 {
			prev = tail[len(tail)-1]
		} else if len(lines) > 0 {
			prev = lines[len(lines)-1]
		}
		if prev != head && prev.ending == "" {
			prev.raw = append(append([]byte{}, prev.raw...), newline...)
			prev.ending = newline
		}
		if s == "" {
			tail = append(tail, line)
			anchor[""] = line
			continue
		}
		if prev != head && iniTrim(string(bytes.TrimRight(prev.raw, "\r\n"))) != "" {
			tail = append(tail, &iniLine{raw: []byte(newline), ending: newline})
		}
		header := &iniLine{raw: []byte("[" + s + "]" + newline), kind: iniHeader, section: s, name: s, ending: newline}
		header.after = append(header.after, line)
		tail = append(tail, header)
		anchor[s] = header
	}
	var out bytes.Buffer
	if bom {
		out.WriteString(utf8BOM)
	}
	var emit func(l *iniLine) error
	emit = func(l *iniLine) error {
		out.Write(l.raw)
		if out.Len() > MaxFileBytes {
			return fail("result too large")
		}
		for _, a := range l.after {
			if err := emit(a); err != nil {
				return err
			}
		}
		return nil
	}
	for _, l := range append(append([]*iniLine{head}, lines...), tail...) {
		if err := emit(l); err != nil {
			return nil, err
		}
	}
	if bytes.Equal(out.Bytes(), original) {
		return original, nil
	}
	return out.Bytes(), nil
}
