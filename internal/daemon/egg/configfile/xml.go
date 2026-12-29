package configfile

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The xml editor (SPEC-0014 D17, D46). The file is read as an encoding/xml
// token stream; DTDs and every other directive are refused, so no entity is
// ever declared or expanded (only the five predefined entities and character
// references exist). The editor rewrites only the bytes of a matched
// element's text or of a matched attribute value; everything else (comments,
// processing instructions, layout, namespace prefixes) is kept byte for byte.
//
// A key is a dot path (dotpath.go escaping) of element names from the root
// element, names as written (with their prefix); `*` matches every element
// at its level. A last segment `@name` is an attribute of the matched
// elements; a missing attribute is added. Element text is set only on an
// element without child elements, comments or processing instructions.
//
// A path that matches no element creates what is missing, as Wings does: it
// follows the first element of each name and adds the rest at the end of the
// last one it finds, on lines of their own if the file is written that way. A
// document without a root element gets one, but never a second. A path with a
// wildcard and an edit with a condition create nothing. An element that holds
// text gets no child elements.

type xmlAttr struct {
	name       string
	value      string // decoded
	start, end int    // value bytes between the quotes
}

type xmlElem struct {
	name        string
	parent      *xmlElem
	tagStart    int
	tagEnd      int // after `>` of the start tag
	selfClosing bool
	contentEnd  int // start of the end tag
	attrs       []xmlAttr
	children    []*xmlElem
	text        strings.Builder
	mixed       bool // comments or processing instructions inside
	index       int  // document order, the identity of a target
	written     bool // an edit decides the text
	created     []*xmlNew
	createdKey  string // the first edit that creates a child
}

type xmlSegment struct {
	name     string
	wildcard bool
	attr     bool
}

func validXMLName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_' || r == ':' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r >= 0x80:
		case i > 0 && (r == '-' || r == '.' || (r >= '0' && r <= '9')):
		default:
			return false
		}
	}
	return utf8.ValidString(s)
}

// splitXMLPath splits an xml key: element names or `*`, and an optional last
// `@attribute` after at least one element segment.
func splitXMLPath(key string) ([]xmlSegment, error) {
	segments, err := splitPath(key)
	if err != nil {
		return nil, err
	}
	out := make([]xmlSegment, 0, len(segments))
	for i, s := range segments {
		switch {
		case s.wildcard:
			out = append(out, xmlSegment{wildcard: true})
		case strings.HasPrefix(s.text, "@"):
			if i == 0 || i != len(segments)-1 || !validXMLName(s.text[1:]) {
				return nil, ErrInvalidKey
			}
			out = append(out, xmlSegment{name: s.text[1:], attr: true})
		case validXMLName(s.text):
			out = append(out, xmlSegment{name: s.text})
		default:
			return nil, ErrInvalidKey
		}
	}
	return out, nil
}

func rawName(n xml.Name) string {
	if n.Space != "" {
		return n.Space + ":" + n.Local
	}
	return n.Local
}

// scanTag finds the value spans of the attributes in a start tag.
func scanTag(tag []byte, base int) ([]xmlAttr, bool) {
	i := 1 // after `<`
	for i < len(tag) && !isXMLSpace(tag[i]) && tag[i] != '>' && tag[i] != '/' {
		i++
	}
	var attrs []xmlAttr
	for {
		for i < len(tag) && isXMLSpace(tag[i]) {
			i++
		}
		if i >= len(tag) {
			return nil, false
		}
		if tag[i] == '>' || tag[i] == '/' {
			return attrs, true
		}
		start := i
		for i < len(tag) && !isXMLSpace(tag[i]) && tag[i] != '=' {
			i++
		}
		name := string(tag[start:i])
		for i < len(tag) && isXMLSpace(tag[i]) {
			i++
		}
		if i >= len(tag) || tag[i] != '=' {
			return nil, false
		}
		i++
		for i < len(tag) && isXMLSpace(tag[i]) {
			i++
		}
		if i >= len(tag) || (tag[i] != '"' && tag[i] != '\'') {
			return nil, false
		}
		q := tag[i]
		i++
		end := bytes.IndexByte(tag[i:], q)
		if end < 0 {
			return nil, false
		}
		attrs = append(attrs, xmlAttr{name: name, start: base + i, end: base + i + end})
		i += end + 1
	}
}

func isXMLSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

// parseXML reads the document and returns its root element, nil if there is
// none.
func parseXML(ctx context.Context, content []byte) (*xmlElem, error) {
	if !utf8.Valid(content) {
		return nil, fail("xml file is not UTF-8")
	}
	d := xml.NewDecoder(bytes.NewReader(content))
	d.Strict = true
	var (
		root  *xmlElem
		stack []*xmlElem
		nodes int
	)
	for n := 0; ; n++ {
		if n%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		start := int(d.InputOffset())
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fail("xml syntax error")
		}
		end := int(d.InputOffset())
		// Every token counts toward the node limit (rv0134 L4).
		nodes++
		if nodes > MaxNodes {
			return nil, fail("too many xml nodes")
		}
		var top *xmlElem
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if top == nil && root != nil {
				return nil, fail("more than one root element")
			}
			if len(stack) >= MaxDepth {
				return nil, fail("xml too deep")
			}
			nodes += len(t.Attr)
			if nodes > MaxNodes {
				return nil, fail("too many xml nodes")
			}
			tag := content[start:end]
			attrs, ok := scanTag(tag, start)
			if !ok || len(attrs) != len(t.Attr) {
				return nil, fail("xml start tag")
			}
			seen := map[string]bool{}
			for i, a := range t.Attr {
				if attrs[i].name != rawName(a.Name) || seen[attrs[i].name] {
					return nil, fail("xml attribute")
				}
				seen[attrs[i].name] = true
				attrs[i].value = a.Value
			}
			e := &xmlElem{name: rawName(t.Name), tagStart: start, tagEnd: end, attrs: attrs, index: nodes,
				selfClosing: bytes.HasSuffix(tag, []byte("/>"))}
			if top != nil {
				e.parent = top
				top.children = append(top.children, e)
			} else {
				root = e
			}
			stack = append(stack, e)
		case xml.EndElement:
			if top == nil || top.name != rawName(t.Name) {
				return nil, fail("xml end tag does not match")
			}
			if top.selfClosing {
				top.contentEnd = top.tagEnd
			} else {
				top.contentEnd = start
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if top == nil {
				if start == 0 {
					t = bytes.TrimPrefix(t, []byte(utf8BOM))
				}
				if len(bytes.Trim(t, " \t\r\n")) > 0 {
					return nil, fail("text outside the root element")
				}
				continue
			}
			top.text.Write(t)
			if top.text.Len() > MaxFileBytes {
				return nil, fail("xml text too large")
			}
		case xml.Comment, xml.ProcInst:
			if top != nil {
				top.mixed = true
			}
		case xml.Directive:
			return nil, fail("xml directive (DTD) refused")
		}
	}
	if len(stack) > 0 {
		return nil, fail("xml document incomplete")
	}
	return root, nil
}

// xmlTarget is one matched element (attr == "") or attribute.
type xmlTarget struct {
	elem *xmlElem
	attr string
}

func (t xmlTarget) id() string { return strconv.Itoa(t.elem.index) + "@" + t.attr }

func (t xmlTarget) current() (string, bool) {
	if t.attr == "" {
		if len(t.elem.children) > 0 || t.elem.mixed {
			return "", false
		}
		return t.elem.text.String(), true
	}
	for _, a := range t.elem.attrs {
		if a.name == t.attr {
			return a.value, true
		}
	}
	return "", false
}

func matchXML(root *xmlElem, segments []xmlSegment) []xmlTarget {
	level := []*xmlElem{}
	if root != nil && (segments[0].wildcard || segments[0].name == root.name) {
		level = append(level, root)
	}
	rest := segments[1:]
	attr := ""
	if n := len(rest); n > 0 && rest[n-1].attr {
		attr = rest[n-1].name
		rest = rest[:n-1]
	}
	for _, s := range rest {
		var next []*xmlElem
		for _, e := range level {
			for _, c := range e.children {
				if s.wildcard || c.name == s.name {
					next = append(next, c)
				}
			}
		}
		level = next
	}
	out := make([]xmlTarget, 0, len(level))
	for _, e := range level {
		out = append(out, xmlTarget{elem: e, attr: attr})
	}
	return out
}

func escapeXML(value string, attr bool) (string, error) {
	var b strings.Builder
	for _, r := range value {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"' && attr:
			b.WriteString("&quot;")
		case r == '\'' && attr:
			b.WriteString("&apos;")
		case r == '\r', attr && (r == '\n' || r == '\t'):
			b.WriteString("&#x" + strconv.FormatInt(int64(r), 16) + ";")
		case r == '\t' || r == '\n' || (r >= 0x20 && r <= 0xD7FF) || (r >= 0xE000 && r <= 0xFFFD) || r >= 0x10000:
			b.WriteRune(r)
		default:
			return "", fail("value has a character XML cannot hold")
		}
	}
	return b.String(), nil
}

// splice replaces content[start:end] with pre+text+post. Shared parts (the
// escaped value) are one string per edit, not per target.
type splice struct {
	start, end int
	pre, post  string
	text       string
	order      int
}

// writeSplices writes content with the sorted splices; size is the
// projected output size, already within MaxFileBytes.
func writeSplices(content []byte, splices []splice, size int) *bytes.Buffer {
	var out bytes.Buffer
	out.Grow(size)
	pos := 0
	for _, s := range splices {
		out.Write(content[pos:s.start])
		out.WriteString(s.pre)
		out.WriteString(s.text)
		out.WriteString(s.post)
		pos = s.end
	}
	out.Write(content[pos:])
	return &out
}

func (s splice) size() int { return len(s.pre) + len(s.text) + len(s.post) - (s.end - s.start) }

func applyXML(ctx context.Context, content []byte, edits []Edit) ([]byte, error) {
	root, err := parseXML(ctx, content)
	if err != nil {
		return nil, err
	}
	type planned struct {
		edit   Edit
		regex  *regexEdit
		index  int // of the edit
		target xmlTarget
		// create is the path of a missing target; target has only its attribute.
		create []xmlSegment
	}
	created := &xmlCreator{root: root}
	var expanded []planned
	for i, e := range edits {
		segments, err := splitXMLPath(e.Key)
		if err != nil {
			return nil, keyFail(e.Key, fail("invalid key"))
		}
		regex, err := compileRegexEdit(e)
		if err != nil {
			return nil, keyFail(e.Key, err)
		}
		targets := matchXML(root, segments)
		if len(targets) == 0 && !e.conditional() && !slices.ContainsFunc(segments, func(s xmlSegment) bool { return s.wildcard }) {
			p := planned{edit: e, index: i, create: segments}
			if last := segments[len(segments)-1]; last.attr {
				p.target.attr, p.create = last.name, segments[:len(segments)-1]
			}
			expanded = append(expanded, p)
		}
		for _, t := range targets {
			expanded = append(expanded, planned{edit: e, regex: regex, index: i, target: t})
		}
		if len(expanded) > MaxNodes {
			return nil, keyFail(e.Key, fail("too many targets"))
		}
	}
	decided := map[string]bool{}
	var splices []splice
	// The escaped value is built once per edit, and the projected output size
	// is checked before every splice, so memory stays bounded by input plus
	// output however many elements match (rv0134 H2).
	type escaped struct {
		done       bool
		text, attr string
		err        error
	}
	cache := make([]escaped, len(edits))
	escape := func(p planned) (string, error) {
		if p.regex != nil { // every target has its own value
			return escapeXML(p.edit.Value, p.target.attr != "")
		}
		c := &cache[p.index]
		if !c.done {
			c.done = true
			if c.text, c.err = escapeXML(p.edit.Value, false); c.err == nil {
				c.attr, c.err = escapeXML(p.edit.Value, true)
			}
		}
		if p.target.attr != "" {
			return c.attr, c.err
		}
		return c.text, c.err
	}
	size := len(content)
	values := 0 // bytes of the values in created elements
	add := func(key string, s splice) error {
		size += s.size()
		if size > MaxFileBytes {
			return keyFail(key, fail("result too large"))
		}
		s.order = len(splices)
		splices = append(splices, s)
		return nil
	}
	for _, p := range expanded {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if p.create != nil {
			value, err := escape(p)
			if err == nil {
				err = created.add(p.edit.Key, p.create, p.target.attr, value)
			}
			if values += len(value); err == nil && size+values > MaxFileBytes {
				err = fail("result too large")
			}
			if err != nil {
				return nil, keyFail(p.edit.Key, err)
			}
			continue
		}
		id := p.target.id()
		if decided[id] {
			continue
		}
		if p.edit.conditional() {
			v, ok := p.target.current()
			if !ok {
				continue
			}
			value, applies, err := p.edit.evaluate(p.regex, v)
			if err != nil {
				return nil, keyFail(p.edit.Key, err)
			}
			if !applies {
				continue
			}
			p.edit.Value = value
		}
		decided[id] = true
		e := p.target.elem
		if p.target.attr == "" {
			if len(e.created) > 0 {
				return nil, keyFail(p.edit.Key, fail("element has child nodes"))
			}
			e.written = true
		}
		if v, ok := p.target.current(); ok && v == p.edit.Value {
			continue // nothing changes
		}
		if p.target.attr == "" {
			if len(e.children) > 0 || e.mixed {
				return nil, keyFail(p.edit.Key, fail("element has child nodes"))
			}
			text, err := escape(p)
			if err != nil {
				return nil, keyFail(p.edit.Key, err)
			}
			s := splice{start: e.tagEnd, end: e.contentEnd, text: text}
			if e.selfClosing {
				s = splice{start: e.tagEnd - 2, end: e.tagEnd, pre: ">", text: text, post: "</" + e.name + ">"}
			}
			if err := add(p.edit.Key, s); err != nil {
				return nil, err
			}
			continue
		}
		value, err := escape(p)
		if err != nil {
			return nil, keyFail(p.edit.Key, err)
		}
		found := false
		for _, a := range e.attrs {
			if a.name == p.target.attr {
				found = true
				if err := add(p.edit.Key, splice{start: a.start, end: a.end, text: value}); err != nil {
					return nil, err
				}
			}
		}
		if !found {
			at := e.tagEnd - 1
			if e.selfClosing {
				at = e.tagEnd - 2
			}
			if err := add(p.edit.Key, splice{start: at, end: at, pre: " " + p.target.attr + `="`, text: value, post: `"`}); err != nil {
				return nil, err
			}
		}
	}
	inserted, err := created.splices(ctx, content, MaxFileBytes-size)
	if err != nil {
		return nil, err
	}
	for _, s := range inserted {
		if err := add("", s); err != nil {
			return nil, err
		}
	}
	if root == nil && created.document == nil {
		return nil, fail("xml document incomplete")
	}
	if len(splices) == 0 {
		return content, nil
	}
	// Spans of distinct targets never overlap; an insertion sorts before a
	// replacement that starts at the same offset.
	sort.SliceStable(splices, func(i, j int) bool {
		a, b := splices[i], splices[j]
		if a.start != b.start {
			return a.start < b.start
		}
		if (a.start == a.end) != (b.start == b.end) {
			return a.start == a.end
		}
		return a.order < b.order
	})
	out := writeSplices(content, splices, size)
	if bytes.Equal(out.Bytes(), content) {
		return content, nil
	}
	// The result must read again within every limit.
	if _, err := parseXML(ctx, out.Bytes()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
