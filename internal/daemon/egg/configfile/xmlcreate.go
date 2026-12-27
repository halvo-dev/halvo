package configfile

import (
	"context"
	"encoding/xml"
	"slices"
	"strings"
)

// xmlNew is an element that edits create. Its texts are already escaped.
type xmlNew struct {
	name     string
	text     string
	written  bool // an edit decides the text
	attrs    []xmlNewAttr
	children []*xmlNew
}

type xmlNewAttr struct{ name, value string }

// xmlCreator collects the elements that the edits of one file create, so that
// edits below the same missing element share it.
type xmlCreator struct {
	root    *xmlElem
	content string     // set by splices; every indentation is a part of it
	parents []*xmlElem // elements of the file that get children
	// document is the created root element of a document without one.
	document    *xmlNew
	documentKey string
}

// validNewXMLName reports whether the parser reads name again: validXMLName
// also accepts characters and colons that it refuses.
func validNewXMLName(name string) bool {
	tok, err := xml.NewDecoder(strings.NewReader("<" + name + "/>")).RawToken()
	start, ok := tok.(xml.StartElement)
	return err == nil && ok && rawName(start.Name) == name
}

// add sets the text or, with attr, an attribute of the missing element at
// path. The first edit of a target wins.
func (c *xmlCreator) add(key string, path []xmlSegment, attr, value string) error {
	siblings, path, err := c.missing(key, path)
	if err != nil {
		return err
	}
	var n *xmlNew
	for i, s := range path {
		if n, err = child(siblings, s.name); err != nil {
			return err
		}
		if n.written && i < len(path)-1 {
			return fail("element holds text")
		}
		siblings = &n.children
	}
	if attr != "" {
		if slices.ContainsFunc(n.attrs, func(a xmlNewAttr) bool { return a.name == attr }) {
			return nil
		}
		if !validNewXMLName(attr) {
			return fail("invalid attribute name")
		}
		n.attrs = append(n.attrs, xmlNewAttr{name: attr, value: value})
		return nil
	}
	if len(n.children) > 0 {
		return fail("element has child nodes")
	}
	if !n.written {
		n.text, n.written = value, true
	}
	return nil
}

// child returns the created element name of siblings and adds it if needed.
func child(siblings *[]*xmlNew, name string) (*xmlNew, error) {
	for _, n := range *siblings {
		if n.name == name {
			return n, nil
		}
	}
	if !validNewXMLName(name) {
		return nil, fail("invalid element name")
	}
	n := &xmlNew{name: name}
	*siblings = append(*siblings, n)
	return n, nil
}

// missing returns the part of path that is not in the file and the list for
// its first element.
func (c *xmlCreator) missing(key string, path []xmlSegment) (*[]*xmlNew, []xmlSegment, error) {
	if c.root == nil {
		if c.document == nil {
			c.document, c.documentKey = &xmlNew{}, key
		}
		if roots := c.document.children; len(roots) > 0 && roots[0].name != path[0].name {
			return nil, nil, fail("another root element")
		}
		return &c.document.children, path, nil
	}
	if path[0].name != c.root.name {
		return nil, nil, fail("another root element")
	}
	parent, path := c.root, path[1:]
	for len(path) > 0 {
		i := slices.IndexFunc(parent.children, func(e *xmlElem) bool { return e.name == path[0].name })
		if i < 0 {
			break
		}
		parent, path = parent.children[i], path[1:]
	}
	if parent.written || strings.Trim(parent.text.String(), " \t\r\n") != "" {
		return nil, nil, fail("element holds text")
	}
	if len(parent.created) == 0 {
		parent.createdKey = key
		c.parents = append(c.parents, parent)
	}
	return &parent.created, path, nil
}

// xmlLayout is how the children of an element are written: on lines of their
// own with indent, or all on one line.
type xmlLayout struct {
	lines   bool
	newline string
	indent  string // of the children
	unit    string // more for every level below them
	closing string // before the end tag of the element
}

// lineIndent returns the blanks before at if nothing else is on its line. The
// root element counts as the only one on its line.
func (c *xmlCreator) lineIndent(e *xmlElem) (string, bool) {
	line := c.content[strings.LastIndexByte(c.content[:e.tagStart], '\n')+1 : e.tagStart]
	if strings.Trim(line, " \t") == "" {
		return line, true
	}
	return "", e.parent == nil
}

func (c *xmlCreator) newline() string {
	if i := strings.IndexByte(c.content, '\n'); i > 0 && c.content[i-1] == '\r' {
		return "\r\n"
	}
	return "\n"
}

func (c *xmlCreator) layout(e *xmlElem) xmlLayout {
	l := xmlLayout{newline: c.newline(), unit: "  "}
	own, ok := c.lineIndent(e)
	l.closing = own
	if n := len(e.children); n > 0 {
		if l.indent, l.lines = c.lineIndent(e.children[n-1]); !l.lines {
			return l
		}
		if unit, deeper := strings.CutPrefix(l.indent, own); ok && deeper && unit != "" {
			l.unit = unit
		}
		return l
	}
	l.lines = ok
	if e.parent != nil && ok {
		outer, ok := c.lineIndent(e.parent)
		if unit, deeper := strings.CutPrefix(own, outer); ok && deeper && unit != "" {
			l.unit = unit
		}
	}
	l.indent = own + l.unit
	return l
}

// xmlBuilder stops at its limit: the blanks of the file repeat on every new
// line, so the output is bounded while it is built.
type xmlBuilder struct {
	out   strings.Builder
	limit int
	full  bool
}

func (b *xmlBuilder) write(texts ...string) {
	for _, s := range texts {
		if b.full = b.full || b.out.Len()+len(s) > b.limit; b.full {
			return
		}
		b.out.WriteString(s)
	}
}

func (b *xmlBuilder) line(l xmlLayout, depth int) {
	if !l.lines {
		return
	}
	b.write(l.newline, l.indent)
	for range depth {
		b.write(l.unit)
	}
}

func (b *xmlBuilder) element(l xmlLayout, n *xmlNew, depth int) {
	b.write("<", n.name)
	for _, a := range n.attrs {
		b.write(" ", a.name, `="`, a.value, `"`)
	}
	if n.text == "" && len(n.children) == 0 {
		b.write("/>")
		return
	}
	b.write(">", n.text)
	for _, child := range n.children {
		b.line(l, depth+1)
		b.element(l, child, depth+1)
	}
	if len(n.children) > 0 {
		b.line(l, depth)
	}
	b.write("</", n.name, ">")
}

// splices returns the insertions of all created elements into content; they
// add at most limit bytes.
func (c *xmlCreator) splices(ctx context.Context, content []byte, limit int) ([]splice, error) {
	if c.document == nil && len(c.parents) == 0 {
		return nil, nil
	}
	c.content = string(content)
	var out []splice
	if c.document != nil {
		s, ok := c.newDocument(limit)
		if !ok {
			return nil, keyFail(c.documentKey, fail("result too large"))
		}
		out = append(out, s)
	}
	for _, e := range c.parents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s, ok := c.newChildren(e, limit)
		if limit -= s.size(); !ok || limit < 0 {
			return nil, keyFail(e.createdKey, fail("result too large"))
		}
		out = append(out, s)
	}
	return out, nil
}

func (c *xmlCreator) newDocument(limit int) (splice, bool) {
	b := xmlBuilder{limit: limit}
	s := splice{start: len(c.content), end: len(c.content)}
	l := xmlLayout{lines: true, newline: c.newline(), unit: "  "}
	if body := strings.TrimPrefix(c.content, utf8BOM); strings.TrimSpace(body) == "" {
		s.start -= len(body)
		b.write(`<?xml version="1.0" encoding="UTF-8"?>`, l.newline)
	} else if body[len(body)-1] != '\n' {
		b.write(l.newline)
	}
	b.element(l, c.document.children[0], 0)
	b.write(l.newline)
	s.text = b.out.String()
	return s, !b.full
}

// newChildren adds the children of e after its last node that is not blank, so
// that a comment there stays with its element. The blanks at the end stay as
// well: before the new lines they are the text of the element, but from their
// first line break on they are the line of the end tag.
func (c *xmlCreator) newChildren(e *xmlElem, limit int) (splice, bool) {
	b := xmlBuilder{limit: limit}
	l := c.layout(e)
	inner := c.content[e.tagEnd:e.contentEnd]
	at := len(strings.TrimRight(inner, " \t\r\n"))
	broken := strings.Contains(inner[at:], "\n")
	if len(e.children) == 0 && !broken {
		at = len(inner)
	}
	for _, n := range e.created {
		b.line(l, 0)
		b.element(l, n, 0)
	}
	if len(e.children) == 0 && l.lines && !broken {
		b.write(l.newline, l.closing)
	}
	if e.selfClosing {
		return splice{start: e.tagEnd - 2, end: e.tagEnd, pre: ">", text: b.out.String(), post: "</" + e.name + ">"}, !b.full
	}
	return splice{start: e.tagEnd + at, end: e.tagEnd + at, text: b.out.String()}, !b.full
}
