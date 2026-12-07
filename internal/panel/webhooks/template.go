package webhooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/strictjson"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/shared/units"
)

// Template bounds (D24, D46 (5)).
const (
	MaxTemplateBytes = 16 << 10
	MaxPayloadBytes  = 64 << 10
	MaxTemplateDepth = 32
	MaxTemplateNodes = 4096
	TemplateBudget   = 50 * time.Millisecond
)

// ErrTemplate wraps every refusal of a payload template (parse, bounds,
// placeholders, render result); it maps to webhook_template_invalid.
var ErrTemplate = errors.New("webhooks: invalid payload template")

func utfValid(s string) bool { return utf8.ValidString(s) }

// Template is a parsed payload_template: a JSON document whose string
// values may contain {{path}} placeholders. Object member order is kept.
type Template struct {
	root  *node
	nodes int
}

type nodeKind uint8

const (
	kindObject nodeKind = iota
	kindArray
	kindString
	kindNumber
	kindBool
	kindNull
)

type node struct {
	kind  nodeKind
	keys  []string
	items []*node // object values (parallel to keys) or array items
	str   string  // string value, number text
	b     bool
}

// ParseTemplate parses src: valid UTF-8 JSON of at most 16 KiB, depth ≤ 32,
// ≤ 4 096 nodes, no duplicate object keys, no U+0000 (D59), nothing after
// the document.
func ParseTemplate(src string) (*Template, error) {
	if len(src) > MaxTemplateBytes || !utf8.ValidString(src) || strings.Contains(src, "\x00") {
		return nil, fmt.Errorf("%w: size or encoding", ErrTemplate)
	}
	// strictjson refuses duplicate keys, lone surrogates and trailing data;
	// parse keeps D59's per-value depth and node bounds.
	dec, err := strictjson.NewDecoder([]byte(src), strictjson.Limits{MaxDepth: MaxTemplateDepth})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTemplate, err)
	}
	t := &Template{}
	root, err := t.parse(dec, 1)
	if err != nil {
		return nil, err
	}
	if err := dec.End(); err != nil {
		return nil, fmt.Errorf("%w: trailing data", ErrTemplate)
	}
	t.root = root
	return t, nil
}

func (t *Template) parse(dec *strictjson.Decoder, depth int) (*node, error) {
	if depth > MaxTemplateDepth {
		return nil, fmt.Errorf("%w: too deep", ErrTemplate)
	}
	t.nodes++
	if t.nodes > MaxTemplateNodes {
		return nil, fmt.Errorf("%w: too many nodes", ErrTemplate)
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%w: syntax", ErrTemplate)
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			n := &node{kind: kindObject}
			for dec.More() {
				kt, err := dec.Token()
				if errors.Is(err, strictjson.ErrDuplicate) {
					return nil, fmt.Errorf("%w: duplicate or invalid key", ErrTemplate)
				}
				k, ok := kt.(string)
				if err != nil || !ok {
					return nil, fmt.Errorf("%w: syntax", ErrTemplate)
				}
				if strings.ContainsRune(k, 0) {
					return nil, fmt.Errorf("%w: duplicate or invalid key", ErrTemplate)
				}
				child, err := t.parse(dec, depth+1)
				if err != nil {
					return nil, err
				}
				n.keys = append(n.keys, k)
				n.items = append(n.items, child)
			}
			if _, err := dec.Token(); err != nil {
				return nil, fmt.Errorf("%w: syntax", ErrTemplate)
			}
			return n, nil
		case '[':
			n := &node{kind: kindArray}
			for dec.More() {
				child, err := t.parse(dec, depth+1)
				if err != nil {
					return nil, err
				}
				n.items = append(n.items, child)
			}
			if _, err := dec.Token(); err != nil {
				return nil, fmt.Errorf("%w: syntax", ErrTemplate)
			}
			return n, nil
		}
	case string:
		if strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("%w: U+0000", ErrTemplate)
		}
		return &node{kind: kindString, str: v}, nil
	case json.Number:
		// A number literal must fit a float64: receivers decode JSON numbers
		// as doubles, and a value like 1E700 would fail every one of them.
		if _, err := strconv.ParseFloat(v.String(), 64); err != nil {
			return nil, fmt.Errorf("%w: number out of range", ErrTemplate)
		}
		return &node{kind: kindNumber, str: v.String()}, nil
	case bool:
		return &node{kind: kindBool, b: v}, nil
	case nil:
		return &node{kind: kindNull}, nil
	}
	return nil, fmt.Errorf("%w: syntax", ErrTemplate)
}

// placeholder grammar: {{path}} with path [a-z0-9_.]+ (catalog keys and the
// fixed envelope paths); anything else between braces stays literal text.
func validPath(p string) bool {
	if p == "" || len(p) > 128 {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if !pathChar(c) {
			return false
		}
	}
	return true
}

func pathChar(c byte) bool {
	return c == '.' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z'
}

// segments splits a template string into literal text and placeholder
// paths, in order. It is the only scanner: values substituted later are
// never scanned (single pass, D24).
type segment struct {
	text string
	path string // set for a placeholder
}

func scan(s string) []segment {
	var out []segment
	for {
		i := strings.Index(s, "{{")
		if i < 0 {
			if s != "" {
				out = append(out, segment{text: s})
			}
			return out
		}
		j := strings.Index(s[i+2:], "}}")
		if j < 0 {
			out = append(out, segment{text: s})
			return out
		}
		path := s[i+2 : i+2+j]
		if !validPath(path) {
			// Not a placeholder: keep "{{" literal and continue after it.
			out = append(out, segment{text: s[:i+2]})
			s = s[i+2:]
			continue
		}
		if i > 0 {
			out = append(out, segment{text: s[:i]})
		}
		out = append(out, segment{path: path})
		s = s[i+2+j+2:]
	}
}

// Placeholders returns every placeholder path of the template.
func (t *Template) Placeholders() []string {
	var out []string
	var walk func(n *node)
	walk = func(n *node) {
		switch n.kind {
		case kindString:
			for _, seg := range scan(n.str) {
				if seg.path != "" && !slices.Contains(out, seg.path) {
					out = append(out, seg.path)
				}
			}
		case kindObject, kindArray:
			for _, c := range n.items {
				walk(c)
			}
		}
	}
	walk(t.root)
	slices.Sort(out)
	return out
}

// CheckPlaceholders refuses a placeholder that no subscribed event offers
// (the D24 allowlist generated from the catalog).
func (t *Template) CheckPlaceholders(events []genactivity.Name) error {
	allowed := map[string]bool{}
	for _, e := range events {
		paths, _ := genactivity.TemplatePlaceholders(e)
		for _, p := range paths {
			allowed[p] = true
		}
	}
	for _, p := range t.Placeholders() {
		if !allowed[p] {
			return fmt.Errorf("%w: unknown placeholder %s", ErrTemplate, p)
		}
	}
	return nil
}

// Values are the placeholder values of one delivery: the regular payload's
// scalar paths and properties.<key> (strings, int64/json.Number, bool,
// []string, nil).
type Values map[string]any

// Render substitutes the placeholders of every string value in one pass and
// marshals the document once (D46 (5)). A string that is exactly one
// placeholder takes the value's JSON type; otherwise the value's text is
// interpolated (lists joined by ", ", null as the empty string). Paths the
// event does not offer render as null or the empty string. The result is
// valid JSON of at most 64 KiB; it is never evaluated again. now bounds the
// render to TemplateBudget (nil disables the clock check).
func (t *Template) Render(values Values, now func() time.Time) ([]byte, error) {
	r := renderer{values: values, now: now}
	if now != nil {
		r.deadline = now().Add(TemplateBudget)
	}
	if err := r.write(t.root); err != nil {
		return nil, err
	}
	if r.buf.Len() > MaxPayloadBytes {
		return nil, fmt.Errorf("%w: rendered payload exceeds %s", ErrTemplate, units.Bound(MaxPayloadBytes))
	}
	if !json.Valid(r.buf.Bytes()) {
		return nil, fmt.Errorf("%w: rendered payload is not JSON", ErrTemplate)
	}
	return r.buf.Bytes(), nil
}

type renderer struct {
	buf      bytes.Buffer
	values   Values
	now      func() time.Time
	deadline time.Time
	visited  int
}

func (r *renderer) check() error {
	r.visited++
	if r.buf.Len() > MaxPayloadBytes {
		return fmt.Errorf("%w: rendered payload exceeds %s", ErrTemplate, units.Bound(MaxPayloadBytes))
	}
	if r.now != nil && (r.visited == 1 || r.visited%64 == 0) && r.now().After(r.deadline) {
		return fmt.Errorf("%w: render budget exceeded", ErrTemplate)
	}
	return nil
}

func (r *renderer) encode(v any) error {
	raw, err := genactivity.CanonicalJSON(v)
	if err != nil {
		return fmt.Errorf("%w: value", ErrTemplate)
	}
	r.buf.Write(raw)
	return nil
}

func (r *renderer) write(n *node) error {
	if err := r.check(); err != nil {
		return err
	}
	switch n.kind {
	case kindObject:
		r.buf.WriteByte('{')
		for i, k := range n.keys {
			if i > 0 {
				r.buf.WriteByte(',')
			}
			if err := r.encode(k); err != nil {
				return err
			}
			r.buf.WriteByte(':')
			if err := r.write(n.items[i]); err != nil {
				return err
			}
		}
		r.buf.WriteByte('}')
	case kindArray:
		r.buf.WriteByte('[')
		for i, c := range n.items {
			if i > 0 {
				r.buf.WriteByte(',')
			}
			if err := r.write(c); err != nil {
				return err
			}
		}
		r.buf.WriteByte(']')
	case kindString:
		// Every string node is checked against the budget too (F9).
		if r.now != nil && r.now().After(r.deadline) {
			return fmt.Errorf("%w: render budget exceeded", ErrTemplate)
		}
		segs := scan(n.str)
		if len(segs) == 1 && segs[0].path != "" {
			return r.encode(r.values[segs[0].path])
		}
		var sb strings.Builder
		for _, s := range segs {
			if s.path == "" {
				sb.WriteString(s.text)
				continue
			}
			sb.WriteString(text(r.values[s.path]))
			if sb.Len() > MaxPayloadBytes {
				return fmt.Errorf("%w: rendered payload exceeds %s", ErrTemplate, units.Bound(MaxPayloadBytes))
			}
		}
		return r.encode(sb.String())
	case kindNumber:
		r.buf.WriteString(n.str)
	case kindBool:
		if n.b {
			r.buf.WriteString("true")
		} else {
			r.buf.WriteString("false")
		}
	case kindNull:
		r.buf.WriteString("null")
	}
	return nil
}

func text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case []string:
		return strings.Join(x, ", ")
	case []any:
		parts := make([]string, 0, len(x))
		for _, p := range x {
			parts = append(parts, text(p))
		}
		return strings.Join(parts, ", ")
	default:
		return fmt.Sprint(x)
	}
}
