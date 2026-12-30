package configfile

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
)

// The toml editor (SPEC-0014 D17, D46, D54). An own scanner reads the file
// into a tree of its tables, arrays and values with the bytes they span; an
// edit replaces only the bytes of one scalar or adds a line, so comments and
// layout are kept. A key is a dot path (splitTreePath). `name[n]` is the n-th
// `[[name]]` table or the n-th element of an array value, and the keys below
// it are those of its section, its sub-tables or its inline table. A dotted
// key matches only its literal dotted form: the header that a new key next to
// it would need is refused by the re-parse. A key that holds a multi-line
// string, an array or a table fails, and so does an index outside an array.
//
// A missing key is added to its `[table]`, `[[table]]` element or inline
// table; a new table is appended to the file, or to its `[[table]]` element.
// `name[0]` creates a missing array with one element. The result is re-parsed
// with go-toml/v2 and every written value is confirmed there; a refusal fails
// the edit.

type tomlValueKind int

const (
	tomlScalar tomlValueKind = iota + 1
	tomlString
	tomlMultiline
	tomlArray  // an array value
	tomlTables // the elements of [[name]] headers
	tomlInline
	tomlTable // the root, a [name] table, an element of tomlTables, or implied by a longer path
)

// tomlNode is a value or a table. The nodes that edits create are in the same
// tree; they have no position in the file.
type tomlNode struct {
	kind   tomlValueKind
	parent *tomlNode
	name   string // empty for the elements of an array
	text   string // decoded string or scalar literal
	// start and end span the value in the file.
	start, end int

	elements []*tomlNode
	members  map[string]*tomlNode
	// added are the created members in edit order.
	added []string

	created bool
	// section marks a table with its own header (or the root). Its new keys go
	// to insert: after its last key, else after its header.
	section bool
	insert  int
	// last is the end of an inline table's last value, 0 if it is empty; for an
	// element of tomlTables it is the end of its last section.
	last int
}

type tomlDoc struct {
	ctx      context.Context
	content  []byte
	root     *tomlNode
	keys     int // key segments, header segments and inline-table keys
	newline  string
	size     int // of the content with the written values
	splices  []splice
	extended []*tomlNode // nodes of the file with added members
}

// set defines a member. A later definition of the same name wins: such a file
// is invalid, and the re-parse refuses it as soon as an edit changes it.
func (n *tomlNode) set(name string, child *tomlNode) {
	if n.members == nil {
		n.members = map[string]*tomlNode{}
	}
	child.parent, child.name = n, name
	n.members[name] = child
}

// table returns the table at path below n and defines what is missing. As in
// a header, the name of a table array is its last element.
func (n *tomlNode) table(path []string) *tomlNode {
	for _, name := range path {
		child := n.members[name]
		if child != nil && child.kind == tomlTables {
			child = child.elements[len(child.elements)-1]
		}
		if child == nil || child.kind != tomlTable {
			child = &tomlNode{kind: tomlTable}
			n.set(name, child)
		}
		n = child
	}
	return n
}

// element appends an element for the header [[path]].
func (n *tomlNode) element(path []string) *tomlNode {
	n = n.table(path[:len(path)-1])
	name := path[len(path)-1]
	array := n.members[name]
	if array == nil || array.kind != tomlTables {
		array = &tomlNode{kind: tomlTables}
		n.set(name, array)
	}
	e := &tomlNode{kind: tomlTable, parent: array}
	array.elements = append(array.elements, e)
	return e
}

// closeSection records the end of the section of n for the elements around it.
func (n *tomlNode) closeSection() {
	for p := n; p.parent != nil; p = p.parent {
		if p.parent.kind == tomlTables {
			p.last = n.insert
		}
	}
}

type tomlScanner struct {
	ctx   context.Context
	b     []byte
	pos   int
	nodes int // values
	keys  int // names in keys and headers; each one makes at most two nodes of the tree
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
		if s.keys++; s.keys > MaxNodes {
			return nil, fail("too many toml keys")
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

func (s *tomlScanner) value(depth int) (*tomlNode, error) {
	if depth > MaxDepth {
		return nil, fail("toml too deep")
	}
	s.nodes++
	if s.nodes > MaxNodes {
		return nil, fail("too many toml nodes")
	}
	if s.nodes%1024 == 0 {
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
	}
	n := &tomlNode{start: s.pos}
	var err error
	switch {
	case s.peek(`"""`):
		n.kind = tomlMultiline
		err = s.multiline(`"""`)
	case s.peek("'''"):
		n.kind = tomlMultiline
		err = s.multiline("'''")
	case s.peek(`"`):
		n.kind = tomlString
		n.text, err = s.basicString()
	case s.peek("'"):
		n.kind = tomlString
		n.text, err = s.literalString()
	case s.peek("["):
		n.kind = tomlArray
		err = s.list("]", func() error {
			e, err := s.value(depth + 1)
			if err == nil {
				e.parent = n
				n.elements = append(n.elements, e)
			}
			return err
		})
	case s.peek("{"):
		n.kind = tomlInline
		err = s.list("}", func() error {
			v, err := s.keyValue(n, depth+1)
			if err == nil {
				n.last = v.end
			}
			return err
		})
	default:
		n.kind = tomlScalar
		n.text, err = s.scalar()
	}
	n.end = s.pos
	return n, err
}

// list scans the comma-separated items of an array or an inline table.
func (s *tomlScanner) list(closing string, item func() error) error {
	s.pos++ // [ or {
	for {
		if err := s.skipFill(); err != nil {
			return err
		}
		if s.peek(closing) {
			s.pos++
			return nil
		}
		if err := item(); err != nil {
			return err
		}
		if err := s.skipFill(); err != nil {
			return err
		}
		switch {
		case s.peek(","):
			s.pos++
		case s.peek(closing):
		default:
			return errTOML
		}
	}
}

// keyValue scans `key = value` and defines it in table.
func (s *tomlScanner) keyValue(table *tomlNode, depth int) (*tomlNode, error) {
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
	v, err := s.value(depth)
	if err != nil {
		return nil, err
	}
	table.table(keys[:len(keys)-1]).set(keys[len(keys)-1], v)
	return v, nil
}

func (s *tomlScanner) scalar() (string, error) {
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
		return "", errTOML
	}
	return string(s.b[start:s.pos]), nil
}

func scanTOML(ctx context.Context, content []byte) (*tomlDoc, error) {
	if !utf8.Valid(content) {
		return nil, fail("toml file is not UTF-8")
	}
	s := &tomlScanner{ctx: ctx, b: content}
	doc := &tomlDoc{ctx: ctx, content: content, size: len(content), newline: "\n"}
	if i := bytes.IndexByte(content, '\n'); i > 0 && content[i-1] == '\r' {
		doc.newline = "\r\n"
	}
	// New root keys go before the first header, else to the end of the file.
	doc.root = &tomlNode{kind: tomlTable, section: true, insert: -1}
	table := doc.root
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
			if doc.root.insert < 0 {
				doc.root.insert = len(content)
			}
			table.closeSection()
			doc.keys = s.keys
			return doc, nil
		}
		switch {
		case s.peek("#"), s.peek("\n"), s.peek("\r"):
			if err := s.lineTail(); err != nil {
				return nil, err
			}
		case s.peek("["):
			opening, closing := "[", "]"
			if s.peek("[[") {
				opening, closing = "[[", "]]"
			}
			s.pos += len(opening)
			path, err := s.key()
			if err != nil {
				return nil, err
			}
			if !s.peek(closing) {
				return nil, errTOML
			}
			s.pos += len(closing)
			if err := s.lineTail(); err != nil {
				return nil, err
			}
			if doc.root.insert < 0 {
				doc.root.insert = lineStart
			}
			table.closeSection()
			if closing == "]]" {
				table = doc.root.element(path)
			} else {
				table = doc.root.table(path)
			}
			table.section, table.insert = true, s.pos
		default:
			if _, err := s.keyValue(table, 1); err != nil {
				return nil, err
			}
			if err := s.lineTail(); err != nil {
				return nil, err
			}
			table.insert = s.pos
		}
	}
}

// tomlSegments splits a toml key: names and `name[n]`, no wildcards.
func tomlSegments(key string) ([]segment, error) {
	segments, err := splitTreePath(key)
	if err != nil {
		return nil, err
	}
	for i, s := range segments {
		if s.wildcard || (i == 0 && s.array) {
			return nil, ErrInvalidKey
		}
	}
	return segments, nil
}

func validTOMLKey(key string) error {
	_, err := tomlSegments(key)
	return err
}

// tomlPath is the same text for every spelling of a path.
func tomlPath(segments []segment) string {
	var b strings.Builder
	for i, s := range segments {
		switch {
		case s.array:
			b.WriteString("[" + strconv.Itoa(s.index) + "]")
			continue
		case i > 0:
			b.WriteByte('.')
		}
		b.WriteString(escapeTreeSegment(s.text))
	}
	return b.String()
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

// child returns the member or element of n that s names, nil if a member is
// missing.
func (n *tomlNode) child(s segment) (*tomlNode, error) {
	switch n.kind {
	case tomlTable, tomlInline:
		if s.array {
			return nil, fail("array index on a table")
		}
		return n.members[s.text], nil
	case tomlArray, tomlTables:
		if !s.array {
			return nil, fail("key of an array")
		}
		if s.index >= len(n.elements) {
			return nil, fail("array index out of range")
		}
		return n.elements[s.index], nil
	}
	return nil, fail("path through a value")
}

// lookup returns the text of the scalar at path in the file as read.
func (d *tomlDoc) lookup(path string) (string, bool) {
	segments, err := tomlSegments(path)
	if err != nil {
		return "", false
	}
	n := d.root
	for _, s := range segments {
		if n, err = n.child(s); err != nil || n == nil {
			return "", false
		}
	}
	return n.text, n.kind == tomlScalar || n.kind == tomlString
}

// write sets the value at segments; literal is its TOML text. The change is
// recorded and written by render.
func (d *tomlDoc) write(segments []segment, kind, value, literal string) error {
	n := d.root
	for i, s := range segments {
		child, err := n.child(s)
		if err != nil {
			return err
		}
		if child == nil {
			if err := d.grow(len(literal)); err != nil {
				return err
			}
			d.keys += len(segments)
			return d.create(n, segments[i:], &tomlNode{kind: tomlScalar, text: literal, created: true})
		}
		n = child
	}
	switch {
	case n.kind == tomlMultiline:
		return fail("key holds a multi-line string")
	case n.kind != tomlScalar && n.kind != tomlString:
		return fail("container at the last segment")
	case (n.kind == tomlString) == (kind == "string") && n.text == value:
		return nil // nothing changes
	}
	if err := d.grow(len(literal) - (n.end - n.start)); err != nil {
		return err
	}
	d.splices = append(d.splices, splice{start: n.start, end: n.end, text: literal})
	return nil
}

// grow stops before the edits hold more than the largest result.
func (d *tomlDoc) grow(n int) error {
	if d.size += n; d.size > MaxFileBytes {
		return fail("result too large")
	}
	return nil
}

// create adds leaf below n at the missing path rest.
func (d *tomlDoc) create(n *tomlNode, rest []segment, leaf *tomlNode) error {
	child := leaf
	for i := len(rest) - 1; i > 0; i-- {
		parent := &tomlNode{kind: tomlTable, created: true}
		if s := rest[i]; !s.array {
			parent.add(s.text, child)
		} else if s.index == 0 {
			parent.kind, parent.elements = tomlArray, []*tomlNode{child}
		} else {
			return fail("array index out of range")
		}
		child = parent
	}
	if !n.created && len(n.added) == 0 {
		d.extended = append(d.extended, n)
	}
	n.add(rest[0].text, child)
	return nil
}

func (n *tomlNode) add(name string, child *tomlNode) {
	n.set(name, child)
	n.added = append(n.added, name)
}

// hasHeader reports whether a created node is written as a [table] or a
// [[table]]; every other one is the value of a key.
func (n *tomlNode) hasHeader() bool {
	return n.kind == tomlTable || (n.kind == tomlArray && n.elements[0].kind == tomlTable)
}

// value is the text of a created node as a value.
func (n *tomlNode) value() string {
	switch n.kind {
	case tomlArray:
		return "[" + n.elements[0].value() + "]"
	case tomlTable:
		return "{" + n.items("", " ") + " }"
	}
	return n.text
}

// items are the created members of an inline table; each one follows sep and
// a blank, and first replaces the separator of the first one.
func (n *tomlNode) items(first, blank string) string {
	var b strings.Builder
	sep := first
	for _, name := range n.added {
		b.WriteString(sep + blank + encodeTOMLKey(name) + " = " + n.members[name].value())
		sep = ","
	}
	return b.String()
}

// lines are the created keys of a table without those that have a header.
func (d *tomlDoc) lines(n *tomlNode) string {
	var b strings.Builder
	for _, name := range n.added {
		if child := n.members[name]; !child.hasHeader() {
			b.WriteString(encodeTOMLKey(name) + " = " + child.value() + d.newline)
		}
	}
	return b.String()
}

// section writes a table with the created keys of n and its created
// sub-tables. always writes the header even without keys.
func (d *tomlDoc) section(b *strings.Builder, path []string, n *tomlNode, always bool) {
	opening, closing := "[", "]"
	if n.kind == tomlArray {
		n, always = n.elements[0], true
		opening, closing = "[[", "]]"
	}
	if lines := d.lines(n); always || lines != "" {
		if len(d.content) > 0 {
			b.WriteString(d.newline)
		}
		b.WriteString(opening + strings.Join(path, ".") + closing + d.newline + lines)
	}
	d.subsections(b, path, n)
}

func (d *tomlDoc) subsections(b *strings.Builder, path []string, n *tomlNode) {
	for _, name := range n.added {
		if child := n.members[name]; child.hasHeader() {
			d.section(b, append(path[:len(path):len(path)], encodeTOMLKey(name)), child, false)
		}
	}
}

// header returns the names in the header of a table of the file, and the
// offset for new tables below it: the end of the innermost [[table]] element,
// since a later header would mean a later element, else the end of the file.
func (d *tomlDoc) header(n *tomlNode) (path []string, at int) {
	at = -1
	for ; n.parent != nil; n = n.parent {
		if n.parent.kind != tomlTables {
			path = append(path, encodeTOMLKey(n.name))
		} else if at < 0 {
			at = n.last
		}
	}
	slices.Reverse(path)
	if at < 0 {
		at = len(d.content)
	}
	return path, at
}

// render returns the content with every write.
func (d *tomlDoc) render() ([]byte, error) {
	unterminated := len(d.content) > 0 && d.content[len(d.content)-1] != '\n'
	insert := func(at int, text string) {
		if text == "" {
			return
		}
		if at == len(d.content) && unterminated {
			text, unterminated = d.newline+text, false
		}
		d.splices = append(d.splices, splice{start: at, end: at, text: text})
	}
	// At the same offset the keys of a table come before new tables.
	for _, n := range d.extended {
		switch {
		case n.kind == tomlInline && n.last > 0:
			insert(n.last, n.items(",", " "))
		case n.kind == tomlInline:
			text := n.items("", " ")
			if d.content[n.start+1] == '}' {
				text += " "
			}
			insert(n.start+1, text)
		case n.section:
			insert(n.insert, d.lines(n))
		}
	}
	for _, n := range d.extended {
		if n.kind == tomlInline {
			continue
		}
		var b strings.Builder
		path, at := d.header(n)
		if n.section {
			d.subsections(&b, path, n)
		} else {
			d.section(&b, path, n, false)
		}
		insert(at, b.String())
	}
	if err := d.ctx.Err(); err != nil {
		return nil, err
	}
	size := len(d.content)
	for i := range d.splices {
		size += d.splices[i].size()
	}
	if size > MaxFileBytes {
		return nil, fail("result too large")
	}
	sort.SliceStable(d.splices, func(i, j int) bool { return d.splices[i].start < d.splices[j].start })
	return writeSplices(d.content, d.splices, size).Bytes(), nil
}

// confirmTOML checks in the go-toml/v2 tree that path holds the written
// value.
func confirmTOML(tree map[string]any, path []segment, kind, value string) bool {
	var node any = tree
	for _, s := range path {
		if s.array {
			list, ok := node.([]any)
			if !ok || s.index >= len(list) {
				return false
			}
			node = list[s.index]
			continue
		}
		m, ok := node.(map[string]any)
		if !ok {
			return false
		}
		if node, ok = m[s.text]; !ok {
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
	key     string
	path    []segment
	kind    string
	value   string
	literal string
}

// patch writes the edits into a freshly scanned document.
func (d *tomlDoc) patch(writes []tomlWrite) ([]byte, error) {
	for _, w := range writes {
		if err := d.ctx.Err(); err != nil {
			return nil, err
		}
		if err := d.write(w.path, w.kind, w.value, w.literal); err != nil {
			return nil, keyFail(w.key, err)
		}
	}
	return d.render()
}

func applyTOML(ctx context.Context, content []byte, edits []Edit) ([]byte, error) {
	if bytes.HasPrefix(content, []byte(utf8BOM)) {
		return nil, fail("toml file starts with a byte order mark")
	}
	doc, err := scanTOML(ctx, content)
	if err != nil {
		return nil, err
	}
	chosen, err := winners(ctx, edits, func(e Edit) string {
		segments, err := tomlSegments(e.Key)
		if err != nil {
			return e.Key
		}
		return tomlPath(segments)
	}, doc.lookup)
	if err != nil {
		return nil, err
	}
	writes := make([]tomlWrite, len(chosen))
	for i, e := range chosen {
		path, err := tomlSegments(e.Key)
		if err != nil {
			return nil, keyFail(e.Key, fail("invalid key"))
		}
		kind, err := scalarKind(e)
		if err != nil {
			return nil, keyFail(e.Key, err)
		}
		writes[i] = tomlWrite{key: e.Key, path: path, kind: kind, value: e.Value, literal: e.Value}
		if kind == "string" {
			writes[i].literal = encodeTOMLString(e.Value)
		}
	}
	out, err := doc.patch(writes)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(out, content) {
		return content, nil
	}
	// go-toml/v2 cannot be interrupted and its duplicate-key tracking is
	// quadratic in the keys of the document, so the re-parse runs only below
	// maxTOMLKeys (rv0134 H3; see the constant for the measurement).
	if doc.keys > maxTOMLKeys {
		return nil, fail("toml file has too many keys to re-parse")
	}
	if err := reparseTOML(ctx, content, out, writes); err != nil {
		return nil, err
	}
	return out, nil
}

// reparseTOML is D46: the result out must read with go-toml/v2 and hold every
// written value; otherwise the edit is refused and the file stays unchanged.
func reparseTOML(ctx context.Context, content, out []byte, writes []tomlWrite) error {
	var tree map[string]any
	if err := toml.Unmarshal(out, &tree); err != nil {
		return keyFail(refusedTOMLKey(ctx, content, writes), fail("re-parse refused the result"))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, w := range writes {
		if !confirmTOML(tree, w.path, w.kind, w.value) {
			return keyFail(w.key, fail("re-parse does not confirm the edit"))
		}
	}
	return nil
}

// maxTOMLKeys bounds the keys (key segments of entries, header path
// segments and inline-table keys) of a file that is re-parsed. Measured on
// 2026-11-27 (Apple silicon, go-toml/v2 v2.4.3; toml.Unmarshal is quadratic
// in sibling keys): 5 000 keys ~28 ms, 10 000 ~120 ms, 20 000 ~400 ms, and
// about 7× that in a -race build. A refused re-parse adds at most 7 parses
// (bisection over ≤ 128 edits). 2 000 keys keep the worst allowed file far
// under the 2 s per file of D46 even on a host several times slower.
const maxTOMLKeys = 2000

// refusedTOMLKey names the edit that first makes the re-parse fail, by
// bisection over the edit order (at most 7 parses for 128 edits); at the
// file's deadline it names the best candidate so far.
func refusedTOMLKey(ctx context.Context, content []byte, writes []tomlWrite) string {
	refused := func(n int) bool {
		doc, err := scanTOML(ctx, content)
		if err != nil {
			return true
		}
		out, err := doc.patch(writes[:n])
		if err != nil || bytes.Equal(out, content) {
			return err != nil
		}
		var tree map[string]any
		return toml.Unmarshal(out, &tree) != nil
	}
	lo, hi := 1, len(writes) // the first hi writes are refused
	for lo < hi && ctx.Err() == nil {
		mid := (lo + hi) / 2
		if refused(mid) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return writes[hi-1].key
}
