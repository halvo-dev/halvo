package configfile

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
)

// The toml editor (SPEC-0014 D17, D46, D54). An own scanner finds the
// `key = value` lines, the `[table]` and `[[array]]` headers and the spans
// of the values; an edit replaces only the bytes of one scalar value, so
// comments and layout are kept. A key is a dot path (dotpath.go escaping)
// compared with the header path plus the key as written: a dotted key
// matches only its literal dotted form, inline tables and arrays are never
// entered. Keys inside `[[array]]` tables, keys holding a multi-line string,
// an array or an inline table fail. A missing key is added to its `[table]`
// (a new table is appended). The result is re-parsed with go-toml/v2 and
// every written value is confirmed there; a refusal fails the edit.

type tomlValueKind int

const (
	tomlScalar tomlValueKind = iota + 1
	tomlString
	tomlMultiline
	tomlArray
	tomlInline
)

type tomlEntry struct {
	path         []string // header path + key segments
	array        bool     // under an [[array]] header
	header       int      // index of the header above, -1 for the root table
	kind         tomlValueKind
	text         string // decoded string or scalar literal
	vStart, vEnd int
	lineEnd      int // after the line's newline
}

type tomlHeader struct {
	path    []string
	array   bool
	start   int // line start
	lineEnd int
}

type tomlDoc struct {
	keys    int // key segments, header segments and inline-table keys
	entries []tomlEntry
	headers []tomlHeader
	newline string
}

type tomlScanner struct {
	ctx   context.Context
	b     []byte
	pos   int
	nodes int
	keys  int
}

var errTOML = fail("toml syntax error")

func (s *tomlScanner) eof() bool { return s.pos >= len(s.b) }

func (s *tomlScanner) peek(str string) bool { return bytes.HasPrefix(s.b[s.pos:], []byte(str)) }

func (s *tomlScanner) ws() {
	for !s.eof() && (s.b[s.pos] == ' ' || s.b[s.pos] == '\t') {
		s.pos++
	}
}

// newline consumes \n or \r\n; a lone \r is an error.
func (s *tomlScanner) newline() (bool, error) {
	switch {
	case s.peek("\n"):
		s.pos++
		return true, nil
	case s.peek("\r\n"):
		s.pos += 2
		return true, nil
	case s.peek("\r"):
		return false, errTOML
	}
	return false, nil
}

func (s *tomlScanner) comment() {
	if s.peek("#") {
		for !s.eof() && s.b[s.pos] != '\n' && s.b[s.pos] != '\r' {
			s.pos++
		}
	}
}

// lineTail consumes blanks, a comment and the line end (or EOF).
func (s *tomlScanner) lineTail() error {
	s.ws()
	s.comment()
	if s.eof() {
		return nil
	}
	ok, err := s.newline()
	if err != nil || !ok {
		return errTOML
	}
	return nil
}

// skipFill consumes blanks, comments and line ends inside arrays and inline
// tables.
func (s *tomlScanner) skipFill() error {
	for {
		s.ws()
		s.comment()
		ok, err := s.newline()
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
}

func isBareKey(c byte) bool {
	return c == '_' || c == '-' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func (s *tomlScanner) key() ([]string, error) {
	var segments []string
	for {
		s.ws()
		var seg string
		switch {
		case s.peek(`"`):
			v, err := s.basicString()
			if err != nil {
				return nil, err
			}
			seg = v
		case s.peek("'"):
			v, err := s.literalString()
			if err != nil {
				return nil, err
			}
			seg = v
		default:
			start := s.pos
			for !s.eof() && isBareKey(s.b[s.pos]) {
				s.pos++
			}
			if start == s.pos {
				return nil, errTOML
			}
			seg = string(s.b[start:s.pos])
		}
		segments = append(segments, seg)
		if len(segments) > MaxDepth {
			return nil, fail("toml key too deep")
		}
		s.ws()
		if !s.peek(".") {
			return segments, nil
		}
		s.pos++
	}
}

func (s *tomlScanner) basicString() (string, error) {
	s.pos++ // "
	var out strings.Builder
	for {
		if s.eof() {
			return "", errTOML
		}
		c := s.b[s.pos]
		switch c {
		case '"':
			s.pos++
			return out.String(), nil
		case '\n', '\r':
			return "", errTOML
		case '\\':
			if s.pos+1 >= len(s.b) {
				return "", errTOML
			}
			e := s.b[s.pos+1]
			s.pos += 2
			switch e {
			case 'b':
				out.WriteByte('\b')
			case 't':
				out.WriteByte('\t')
			case 'n':
				out.WriteByte('\n')
			case 'f':
				out.WriteByte('\f')
			case 'r':
				out.WriteByte('\r')
			case 'e':
				out.WriteByte(0x1b)
			case '"', '\\':
				out.WriteByte(e)
			case 'x', 'u', 'U':
				n := 8
				switch e {
				case 'x':
					n = 2
				case 'u':
					n = 4
				}
				if s.pos+n > len(s.b) {
					return "", errTOML
				}
				r, ok := hexRune(s.b[s.pos : s.pos+n])
				if !ok {
					return "", errTOML
				}
				out.WriteRune(r)
				s.pos += n
			default:
				return "", errTOML
			}
		default:
			out.WriteByte(c)
			s.pos++
		}
	}
}

// hexRune decodes the hex digits of a \x, \u or \U escape.
func hexRune(b []byte) (rune, bool) {
	var r rune
	for _, h := range b {
		var d rune
		switch {
		case h >= '0' && h <= '9':
			d = rune(h - '0')
		case h >= 'a' && h <= 'f':
			d = rune(h-'a') + 10
		case h >= 'A' && h <= 'F':
			d = rune(h-'A') + 10
		default:
			return 0, false
		}
		r = r<<4 | d
		if r > utf8.MaxRune {
			return 0, false
		}
	}
	return r, utf8.ValidRune(r)
}

func (s *tomlScanner) literalString() (string, error) {
	s.pos++ // '
	start := s.pos
	for {
		if s.eof() || s.b[s.pos] == '\n' || s.b[s.pos] == '\r' {
			return "", errTOML
		}
		if s.b[s.pos] == '\'' {
			v := string(s.b[start:s.pos])
			s.pos++
			return v, nil
		}
		s.pos++
	}
}

// multiline skips a """ or ”' string; up to two further quotes before the
// closing delimiter belong to the content.
func (s *tomlScanner) multiline(delim string) error {
	s.pos += 3
	escapes := delim == `"""`
	for {
		if s.eof() {
			return errTOML
		}
		if escapes && s.b[s.pos] == '\\' {
			s.pos += 2
			continue
		}
		if s.peek(delim) {
			s.pos += 3
			for i := 0; i < 2 && !s.eof() && s.b[s.pos] == delim[0]; i++ {
				s.pos++
			}
			return nil
		}
		s.pos++
	}
}

var tomlDate = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

func isScalarChar(c byte) bool {
	return isBareKey(c) || c == '+' || c == '.' || c == ':'
}

func (s *tomlScanner) value(depth int) (tomlValueKind, string, error) {
	if depth > MaxDepth {
		return 0, "", fail("toml too deep")
	}
	s.nodes++
	if s.nodes > MaxNodes {
		return 0, "", fail("too many toml nodes")
	}
	if s.nodes%1024 == 0 {
		if err := s.ctx.Err(); err != nil {
			return 0, "", err
		}
	}
	switch {
	case s.peek(`"""`):
		return tomlMultiline, "", s.multiline(`"""`)
	case s.peek("'''"):
		return tomlMultiline, "", s.multiline("'''")
	case s.peek(`"`):
		v, err := s.basicString()
		return tomlString, v, err
	case s.peek("'"):
		v, err := s.literalString()
		return tomlString, v, err
	case s.peek("["):
		s.pos++
		for {
			if err := s.skipFill(); err != nil {
				return 0, "", err
			}
			if s.peek("]") {
				s.pos++
				return tomlArray, "", nil
			}
			if _, _, err := s.value(depth + 1); err != nil {
				return 0, "", err
			}
			if err := s.skipFill(); err != nil {
				return 0, "", err
			}
			switch {
			case s.peek(","):
				s.pos++
			case s.peek("]"):
			default:
				return 0, "", errTOML
			}
		}
	case s.peek("{"):
		s.pos++
		for {
			if err := s.skipFill(); err != nil {
				return 0, "", err
			}
			if s.peek("}") {
				s.pos++
				return tomlInline, "", nil
			}
			k, err := s.key()
			if err != nil {
				return 0, "", err
			}
			s.keys += len(k)
			s.ws()
			if !s.peek("=") {
				return 0, "", errTOML
			}
			s.pos++
			s.ws()
			if _, _, err := s.value(depth + 1); err != nil {
				return 0, "", err
			}
			if err := s.skipFill(); err != nil {
				return 0, "", err
			}
			switch {
			case s.peek(","):
				s.pos++
			case s.peek("}"):
			default:
				return 0, "", errTOML
			}
		}
	}
	start := s.pos
	for !s.eof() && isScalarChar(s.b[s.pos]) {
		s.pos++
	}
	// A date-time may use a space instead of T.
	if tomlDate.Match(s.b[start:s.pos]) && s.pos+1 < len(s.b) && s.b[s.pos] == ' ' && s.b[s.pos+1] >= '0' && s.b[s.pos+1] <= '9' {
		s.pos++
		for !s.eof() && isScalarChar(s.b[s.pos]) {
			s.pos++
		}
	}
	if start == s.pos {
		return 0, "", errTOML
	}
	return tomlScalar, string(s.b[start:s.pos]), nil
}

func scanTOML(ctx context.Context, content []byte) (*tomlDoc, error) {
	if !utf8.Valid(content) {
		return nil, fail("toml file is not UTF-8")
	}
	s := &tomlScanner{ctx: ctx, b: content}
	doc := &tomlDoc{}
	if i := bytes.IndexByte(content, '\n'); i > 0 && content[i-1] == '\r' {
		doc.newline = "\r\n"
	} else {
		doc.newline = "\n"
	}
	var table []string
	array := false
	arrays := map[string]bool{} // [[array]] header paths, NUL-joined
	for lines := 0; ; lines++ {
		if lines%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if lines > MaxNodes {
			return nil, fail("too many toml lines")
		}
		lineStart := s.pos
		s.ws()
		if s.eof() {
			doc.keys = s.keys
			return doc, nil
		}
		switch {
		case s.peek("#"), s.peek("\n"), s.peek("\r"):
			if err := s.lineTail(); err != nil {
				return nil, err
			}
		case s.peek("["):
			isArray := s.peek("[[")
			s.pos++
			if isArray {
				s.pos++
			}
			path, err := s.key()
			if err != nil {
				return nil, err
			}
			closing := "]"
			if isArray {
				closing = "]]"
			}
			if !s.peek(closing) {
				return nil, errTOML
			}
			s.pos += len(closing)
			if err := s.lineTail(); err != nil {
				return nil, err
			}
			s.keys += len(path)
			table, array = path, isArray
			// A sub-table of an array element is still inside the array; the
			// check looks up each prefix in a set (linear, rv0134 M1).
			var prefix strings.Builder
			for _, seg := range path {
				prefix.WriteString(seg)
				prefix.WriteByte(0)
				array = array || arrays[prefix.String()]
			}
			if isArray {
				arrays[prefix.String()] = true
			}
			doc.headers = append(doc.headers, tomlHeader{path: path, array: array, start: lineStart, lineEnd: s.pos})
		default:
			keys, err := s.key()
			if err != nil {
				return nil, err
			}
			s.ws()
			if !s.peek("=") {
				return nil, errTOML
			}
			s.pos++
			s.ws()
			vStart := s.pos
			kind, text, err := s.value(1)
			if err != nil {
				return nil, err
			}
			vEnd := s.pos
			if err := s.lineTail(); err != nil {
				return nil, err
			}
			s.keys += len(keys)
			path := append(append([]string{}, table...), keys...)
			doc.entries = append(doc.entries, tomlEntry{path: path, array: array, header: len(doc.headers) - 1, kind: kind, text: text, vStart: vStart, vEnd: vEnd, lineEnd: s.pos})
		}
	}
}

func hasPrefix(path, prefix []string) bool {
	if len(prefix) > len(path) {
		return false
	}
	for i := range prefix {
		if path[i] != prefix[i] {
			return false
		}
	}
	return true
}

func equalPath(a, b []string) bool { return len(a) == len(b) && hasPrefix(a, b) }

func tomlSegments(key string) ([]string, error) {
	segments, err := splitPath(key)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(segments))
	for i, s := range segments {
		if s.wildcard {
			return nil, ErrInvalidKey
		}
		out[i] = s.text
	}
	return out, nil
}

func validTOMLKey(key string) error {
	_, err := tomlSegments(key)
	return err
}

func encodeTOMLKey(seg string) string {
	bare := seg != ""
	for i := 0; i < len(seg); i++ {
		bare = bare && isBareKey(seg[i])
	}
	if bare {
		return seg
	}
	return encodeTOMLString(seg)
}

func encodeTOMLString(v string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range v {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// tomlLocate resolves an edit path against the document: the entry to
// replace (nil when the key is missing) or the refusal of D46.
func (doc *tomlDoc) locate(path []string) (*tomlEntry, error) {
	for _, h := range doc.headers {
		switch {
		case h.array && hasPrefix(path, h.path):
			return nil, fail("key inside an [[array]] table")
		case hasPrefix(h.path, path):
			return nil, fail("table at the last segment")
		}
	}
	var found *tomlEntry
	for i := range doc.entries {
		e := &doc.entries[i]
		switch {
		case equalPath(e.path, path):
			switch {
			case e.array:
				return nil, fail("key inside an [[array]] table")
			case e.kind == tomlMultiline:
				return nil, fail("key holds a multi-line string")
			case e.kind == tomlArray || e.kind == tomlInline:
				return nil, fail("container at the last segment")
			}
			found = e
		case hasPrefix(path, e.path):
			return nil, fail("path through a value")
		case hasPrefix(e.path, path):
			return nil, fail("table at the last segment")
		}
	}
	return found, nil
}

// confirmTOML checks in the go-toml/v2 tree that path holds the written
// value.
func confirmTOML(tree map[string]any, path []string, kind, value string) bool {
	var node any = tree
	for _, seg := range path {
		m, ok := node.(map[string]any)
		if !ok {
			return false
		}
		if node, ok = m[seg]; !ok {
			return false
		}
	}
	switch kind {
	case "string":
		v, ok := node.(string)
		return ok && v == value
	case "integer":
		v, ok := node.(int64)
		n, err := strconv.ParseInt(value, 10, 64)
		return ok && err == nil && v == n
	case "boolean":
		v, ok := node.(bool)
		return ok && strconv.FormatBool(v) == value
	}
	return false
}

type tomlWrite struct {
	edit Edit
	path []string
	kind string
}

func applyTOML(ctx context.Context, content []byte, edits []Edit) ([]byte, error) {
	if bytes.HasPrefix(content, []byte(utf8BOM)) {
		return nil, fail("toml file starts with a byte order mark")
	}
	doc, err := scanTOML(ctx, content)
	if err != nil {
		return nil, err
	}
	snapshot := map[string]string{}
	for _, e := range doc.entries {
		if !e.array && (e.kind == tomlScalar || e.kind == tomlString) {
			parts := make([]string, len(e.path))
			for i, p := range e.path {
				parts[i] = escapeSegment(p)
			}
			snapshot[strings.Join(parts, ".")] = e.text
		}
	}
	chosen := winners(edits, func(e Edit) string {
		if segments, err := tomlSegments(e.Key); err == nil {
			parts := make([]string, len(segments))
			for i, p := range segments {
				parts[i] = escapeSegment(p)
			}
			return strings.Join(parts, ".")
		}
		return e.Key
	}, func(k string) (string, bool) {
		v, ok := snapshot[k]
		return v, ok
	})
	var writes []tomlWrite
	var splices []splice
	type newTable struct {
		splice int
		lines  strings.Builder
	}
	newTables := map[string]*newTable{}
	size, keys := len(content), doc.keys
	add := func(key string, sp splice) error {
		size += sp.size()
		if size > MaxFileBytes {
			return keyFail(key, fail("result too large"))
		}
		sp.order, sp.key = len(splices), key
		splices = append(splices, sp)
		return nil
	}
	for _, edit := range chosen {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path, err := tomlSegments(edit.Key)
		if err != nil {
			return nil, keyFail(edit.Key, fail("invalid key"))
		}
		kind, err := scalarKind(edit)
		if err != nil {
			return nil, keyFail(edit.Key, err)
		}
		literal := edit.Value
		if kind == "string" {
			literal = encodeTOMLString(edit.Value)
		}
		entry, err := doc.locate(path)
		if err != nil {
			return nil, keyFail(edit.Key, err)
		}
		writes = append(writes, tomlWrite{edit: edit, path: path, kind: kind})
		if entry != nil {
			if (entry.kind == tomlString) == (kind == "string") && entry.text == edit.Value {
				continue // nothing changes
			}
			if err := add(edit.Key, splice{start: entry.vStart, end: entry.vEnd, text: literal}); err != nil {
				return nil, err
			}
			continue
		}
		keys += len(path)
		table, name := path[:len(path)-1], path[len(path)-1]
		line := encodeTOMLKey(name) + " = " + literal + doc.newline
		if at := doc.insertAt(table, len(content)); at >= 0 {
			pre := ""
			if at > 0 && content[at-1] != '\n' {
				pre = doc.newline
			}
			if err := add(edit.Key, splice{start: at, end: at, pre: pre, text: line}); err != nil {
				return nil, err
			}
			continue
		}
		parts := make([]string, len(table))
		for i, p := range table {
			parts[i] = encodeTOMLKey(p)
		}
		header := "[" + strings.Join(parts, ".") + "]"
		if t, ok := newTables[header]; ok {
			size += len(line)
			if size > MaxFileBytes {
				return nil, keyFail(edit.Key, fail("result too large"))
			}
			t.lines.WriteString(line)
			continue
		}
		prefix := ""
		if len(content) > 0 {
			if content[len(content)-1] != '\n' {
				prefix = doc.newline
			}
			prefix += doc.newline
		}
		t := &newTable{splice: len(splices)}
		t.lines.WriteString(line)
		if err := add(edit.Key, splice{start: len(content), end: len(content), pre: prefix + header + doc.newline, text: line}); err != nil {
			return nil, err
		}
		newTables[header] = t
	}
	for _, t := range newTables {
		splices[t.splice].text = t.lines.String()
	}
	if len(splices) == 0 {
		return content, nil
	}
	out := spliceTOML(content, splices, len(splices), size)
	if bytes.Equal(out, content) {
		return content, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// go-toml/v2 cannot be interrupted and its duplicate-key tracking is
	// quadratic in the keys of the document, so the re-parse runs only below
	// maxTOMLKeys (rv0134 H3; see the constant for the measurement).
	if keys > maxTOMLKeys {
		return nil, fail("toml file has too many keys to re-parse")
	}
	// D46: the result must re-parse with go-toml/v2 and hold every written
	// value; otherwise the edit is refused and the file stays unchanged.
	var tree map[string]any
	if err := toml.Unmarshal(out, &tree); err != nil {
		return nil, keyFail(refusedTOMLKey(ctx, content, splices), fail("re-parse refused the result"))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, w := range writes {
		if !confirmTOML(tree, w.path, w.kind, w.edit.Value) {
			return nil, keyFail(w.edit.Key, fail("re-parse does not confirm the edit"))
		}
	}
	return out, nil
}

// maxTOMLKeys bounds the keys (key segments of entries, header path
// segments and inline-table keys) of a file that is re-parsed. Measured on
// 2026-11-27 (Apple silicon, go-toml/v2 v2.4.3; toml.Unmarshal is quadratic
// in sibling keys): 5 000 keys ~28 ms, 10 000 ~120 ms, 20 000 ~400 ms, and
// about 7× that in a -race build. A refused re-parse adds at most 7 parses
// (bisection over ≤ 128 edits). 2 000 keys keep the worst allowed file far
// under the 2 s per file of D46 even on a host several times slower.
const maxTOMLKeys = 2000

// spliceTOML applies the splices of the first n edits (by order); size is
// the projected size of the full result, already within MaxFileBytes.
func spliceTOML(content []byte, splices []splice, n, size int) []byte {
	var chosen []splice
	for _, s := range splices {
		if s.order < n {
			chosen = append(chosen, s)
		}
	}
	sort.SliceStable(chosen, func(i, j int) bool {
		if chosen[i].start != chosen[j].start {
			return chosen[i].start < chosen[j].start
		}
		return chosen[i].order < chosen[j].order
	})
	return writeSplices(content, chosen, size).Bytes()
}

// refusedTOMLKey names the edit whose splice first makes the re-parse fail,
// by bisection over the edit order (at most 7 parses for 128 edits); at the
// file's deadline it names the best candidate so far.
func refusedTOMLKey(ctx context.Context, content []byte, splices []splice) string {
	keyOf := make([]string, len(splices))
	for _, s := range splices {
		keyOf[s.order] = s.key
	}
	lo, hi := 1, len(splices) // the prefix of hi splices fails
	for lo < hi && ctx.Err() == nil {
		mid := (lo + hi) / 2
		var tree map[string]any
		if toml.Unmarshal(spliceTOML(content, splices, mid, len(content)), &tree) != nil {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return keyOf[hi-1]
}

// insertAt is the offset where a missing key of table goes: after the last
// entry of the table's section, else after its header; the root table ends
// before the first header. -1 when the table has no [table] header.
func (doc *tomlDoc) insertAt(table []string, size int) int {
	header := -1
	at := -1
	if len(table) == 0 {
		at = size
		if len(doc.headers) > 0 {
			at = doc.headers[0].start
		}
	} else {
		for i, h := range doc.headers {
			if !h.array && equalPath(h.path, table) {
				header, at = i, h.lineEnd
			}
		}
		if header < 0 {
			return -1
		}
	}
	last := -1
	for _, e := range doc.entries {
		if e.header == header {
			last = e.lineEnd
		}
	}
	if last >= 0 {
		return last
	}
	return at
}
