package configfile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/strictjson"
)

// jnode is an ordered JSON tree; scalars keep their JSON literal.
type jnode struct {
	kind  nodeKind
	keys  []string
	vals  map[string]*jnode
	elems []*jnode
	str   string // decoded string value
	isStr bool
	raw   string // literal of numbers, booleans and null
}

type jsonTree struct{}

func (jsonTree) kind(n *jnode) nodeKind { return n.kind }
func (jsonTree) member(n *jnode, k string) (*jnode, bool) {
	v, ok := n.vals[k]
	return v, ok
}
func (jsonTree) members(n *jnode) iter.Seq2[string, *jnode] {
	return func(yield func(string, *jnode) bool) {
		for _, k := range n.keys {
			if !yield(k, n.vals[k]) {
				return
			}
		}
	}
}
func (jsonTree) elements(n *jnode) []*jnode { return n.elems }
func (jsonTree) setMember(n *jnode, k string, v *jnode) {
	if _, ok := n.vals[k]; !ok {
		n.keys = append(n.keys, k)
	}
	n.vals[k] = v
}
func (jsonTree) setElement(n *jnode, i int, v *jnode) { n.elems[i] = v }
func (jsonTree) newObject() *jnode                    { return &jnode{kind: kindObject, vals: map[string]*jnode{}} }
func (jsonTree) newArray(element *jnode) *jnode {
	return &jnode{kind: kindArray, elems: []*jnode{element}}
}
func (jsonTree) newScalar(kind, value string) *jnode {
	if kind == "string" {
		return &jnode{kind: kindScalar, str: value, isStr: true}
	}
	return &jnode{kind: kindScalar, raw: value}
}
func (jsonTree) scalarText(n *jnode) (string, bool) {
	if n.kind == kindNull {
		return "", false
	}
	if n.isStr {
		return n.str, true
	}
	return n.raw, true
}

type jsonDecoder struct {
	ctx   context.Context
	dec   *strictjson.Decoder
	nodes int
}

func decodeJSON(ctx context.Context, content []byte) (*jnode, error) {
	if !utf8.Valid(content) {
		return nil, fail("JSON is not UTF-8")
	}
	if len(bytes.TrimSpace(content)) == 0 {
		return jsonTree{}.newObject(), nil
	}
	// strictjson bounds the nesting of containers at MaxDepth and refuses
	// duplicate keys, lone surrogates and trailing data.
	dec, err := strictjson.NewDecoder(content, strictjson.Limits{MaxDepth: MaxDepth})
	if err != nil {
		return nil, fail("JSON syntax")
	}
	d := &jsonDecoder{ctx: ctx, dec: dec}
	n, err := d.value()
	if err != nil {
		return nil, err
	}
	if err = d.dec.End(); err != nil {
		return nil, fail("trailing JSON data")
	}
	return n, nil
}

func jsonFail(err error) error {
	switch {
	case errors.Is(err, strictjson.ErrTooDeep):
		return fail("JSON too deep")
	case errors.Is(err, strictjson.ErrDuplicate):
		return fail("duplicate JSON key")
	}
	return fail("JSON syntax")
}

func (d *jsonDecoder) value() (*jnode, error) {
	if d.nodes++; d.nodes > MaxNodes {
		return nil, fail("JSON has too many nodes")
	}
	if d.nodes%1024 == 0 {
		if err := d.ctx.Err(); err != nil {
			return nil, err
		}
	}
	tok, err := d.dec.Token()
	if err != nil {
		return nil, jsonFail(err)
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			n := jsonTree{}.newObject()
			for d.dec.More() {
				kt, err := d.dec.Token()
				if err != nil {
					return nil, jsonFail(err)
				}
				k, _ := kt.(string)
				child, err := d.value()
				if err != nil {
					return nil, err
				}
				n.keys = append(n.keys, k)
				n.vals[k] = child
			}
			if _, err := d.dec.Token(); err != nil {
				return nil, jsonFail(err)
			}
			return n, nil
		case '[':
			n := &jnode{kind: kindArray}
			for d.dec.More() {
				child, err := d.value()
				if err != nil {
					return nil, err
				}
				n.elems = append(n.elems, child)
			}
			if _, err := d.dec.Token(); err != nil {
				return nil, jsonFail(err)
			}
			return n, nil
		}
		return nil, fail("JSON syntax")
	case string:
		return &jnode{kind: kindScalar, str: v, isStr: true}, nil
	case json.Number:
		return &jnode{kind: kindScalar, raw: v.String()}, nil
	case bool:
		if v {
			return &jnode{kind: kindScalar, raw: "true"}, nil
		}
		return &jnode{kind: kindScalar, raw: "false"}, nil
	case nil:
		return &jnode{kind: kindNull, raw: "null"}, nil
	}
	return nil, fail("JSON syntax")
}

func quoteJSON(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func encodeJSON(ctx context.Context, n *jnode, indent int, out *bytes.Buffer) error {
	if out.Len() > MaxFileBytes {
		return fail("result too large")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pad := strings.Repeat("  ", indent+1)
	end := strings.Repeat("  ", indent)
	switch n.kind {
	case kindObject:
		if len(n.keys) == 0 {
			out.WriteString("{}")
			return nil
		}
		out.WriteString("{\n")
		for i, k := range n.keys {
			out.WriteString(pad + quoteJSON(k) + ": ")
			if err := encodeJSON(ctx, n.vals[k], indent+1, out); err != nil {
				return err
			}
			if i < len(n.keys)-1 {
				out.WriteByte(',')
			}
			out.WriteByte('\n')
		}
		out.WriteString(end + "}")
	case kindArray:
		if len(n.elems) == 0 {
			out.WriteString("[]")
			return nil
		}
		out.WriteString("[\n")
		for i, e := range n.elems {
			out.WriteString(pad)
			if err := encodeJSON(ctx, e, indent+1, out); err != nil {
				return err
			}
			if i < len(n.elems)-1 {
				out.WriteByte(',')
			}
			out.WriteByte('\n')
		}
		out.WriteString(end + "]")
	default:
		if n.isStr {
			out.WriteString(quoteJSON(n.str))
		} else {
			out.WriteString(n.raw)
		}
	}
	return nil
}

func applyJSON(ctx context.Context, content []byte, edits []Edit) ([]byte, error) {
	snapshot, err := decodeJSON(ctx, content)
	if err != nil {
		return nil, err
	}
	working, err := decodeJSON(ctx, content)
	if err != nil {
		return nil, err
	}
	if err = applyTree[*jnode](ctx, jsonTree{}, snapshot, working, edits); err != nil {
		return nil, err
	}
	var before, out bytes.Buffer
	if err = encodeJSON(ctx, snapshot, 0, &before); err != nil {
		return nil, err
	}
	if err = encodeJSON(ctx, working, 0, &out); err != nil {
		return nil, err
	}
	if bytes.Equal(before.Bytes(), out.Bytes()) {
		return content, nil // no edit changed a value: the file is not rewritten
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}
