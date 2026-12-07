package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// poEntry is one message of a gettext PO catalog as lingui writes it.
type poEntry struct {
	ID, Str string
	Line    int // line of the msgid
}

// catalog is one locale's PO file: msgid → entry (the header is dropped).
type catalog struct {
	Path    string
	Entries map[string]poEntry
	Order   []string
}

// readPO parses the subset of the PO format lingui emits: comments,
// msgctxt, msgid, msgstr (msgstr[0] for a plural form) and continuation
// lines. A context is folded into the key as "ctx\x04id".
func readPO(path string) (*catalog, error) {
	f, err := os.Open(path) //nolint:gosec // a catalog path of the repository
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	c := &catalog{Path: path, Entries: map[string]poEntry{}}
	var (
		ctx, id, str string
		field        *string
		idLine, n    int
		inEntry      bool
	)
	flush := func() {
		if inEntry && id != "" {
			key := id
			if ctx != "" {
				key = ctx + "\x04" + id
			}
			if _, dup := c.Entries[key]; !dup {
				c.Order = append(c.Order, key)
			}
			c.Entries[key] = poEntry{ID: id, Str: str, Line: idLine}
		}
		ctx, id, str, field, inEntry = "", "", "", nil, false
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "#"):
			if inEntry && id != "" {
				flush()
			}
		case strings.HasPrefix(line, `"`):
			if field == nil {
				return nil, fmt.Errorf("%s:%d: continuation without a field", path, n)
			}
			s, err := poString(line)
			if err != nil {
				return nil, fmt.Errorf("%s:%d: %w", path, n, err)
			}
			*field += s
		default:
			key, rest, _ := strings.Cut(line, " ")
			s, err := poString(strings.TrimSpace(rest))
			if err != nil {
				return nil, fmt.Errorf("%s:%d: %w", path, n, err)
			}
			switch key {
			case "msgctxt":
				if id != "" {
					flush()
				}
				inEntry, ctx, field = true, s, &ctx
			case "msgid":
				if id != "" {
					flush()
				}
				inEntry, id, idLine, field = true, s, n, &id
			case "msgid_plural":
				field = new(string)
			case "msgstr", "msgstr[0]":
				str, field = s, &str
			default:
				if strings.HasPrefix(key, "msgstr[") {
					field = new(string)
					continue
				}
				return nil, fmt.Errorf("%s:%d: unknown keyword %q", path, n, key)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	flush()
	return c, nil
}

// poString decodes one quoted PO string with C escapes.
func poString(s string) (string, error) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", fmt.Errorf("not a quoted string: %q", s)
	}
	s = s[1 : len(s)-1]
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch != '\\' {
			b.WriteByte(ch)
			continue
		}
		i++
		if i == len(s) {
			return "", fmt.Errorf("dangling escape")
		}
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '"', '\\':
			b.WriteByte(s[i])
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String(), nil
}
