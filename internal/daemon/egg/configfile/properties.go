package configfile

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

// propEntry is one logical line: its physical lines byte for byte, and for a
// key/value line the logical key, the separator and the line ending.
type propEntry struct {
	raw    []byte
	entry  bool
	key    string
	value  string
	sep    byte
	ending string
}

// physicalLines splits content after every \r\n, \n or lone \r, keeping the
// terminators.
func physicalLines(content []byte) [][]byte {
	var lines [][]byte
	for len(content) > 0 {
		i := bytes.IndexAny(content, "\r\n")
		if i < 0 {
			lines = append(lines, content)
			break
		}
		end := i + 1
		if content[i] == '\r' && end < len(content) && content[end] == '\n' {
			end++
		}
		lines = append(lines, content[:end])
		content = content[end:]
	}
	return lines
}

func lineEnding(line []byte) string {
	switch {
	case bytes.HasSuffix(line, []byte("\r\n")):
		return "\r\n"
	case bytes.HasSuffix(line, []byte("\n")):
		return "\n"
	case bytes.HasSuffix(line, []byte("\r")):
		return "\r"
	}
	return ""
}

func isPropBlank(c byte) bool { return c == ' ' || c == '\t' || c == '\f' }

// continues reports whether a line body ends in an odd number of backslashes.
func continues(body []byte) bool {
	n := 0
	for i := len(body) - 1; i >= 0 && body[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// parseProperties groups physical lines into logical lines (Java rules).
func parseProperties(ctx context.Context, content []byte) ([]propEntry, error) {
	lines := physicalLines(content)
	var entries []propEntry
	for i := 0; i < len(lines); {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		first := lines[i]
		body := bytes.TrimRight(first, "\r\n")
		trimmed := bytes.TrimLeft(body, " \t\f")
		if len(trimmed) == 0 || trimmed[0] == '#' || trimmed[0] == '!' {
			entries = append(entries, propEntry{raw: first, ending: lineEnding(first)})
			i++
			continue
		}
		raw := append([]byte{}, first...)
		var logical []byte
		part := trimmed
		j := i
		for {
			if continues(part) && j+1 < len(lines) {
				logical = append(logical, part[:len(part)-1]...)
				j++
				raw = append(raw, lines[j]...)
				part = bytes.TrimLeft(bytes.TrimRight(lines[j], "\r\n"), " \t\f")
				continue
			}
			logical = append(logical, part...)
			break
		}
		key, sep, value, err := splitProperty(logical)
		if err != nil {
			return nil, err
		}
		entries = append(entries, propEntry{raw: raw, entry: true, key: key, value: value, sep: sep, ending: lineEnding(lines[j])})
		i = j + 1
	}
	return entries, nil
}

// splitProperty splits a logical line into its unescaped key and value.
func splitProperty(line []byte) (key string, sep byte, value string, err error) {
	end := len(line)
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '\\' {
			i++
			continue
		}
		if c == '=' || c == ':' || isPropBlank(c) {
			end = i
			break
		}
	}
	key, err = unescapeProperty(line[:end])
	if err != nil {
		return "", 0, "", err
	}
	rest := line[end:]
	for len(rest) > 0 && isPropBlank(rest[0]) {
		rest = rest[1:]
	}
	if len(rest) > 0 && (rest[0] == '=' || rest[0] == ':') {
		sep = rest[0]
		rest = rest[1:]
		for len(rest) > 0 && isPropBlank(rest[0]) {
			rest = rest[1:]
		}
	}
	value, err = unescapeProperty(rest)
	return key, sep, value, err
}

func unescapeProperty(b []byte) (string, error) {
	if bytes.IndexByte(b, '\\') < 0 {
		return string(b), nil
	}
	var out strings.Builder
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c != '\\' {
			out.WriteByte(c)
			continue
		}
		i++
		if i >= len(b) {
			break // a trailing lone backslash is dropped, as Java does
		}
		switch b[i] {
		case 't':
			out.WriteByte('\t')
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 'f':
			out.WriteByte('\f')
		case 'u':
			if i+4 >= len(b) {
				return "", fail("malformed \\u escape")
			}
			var r rune
			for _, h := range b[i+1 : i+5] {
				var d byte
				switch {
				case h >= '0' && h <= '9':
					d = h - '0'
				case h >= 'a' && h <= 'f':
					d = h - 'a' + 10
				case h >= 'A' && h <= 'F':
					d = h - 'A' + 10
				default:
					return "", fail("malformed \\u escape")
				}
				r = r<<4 | rune(d)
			}
			out.WriteRune(r)
			i += 4
		default:
			out.WriteByte(b[i])
		}
	}
	return out.String(), nil
}

func escapeControl(out *strings.Builder, r rune) bool {
	switch r {
	case '\t':
		out.WriteString(`\t`)
	case '\n':
		out.WriteString(`\n`)
	case '\r':
		out.WriteString(`\r`)
	case '\f':
		out.WriteString(`\f`)
	default:
		if r < 0x20 || r == 0x7f {
			fmt.Fprintf(out, `\u%04X`, r)
			return true
		}
		return false
	}
	return true
}

// escapePropertyKey escapes a key as Java properties: backslash, blanks,
// separators and comment characters; non-ASCII stays UTF-8.
func escapePropertyKey(key string) string {
	var out strings.Builder
	for _, r := range key {
		switch r {
		case '\\', ' ', '=', ':', '#', '!':
			out.WriteByte('\\')
			out.WriteRune(r)
		default:
			if !escapeControl(&out, r) {
				out.WriteRune(r)
			}
		}
	}
	return out.String()
}

// escapePropertyValue escapes a value: backslash, a leading space, control
// characters (so no value can start a new line); non-ASCII stays UTF-8.
func escapePropertyValue(value string) string {
	var out strings.Builder
	for i, r := range value {
		switch {
		case r == '\\':
			out.WriteString(`\\`)
		case r == ' ' && i == 0:
			out.WriteString(`\ `)
		default:
			if !escapeControl(&out, r) {
				out.WriteRune(r)
			}
		}
	}
	return out.String()
}

func applyProperties(ctx context.Context, content []byte, edits []Edit) ([]byte, error) {
	if !utf8.Valid(content) {
		return nil, fail("properties file is not UTF-8")
	}
	entries, err := parseProperties(ctx, content)
	if err != nil {
		return nil, err
	}
	snapshot := map[string]string{}
	newline := ""
	for _, e := range entries {
		if e.entry {
			snapshot[e.key] = e.value // Java: the last occurrence wins
		}
		if newline == "" && e.ending != "" {
			newline = e.ending
		}
	}
	if newline == "" {
		newline = "\n"
	}
	chosen, err := winners(ctx, edits, func(e Edit) string { return e.Key }, func(k string) (string, bool) {
		v, ok := snapshot[k]
		return v, ok
	})
	if err != nil {
		return nil, err
	}
	for _, edit := range chosen {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if edit.Key == "" {
			return nil, fail("empty key")
		}
		found := false
		for i := range entries {
			e := &entries[i]
			if !e.entry || e.key != edit.Key {
				continue
			}
			found = true
			sep := e.sep
			if sep == 0 {
				sep = '='
			}
			e.raw = []byte(escapePropertyKey(edit.Key) + string(sep) + escapePropertyValue(edit.Value) + e.ending)
			e.value = edit.Value
		}
		if !found {
			if n := len(entries); n > 0 {
				last := &entries[n-1]
				lines := physicalLines(last.raw)
				body := bytes.TrimRight(lines[len(lines)-1], "\r\n")
				if last.ending == "" {
					last.raw = append(last.raw, newline...)
					last.ending = newline
				}
				if last.entry && continues(body) {
					// A final line ending in an odd number of backslashes would
					// continue into the appended line; a blank line ends it
					// without changing its value. The blank line repeats the
					// line's own terminator, so a lone \r never joins a \n
					// into one \r\n terminator.
					last.raw = append(last.raw, last.ending...)
				}
			}
			entries = append(entries, propEntry{raw: []byte(escapePropertyKey(edit.Key) + "=" + escapePropertyValue(edit.Value) + newline), entry: true, key: edit.Key, value: edit.Value, sep: '=', ending: newline})
		}
	}
	var out bytes.Buffer
	for _, e := range entries {
		out.Write(e.raw)
		if out.Len() > MaxFileBytes {
			return nil, fail("result too large")
		}
	}
	return out.Bytes(), nil
}
