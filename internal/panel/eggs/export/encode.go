package export

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/halvo/halvo/internal/panel/eggs/importer"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// member and object are a JSON object with a fixed member order: the first
// image and the first startup command are the defaults upstream.
type member struct {
	key   string
	value any
}

type object []member

func (o object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, err := marshal(m.key)
		if err != nil {
			return nil, err
		}
		v, err := marshal(m.value)
		if err != nil {
			return nil, err
		}
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// marshal is compact JSON without HTML escaping.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// toYAML writes a JSON document as YAML with the same member order. Strings
// are always quoted or literal blocks, so no reader resolves one to another
// type (yes, 1.20, null).
func toYAML(doc []byte) ([]byte, error) {
	dec, err := strictjson.NewDecoder(doc, strictjson.Limits{MaxDepth: importer.MaxDepth})
	if err != nil {
		return nil, err
	}
	n, err := yamlNode(dec)
	if err != nil {
		return nil, err
	}
	return yaml.Dump(n, yaml.WithV3Defaults(), yaml.WithIndent(2), yaml.WithLineWidth(-1))
}

func yamlNode(dec *strictjson.Decoder) (*yaml.Node, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if t == '[' {
			n = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		}
		for dec.More() {
			child, err := yamlNode(dec)
			if err != nil {
				return nil, err
			}
			if n.Kind == yaml.MappingNode && len(n.Content)%2 == 0 {
				child.Style = keyStyle(child.Value)
			}
			n.Content = append(n.Content, child)
		}
		if len(n.Content) == 0 {
			n.Style = yaml.FlowStyle
		}
		_, err := dec.Token() // the closing delimiter
		return n, err
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: t, Style: textStyle(t)}, nil
	case json.Number:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: t.String()}, nil
	case bool:
		v := "false"
		if t {
			v = "true"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: v}, nil
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
	return nil, errors.New("export: unexpected JSON token")
}

// plainKey are the member names of the documents; any other key (a label)
// is quoted.
var plainKey = regexp.MustCompile(`^_?[a-z]+(_[a-z]+)+$|^(format|uuid|icon|definition|name|author|description|tags|features|images|label|ref|startup|argv|stop|kind|signal|command|started|substrings|regexes|path|parser|create|edits|key|value|type|install|image|shell|script|variables|default|rules|required|patterns|minimum|maximum|values|runtime|meta|version|config|files|logs|scripts|installation|container|entrypoint|sort)$`)

func keyStyle(key string) yaml.Style {
	if plainKey.MatchString(key) {
		return 0
	}
	return yaml.DoubleQuotedStyle
}

// textStyle picks a literal block for readable multi-line text (install
// scripts) and double quotes for everything else.
func textStyle(s string) yaml.Style {
	if !strings.Contains(s, "\n") || strings.ContainsAny(s[:1], " \t\n") {
		return yaml.DoubleQuotedStyle
	}
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t' || (r >= 0x20 && r <= 0x7e):
		case r < 0xa0 || r == 0x2028 || r == 0x2029 || r == 0xfeff || r >= 0xfffe:
			return yaml.DoubleQuotedStyle
		}
	}
	return yaml.LiteralStyle
}
