package configfile

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
	"go.yaml.in/yaml/v4/plugin/loaderlimits"
)

type yamlTree struct{}

func (yamlTree) kind(n *yaml.Node) nodeKind {
	switch n.Kind {
	case yaml.MappingNode:
		return kindObject
	case yaml.SequenceNode:
		return kindArray
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return kindNull
		}
		return kindScalar
	}
	return kindNull
}
func (yamlTree) member(n *yaml.Node, k string) (*yaml.Node, bool) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == k {
			return n.Content[i+1], true
		}
	}
	return nil, false
}
func (yamlTree) members(n *yaml.Node) iter.Seq2[string, *yaml.Node] {
	return func(yield func(string, *yaml.Node) bool) {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !yield(n.Content[i].Value, n.Content[i+1]) {
				return
			}
		}
	}
}
func (yamlTree) elements(n *yaml.Node) []*yaml.Node { return n.Content }
func (yamlTree) setMember(n *yaml.Node, k string, v *yaml.Node) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == k {
			old := n.Content[i+1]
			// Keep comments attached to the replaced value.
			v.HeadComment, v.LineComment, v.FootComment = old.HeadComment, old.LineComment, old.FootComment
			n.Content[i+1] = v
			return
		}
	}
	if len(n.Content) == 0 {
		// "{}" is the only spelling of an empty mapping; members added to it
		// are written in block style.
		n.Style &^= yaml.FlowStyle
	}
	n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, v)
}
func (yamlTree) setElement(n *yaml.Node, i int, v *yaml.Node) {
	old := n.Content[i]
	v.HeadComment, v.LineComment, v.FootComment = old.HeadComment, old.LineComment, old.FootComment
	n.Content[i] = v
}
func (yamlTree) newObject() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }
func (yamlTree) newArray(element *yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{element}}
}
func (yamlTree) newScalar(kind, value string) *yaml.Node {
	tag := map[string]string{"string": "!!str", "integer": "!!int", "boolean": "!!bool"}[kind]
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
	if kind == "string" {
		// A string that would resolve to another type (or is empty) is quoted.
		var probe yaml.Node
		if value == "" || yaml.Unmarshal([]byte(value), &probe) != nil || len(probe.Content) != 1 || probe.Content[0].Kind != yaml.ScalarNode || probe.Content[0].Tag != "!!str" || probe.Content[0].Value != value || strings.ContainsAny(value, "\n\r\t#:") {
			n.Style = yaml.DoubleQuotedStyle
		}
	}
	return n
}
func (yamlTree) scalarText(n *yaml.Node) (string, bool) {
	if n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return "", false
	}
	return n.Value, true
}

var errYAMLRefused = errors.New("refused")

// decodeYAML loads one document with unique keys, the depth limit and no
// aliases, then rejects anchors, merge keys, explicit tags and node counts
// above the limit (D8, S-07).
func decodeYAML(ctx context.Context, content []byte) (*yaml.Node, error) {
	if !utf8.Valid(content) {
		return nil, fail("YAML is not UTF-8")
	}
	if len(bytes.TrimSpace(content)) == 0 {
		return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{yamlTree{}.newObject()}}, nil
	}
	limits := loaderlimits.New(loaderlimits.DepthValue(MaxDepth), loaderlimits.AliasFunc(func(aliases, _ int) error {
		if aliases > 0 {
			return errYAMLRefused
		}
		return nil
	}))
	var doc yaml.Node
	if err := yaml.Load(content, &doc, yaml.WithUniqueKeys(), yaml.WithPlugin(limits)); err != nil {
		return nil, fail("YAML syntax or limit")
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, fail("YAML must hold one document")
	}
	nodes := 0
	if err := checkYAML(ctx, &doc, 0, &nodes); err != nil {
		return nil, err
	}
	return &doc, nil
}

func checkYAML(ctx context.Context, n *yaml.Node, depth int, nodes *int) error {
	if depth > MaxDepth+1 {
		return fail("YAML too deep")
	}
	if *nodes++; *nodes > MaxNodes {
		return fail("YAML has too many nodes")
	}
	if *nodes%1024 == 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return fail("YAML anchors and aliases are not allowed")
	}
	if n.Style&yaml.TaggedStyle != 0 {
		return fail("YAML tags are not allowed")
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Value == "<<" || k.Tag == "!!merge" {
				return fail("YAML merge keys are not allowed")
			}
			if k.Kind != yaml.ScalarNode {
				return fail("YAML keys must be scalars")
			}
			if seen[k.Value] {
				return fail("duplicate YAML key")
			}
			seen[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if err := checkYAML(ctx, c, depth+1, nodes); err != nil {
			return err
		}
	}
	return nil
}

func encodeYAML(doc *yaml.Node) ([]byte, error) {
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, fail("YAML encode")
	}
	if err := enc.Close(); err != nil {
		return nil, fail("YAML encode")
	}
	return out.Bytes(), nil
}

func applyYAML(ctx context.Context, content []byte, edits []Edit) ([]byte, error) {
	for _, e := range edits {
		if err := validYAMLKey(e.Key); err != nil {
			return nil, err
		}
	}
	snapshot, err := decodeYAML(ctx, content)
	if err != nil {
		return nil, err
	}
	working, err := decodeYAML(ctx, content)
	if err != nil {
		return nil, err
	}
	if err = applyTree[*yaml.Node](ctx, yamlTree{}, snapshot.Content[0], working.Content[0], edits); err != nil {
		return nil, err
	}
	before, err := encodeYAML(snapshot)
	if err != nil {
		return nil, err
	}
	out, err := encodeYAML(working)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(before, out) {
		return content, nil
	}
	return out, nil
}
