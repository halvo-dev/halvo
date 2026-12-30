package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/shared/strictjson"

	"go.yaml.in/yaml/v4"
)

// Limits of import parsing (SPEC-0002 § Limits, S-07).
const (
	MaxSourceBytes   = 2 << 20 // the exportEgg bound, so every export imports back (ADR-0048 §1.5)
	MaxDepth         = 32
	MaxNodes         = 25000 // the export of the largest valid egg has about 22 000 (ADR-0048 §1.5)
	MaxEmbeddedBytes = 256 << 10
	MaxSafeInteger   = 1<<53 - 1
	MaxRules         = 64
	MaxRuleBytes     = 2 << 10              // a pattern in a rule has its own bound, MaxPatternBytes
	MaxInValues      = format.MaxEnumValues // an in: rule becomes the values of an enum
	MaxIssues        = 500
	Deadline         = 2 * time.Second
)

// Kind is the kind of a tree node.
type Kind uint8

// Node kinds.
const (
	Null Kind = iota
	Bool
	Number
	String
	Array
	Object
)

// Node is one node of the ordered source tree: object members keep their
// source order (it decides the default image and startup command).
type Node struct {
	Kind  Kind
	Bool  bool
	Text  string // String value, or the source text of a Number
	Int   int64  // Number: the value when IsInt
	IsInt bool
	Items []*Node  // Array
	Keys  []string // Object, in source order
	Vals  []*Node  // Object, parallel to Keys
}

// Get returns the member key of an object, or nil.
func (n *Node) Get(key string) *Node {
	if n == nil || n.Kind != Object {
		return nil
	}
	for i, k := range n.Keys {
		if k == key {
			return n.Vals[i]
		}
	}
	return nil
}

// Has reports whether an object has the member key (also when it is null).
func (n *Node) Has(key string) bool {
	if n == nil || n.Kind != Object {
		return false
	}
	for _, k := range n.Keys {
		if k == key {
			return true
		}
	}
	return false
}

// Str returns the string value of a String node.
func (n *Node) Str() (string, bool) {
	if n == nil || n.Kind != String {
		return "", false
	}
	return n.Text, true
}

// SourceError is a source that fails parsing or a limit (§ Behavior 3.2):
// egg_source_invalid with a fixed detail naming the rule, never source text.
type SourceError struct{ Detail string }

func (e *SourceError) Error() string { return "importer: " + e.Detail }

func invalid(detail string) error { return &SourceError{Detail: detail} }

// budget is shared by every parse of one import: the node count and the
// deadline are cumulative over embedded JSON strings.
type budget struct {
	nodes    int
	deadline time.Time
	now      func() time.Time
	ticks    int
}

var errDeadline = invalid("The import took longer than 2 s.")

// tick checks the deadline every 64 calls (cheap enough inside loops).
func (b *budget) tick() error {
	b.ticks++
	if b.ticks%64 == 0 {
		return b.check()
	}
	return nil
}

// check checks the deadline at once, before a step that takes long by itself.
func (b *budget) check() error {
	if !b.now().Before(b.deadline) {
		return errDeadline
	}
	return nil
}

func (b *budget) node(depth int) error {
	if depth > MaxDepth {
		return invalid("The source is nested deeper than 32 levels.")
	}
	b.nodes++
	if b.nodes > MaxNodes {
		return invalid("The source has more than 25000 nodes.")
	}
	return b.tick()
}

// checkText is the strict text rule: valid UTF-8 and no NUL.
func checkText(data []byte) error {
	if !utf8.Valid(data) {
		return invalid("The source is not valid UTF-8.")
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return invalid("The source contains a NUL byte.")
	}
	return nil
}

// parseJSON decodes data as exactly one JSON value into an ordered tree;
// depth is the depth of the position the value takes (1 for a source).
// strictjson refuses duplicate keys, invalid UTF-8 and lone surrogates; the
// budget bounds the depth and the node count of the whole import.
func parseJSON(data []byte, depth int, b *budget) (*Node, error) {
	if err := checkText(data); err != nil {
		return nil, err
	}
	// The budget's depth check comes first; strictjson's bound is the same
	// for containers and only a backstop.
	dec, err := strictjson.NewDecoder(data, strictjson.Limits{MaxDepth: max(1, MaxDepth-depth+1)})
	if err != nil {
		return nil, malformedJSON(err)
	}
	n, err := jsonValue(dec, depth, b)
	if err != nil {
		return nil, err
	}
	if err := dec.End(); err != nil {
		return nil, invalid("The JSON source has trailing data.")
	}
	return n, nil
}

func malformedJSON(err error) error {
	var se *SourceError
	switch {
	case errors.As(err, &se):
		return err
	case errors.Is(err, strictjson.ErrDuplicate):
		return invalid("Duplicate keys are not allowed.")
	case errors.Is(err, strictjson.ErrTooDeep):
		return invalid("The source is nested deeper than 32 levels.")
	}
	return invalid("The source is not valid JSON.")
}

func jsonValue(dec *strictjson.Decoder, depth int, b *budget) (*Node, error) {
	if err := b.node(depth); err != nil {
		return nil, err
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, malformedJSON(err)
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := &Node{Kind: Object}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, malformedJSON(err)
				}
				key, _ := kt.(string)
				if strings.ContainsRune(key, 0) {
					return nil, invalid("The source contains a NUL character.")
				}
				v, err := jsonValue(dec, depth+1, b)
				if err != nil {
					return nil, err
				}
				n.Keys, n.Vals = append(n.Keys, key), append(n.Vals, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, malformedJSON(err)
			}
			return n, nil
		case '[':
			n := &Node{Kind: Array}
			for dec.More() {
				v, err := jsonValue(dec, depth+1, b)
				if err != nil {
					return nil, err
				}
				n.Items = append(n.Items, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, malformedJSON(err)
			}
			return n, nil
		}
		return nil, invalid("The source is not valid JSON.")
	case string:
		if strings.ContainsRune(t, 0) {
			return nil, invalid("The source contains a NUL character.")
		}
		return &Node{Kind: String, Text: t}, nil
	case bool:
		return &Node{Kind: Bool, Bool: t}, nil
	case nil:
		return &Node{Kind: Null}, nil
	case json.Number:
		return number(t.String())
	}
	return nil, invalid("The source is not valid JSON.")
}

// number keeps integers within ±(2^53 − 1); a larger integer is rejected, a
// finite fraction is kept as text.
func number(text string) (*Node, error) {
	if i, err := strconv.ParseInt(text, 10, 64); err == nil {
		if i > MaxSafeInteger || i < -MaxSafeInteger {
			return nil, invalid("An integer is outside ±(2^53 − 1).")
		}
		return &Node{Kind: Number, Text: text, Int: i, IsInt: true}, nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return nil, invalid("A number is outside the allowed range.")
	}
	if f == math.Trunc(f) && !strings.ContainsAny(text, ".eE") {
		return nil, invalid("An integer is outside ±(2^53 − 1).")
	}
	if f == math.Trunc(f) && math.Abs(f) > MaxSafeInteger {
		return nil, invalid("An integer is outside ±(2^53 − 1).")
	}
	return &Node{Kind: Number, Text: text}, nil
}

// parseYAML decodes data as exactly one YAML document; anchors, aliases,
// merge keys, explicit tags, duplicate keys and non-scalar keys are
// rejected outright (D8).
func parseYAML(data []byte, b *budget) (*Node, error) {
	if err := checkText(data); err != nil {
		return nil, err
	}
	if flowDepth(data) > MaxDepth {
		return nil, invalid("The source is nested deeper than 32 levels.")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, invalid("The YAML source is empty.")
		}
		return nil, yamlError(err)
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return nil, invalid("The YAML source must hold exactly one document.")
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, invalid("The YAML source must hold exactly one document.")
	}
	return yamlValue(doc.Content[0], 1, b)
}

// flowDepth is a cheap scan of YAML flow nesting ([ and { outside quotes,
// comments and block scalars), so a deeply nested flow document is rejected
// before the YAML parser builds it. The text of a block scalar (an install
// script) is skipped: its quotes and brackets are not YAML structure. The
// scan is only a pre-check; a document that misleads it still meets the
// parser's own limit, and the tree walk enforces the exact depth.
func flowDepth(data []byte) int {
	depth, maxDepth := 0, 0
	var quote byte
	for len(data) > 0 {
		line := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line, data = data[:i], data[i+1:]
		} else {
			data = nil
		}
		if quote == 0 && depth == 0 {
			if indent, ok := blockScalar(line); ok {
				data = skipBlockScalar(data, indent)
				continue
			}
		}
	scan:
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case quote == '"' && c == '\\':
				i++ // the escaped character never closes the string
			case quote == '\'' && c == '\'' && i+1 < len(line) && line[i+1] == '\'':
				i++ // '' is an escaped quote
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case (c == '\'' || c == '"') && tokenStart(line, i):
				quote = c
			case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
				break scan
			case c == '[' || c == '{':
				depth++
				maxDepth = max(maxDepth, depth)
			case (c == ']' || c == '}') && depth > 0:
				depth--
			}
		}
	}
	return maxDepth
}

// tokenStart reports whether a quote at line[i] opens a quoted scalar: one
// inside a plain scalar (don't) is text.
func tokenStart(line []byte, i int) bool {
	return i == 0 || bytes.IndexByte([]byte(" \t[]{},:"), line[i-1]) >= 0
}

var blockHeader = regexp.MustCompile(`^((?:[ ]|-[ ])*)(?:[^#'"\[{][^#]*:[ ]+|"(?:[^"\\]|\\.)*":[ ]+|'[^']*':[ ]+)?[|>][-+0-9]{0,2}[ ]*(?:[ ]#.*)?\r?$`)

// blockScalar reports whether line introduces a literal or folded block
// scalar, and the indentation of the node that holds it; the scalar's lines
// are indented deeper.
func blockScalar(line []byte) (int, bool) {
	trimmed := bytes.TrimRight(line, " \t\r")
	if len(trimmed) == 0 || !bytes.ContainsAny(trimmed, "|>") {
		return 0, false
	}
	m := blockHeader.FindSubmatch(line)
	if m == nil {
		return 0, false
	}
	if c := line[len(m[1])]; c == '|' || c == '>' {
		// "- |": the scalar is the sequence entry itself.
		return max(0, bytes.LastIndexByte(m[1], '-')), true
	}
	return len(m[1]), true
}

func skipBlockScalar(data []byte, indent int) []byte {
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		line := data
		if end >= 0 {
			line = data[:end]
		}
		text := bytes.TrimLeft(line, " ")
		if len(bytes.TrimSpace(line)) > 0 && len(line)-len(text) <= indent {
			return data
		}
		if end < 0 {
			return nil
		}
		data = data[end+1:]
	}
	return nil
}

func yamlError(err error) error {
	if strings.Contains(err.Error(), "max depth") {
		return invalid("The source is nested deeper than 32 levels.")
	}
	if strings.Contains(err.Error(), "alias") {
		return invalid("YAML aliases are not allowed.")
	}
	return invalid("The source is not valid YAML.")
}

func yamlValue(y *yaml.Node, depth int, b *budget) (*Node, error) {
	if err := b.node(depth); err != nil {
		return nil, err
	}
	switch {
	case y.Kind == yaml.AliasNode:
		return nil, invalid("YAML aliases are not allowed.")
	case y.Anchor != "":
		return nil, invalid("YAML anchors are not allowed.")
	case y.Style&yaml.TaggedStyle != 0:
		return nil, invalid("Explicit YAML tags are not allowed.")
	}
	switch y.Kind {
	case yaml.MappingNode:
		if len(y.Content)%2 != 0 {
			return nil, invalid("The source is not valid YAML.")
		}
		n := &Node{Kind: Object}
		seen := map[string]bool{}
		for i := 0; i < len(y.Content); i += 2 {
			k, v := y.Content[i], y.Content[i+1]
			if k.Kind == yaml.AliasNode {
				return nil, invalid("YAML aliases are not allowed.")
			}
			if k.Kind != yaml.ScalarNode {
				return nil, invalid("YAML keys must be scalars.")
			}
			if k.Anchor != "" {
				return nil, invalid("YAML anchors are not allowed.")
			}
			if k.Style&yaml.TaggedStyle != 0 {
				return nil, invalid("Explicit YAML tags are not allowed.")
			}
			if k.Tag == "!!merge" || (k.Value == "<<" && k.Style == 0) {
				return nil, invalid("YAML merge keys are not allowed.")
			}
			if seen[k.Value] {
				return nil, invalid("Duplicate keys are not allowed.")
			}
			if strings.ContainsRune(k.Value, 0) {
				return nil, invalid("The source contains a NUL character.")
			}
			seen[k.Value] = true
			if err := b.node(depth + 1); err != nil {
				return nil, err
			}
			b.nodes-- // the key is not a node of the tree, only budgeted
			val, err := yamlValue(v, depth+1, b)
			if err != nil {
				return nil, err
			}
			n.Keys, n.Vals = append(n.Keys, k.Value), append(n.Vals, val)
		}
		return n, nil
	case yaml.SequenceNode:
		n := &Node{Kind: Array}
		for _, c := range y.Content {
			v, err := yamlValue(c, depth+1, b)
			if err != nil {
				return nil, err
			}
			n.Items = append(n.Items, v)
		}
		return n, nil
	case yaml.ScalarNode:
		if strings.ContainsRune(y.Value, 0) {
			return nil, invalid("The source contains a NUL character.")
		}
		switch y.Tag {
		case "!!null":
			return &Node{Kind: Null}, nil
		case "!!bool":
			switch strings.ToLower(y.Value) {
			case "true":
				return &Node{Kind: Bool, Bool: true}, nil
			case "false":
				return &Node{Kind: Bool, Bool: false}, nil
			}
			return &Node{Kind: String, Text: y.Value}, nil
		case "!!int":
			i, err := strconv.ParseInt(strings.ReplaceAll(y.Value, "_", ""), 0, 64)
			if err != nil || i > MaxSafeInteger || i < -MaxSafeInteger {
				return nil, invalid("An integer is outside ±(2^53 − 1).")
			}
			return &Node{Kind: Number, Text: strconv.FormatInt(i, 10), Int: i, IsInt: true}, nil
		case "!!float":
			// The same numeric rules as JSON (number): finite, and an
			// integer-valued float within ±(2^53 − 1).
			v := strings.ToLower(strings.TrimLeft(y.Value, "+-"))
			if v == ".inf" || v == ".nan" {
				return nil, invalid("A number is outside the allowed range.")
			}
			return number(strings.ReplaceAll(y.Value, "_", ""))
		default:
			return &Node{Kind: String, Text: y.Value}, nil
		}
	}
	return nil, invalid("The source is not valid YAML.")
}
