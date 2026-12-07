package main

import (
	"fmt"
	"slices"
	"strconv"

	"go.yaml.in/yaml/v4"
)

// activityPropertiesSchema is the panel.yaml schema every activity read and
// webhook payload decodes properties into. A catalog key missing from it is
// silently dropped by the typed decode (TASK-0138: server:crashed lost
// restart_decision), so the generator refuses any drift.
const activityPropertiesSchema = "ActivityProperties"

// activityPropertyShape is the merged OpenAPI shape of one catalog key across
// every event that carries it.
type activityPropertyShape struct {
	Type      string // the catalog type
	MaxLen    int    // string, string_list items: the largest max_len
	MaxItems  int    // string_list: the largest max_items
	Prefix    string // id: the single prefix
	FirstSeen string // the first event carrying the key, for messages
}

// mergeActivityProperties folds every event's properties into one shape per
// key. A key must have one type in the whole catalog (and one prefix for id),
// or no single OpenAPI property can describe it.
func mergeActivityProperties(events []activityEntry) (map[string]activityPropertyShape, int, error) {
	shapes := map[string]activityPropertyShape{}
	maxKeys := 0
	for _, e := range events {
		maxKeys = max(maxKeys, len(e.Properties))
		for _, key := range sortedActivityKeys(e.Properties) {
			p := e.Properties[key]
			s, ok := shapes[key]
			if !ok {
				shapes[key] = activityPropertyShape{Type: p.Type, MaxLen: p.MaxLen, MaxItems: p.MaxItems, Prefix: p.Prefix, FirstSeen: e.Name}
				continue
			}
			if s.Type != p.Type {
				return nil, 0, fmt.Errorf("property %q is %s in %s but %s in %s", key, s.Type, s.FirstSeen, p.Type, e.Name)
			}
			if s.Prefix != p.Prefix {
				return nil, 0, fmt.Errorf("id property %q has prefix %q in %s but %q in %s", key, s.Prefix, s.FirstSeen, p.Prefix, e.Name)
			}
			s.MaxLen, s.MaxItems = max(s.MaxLen, p.MaxLen), max(s.MaxItems, p.MaxItems)
			shapes[key] = s
		}
	}
	return shapes, maxKeys, nil
}

// checkActivityProperties requires components.schemas.ActivityProperties to be
// exactly the catalog vocabulary: a closed object with every catalog key and no
// other, each with the catalog type and the widest catalog bound. The catalog
// carries no internal or redacted property marker; every catalog property is
// part of the event as read (D53), so nothing is excluded here.
func checkActivityProperties(document *yaml.Node, events []activityEntry) error {
	schema := lookup(lookup(lookup(document, "components"), "schemas"), activityPropertiesSchema)
	if schema == nil || schema.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: schema missing", activityPropertiesSchema)
	}
	if v, _ := stringValue(lookup(schema, "type")); v != "object" {
		return fmt.Errorf("%s: type must be object", activityPropertiesSchema)
	}
	if n := lookup(schema, "additionalProperties"); n == nil || n.Value != "false" {
		return fmt.Errorf("%s: additionalProperties must be false", activityPropertiesSchema)
	}
	shapes, maxKeys, err := mergeActivityProperties(events)
	if err != nil {
		return fmt.Errorf("%s: %w", activityPropertiesSchema, err)
	}
	if n, err := intValue(lookup(schema, "maxProperties")); err != nil || n < maxKeys {
		return fmt.Errorf("%s: maxProperties must be at least %d, the largest event's key count", activityPropertiesSchema, maxKeys)
	}
	props := lookup(schema, "properties")
	if props == nil || props.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: properties missing", activityPropertiesSchema)
	}
	have := mappingKeys(props)
	for _, key := range have {
		if _, ok := shapes[key]; !ok {
			return fmt.Errorf("%s: property %q is not a key of any event in contracts/activity.yaml", activityPropertiesSchema, key)
		}
	}
	for _, key := range sortedKeys(shapes) {
		if !slices.Contains(have, key) {
			return fmt.Errorf("%s: missing property %q (%s in contracts/activity.yaml); the activity API would drop it", activityPropertiesSchema, key, shapes[key].FirstSeen)
		}
		if err := checkActivityPropertyNode(lookup(props, key), shapes[key]); err != nil {
			return fmt.Errorf("%s.%s: %w", activityPropertiesSchema, key, err)
		}
	}
	return nil
}

func checkActivityPropertyNode(n *yaml.Node, s activityPropertyShape) error {
	if n == nil || n.Kind != yaml.MappingNode {
		return fmt.Errorf("must be a schema mapping")
	}
	var want map[string]string
	switch s.Type {
	case "string":
		want = map[string]string{"type": "string", "maxLength": strconv.Itoa(s.MaxLen)}
	case "int":
		want = map[string]string{"type": "integer", "format": "int64"}
	case "bool":
		want = map[string]string{"type": "boolean"}
	case "id":
		want = map[string]string{"type": "string", "pattern": "^" + s.Prefix + "_[0-7][0-9abcdefghjkmnpqrstvwxyz]{25}$", "maxLength": strconv.Itoa(len(s.Prefix) + 27)}
	case "string_list":
		want = map[string]string{"type": "array", "maxItems": strconv.Itoa(s.MaxItems)}
		items := lookup(n, "items")
		if err := exactScalars(items, map[string]string{"type": "string", "maxLength": strconv.Itoa(s.MaxLen)}); err != nil {
			return fmt.Errorf("items: %w", err)
		}
		return exactScalars(n, want, "items")
	default:
		return fmt.Errorf("unknown catalog type %q", s.Type)
	}
	return exactScalars(n, want)
}

// exactScalars requires n to hold exactly the wanted scalar keys (plus the
// named nested keys), so a looser or tighter bound is a generator error.
func exactScalars(n *yaml.Node, want map[string]string, nested ...string) error {
	if n == nil || n.Kind != yaml.MappingNode {
		return fmt.Errorf("must be a schema mapping")
	}
	keys := mappingKeys(n)
	for _, k := range keys {
		if _, ok := want[k]; !ok && !slices.Contains(nested, k) {
			return fmt.Errorf("unexpected keyword %q", k)
		}
	}
	for _, k := range sortedKeys(want) {
		v := lookup(n, k)
		if v == nil || v.Kind != yaml.ScalarNode || v.Value != want[k] {
			return fmt.Errorf("%s must be %s", k, want[k])
		}
	}
	return nil
}

func intValue(n *yaml.Node) (int, error) {
	if n == nil || n.Kind != yaml.ScalarNode {
		return 0, fmt.Errorf("not an integer")
	}
	return strconv.Atoi(n.Value)
}
