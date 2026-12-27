package main

import (
	"fmt"
	"io"
	"regexp"
	"unicode"

	"go.yaml.in/yaml/v4"
	"go.yaml.in/yaml/v4/plugin/loaderlimits"
)

const maxCatalogBytes = 1 << 20

// maxOpenAPIBytes bounds the panel contract, which is larger than every other
// contract file.
const maxOpenAPIBytes = 2 << 20

var decimalStatus = regexp.MustCompile("^[1-9][0-9]*$")

func readBounded(r io.Reader) ([]byte, error) { return readAtMost(r, maxCatalogBytes) }

func readAtMost(r io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	if len(data) > limit {
		return nil, fmt.Errorf("catalog exceeds %d bytes", limit)
	}
	return data, nil
}

func decodeCatalog(r io.Reader, target interface{}) error {
	data, err := readBounded(r)
	if err != nil {
		return err
	}
	limits := loaderlimits.New(loaderlimits.DepthValue(8), loaderlimits.AliasFunc(func(aliases, _ int) error {
		if aliases > 0 {
			return fmt.Errorf("catalog aliases are not allowed")
		}
		return nil
	}))
	options := []yaml.Option{yaml.WithKnownFields(), yaml.WithUniqueKeys(), yaml.WithPlugin(limits)}
	var document yaml.Node
	if err := yaml.Load(data, &document, options...); err != nil {
		return fmt.Errorf("decode catalog: %w", err)
	}
	if err := checkNode(&document, "", 0); err != nil {
		return err
	}
	if err := yaml.Load(data, target, options...); err != nil {
		return fmt.Errorf("decode catalog: %w", err)
	}
	return nil
}

// Check tags before typed decoding, which otherwise coerces numbers and booleans
// into strings. Catalogs deliberately use only a small, unambiguous YAML subset.
func checkNode(n *yaml.Node, field string, depth int) error {
	if depth > 8 {
		return fmt.Errorf("catalog nesting exceeds depth 8")
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return fmt.Errorf("catalog anchors and aliases are not allowed")
	}
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range n.Content {
			if err := checkNode(child, field, depth+1); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			if key.Value == "<<" || key.Tag == "!!merge" {
				return fmt.Errorf("catalog merge keys are not allowed")
			}
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return fmt.Errorf("catalog keys must be string scalars")
			}
			if err := checkNode(key, "", depth+1); err != nil {
				return err
			}
			if seen[key.Value] {
				return fmt.Errorf("duplicate YAML key %q", key.Value)
			}
			seen[key.Value] = true
			if err := checkNode(value, key.Value, depth+1); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		switch field {
		case "status":
			if n.Tag != "!!int" || !decimalStatus.MatchString(n.Value) {
				return fmt.Errorf("status must be a canonical decimal integer")
			}
		case "node_scoped":
			// SPEC-0010 D4, D27: the permission catalog's only boolean.
			if n.Tag != "!!bool" || n.Value != "true" {
				return fmt.Errorf("node_scoped must be true or absent")
			}
		default:
			if n.Tag != "!!str" {
				return fmt.Errorf("%s must be a string scalar", field)
			}
			for _, r := range n.Value {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					return fmt.Errorf("%s contains a control or formatting character", field)
				}
			}
		}
	default:
		return fmt.Errorf("invalid catalog node")
	}
	return nil
}
