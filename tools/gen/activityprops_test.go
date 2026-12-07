package main

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func activityPropertiesInputs(t *testing.T) (*yaml.Node, []activityEntry) {
	t.Helper()
	data, err := readRepositoryFile("contracts/openapi/panel.yaml")
	if err != nil {
		t.Fatal(err)
	}
	document, err := loadOpenAPI([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := readRepositoryFile("contracts/activity.yaml")
	if err != nil {
		t.Fatal(err)
	}
	events, err := parseActivity(strings.NewReader(catalog))
	if err != nil {
		t.Fatal(err)
	}
	return document, events
}

// TASK-0138 finding: ActivityProperties is exactly the catalog vocabulary, so
// the typed activity read cannot drop a key the catalog records.
func TestActivityPropertiesMatchCatalog(t *testing.T) {
	document, events := activityPropertiesInputs(t)
	if err := checkActivityProperties(document, events); err != nil {
		t.Fatal(err)
	}
	props := lookup(lookup(lookup(lookup(document, "components"), "schemas"), activityPropertiesSchema), "properties")
	for _, key := range []string{"restart_decision", "host", "path", "directory", "target", "batch_id", "source_node_id", "jobs"} {
		if lookup(props, key) == nil {
			t.Errorf("ActivityProperties lacks %q", key)
		}
	}
}

func TestActivityPropertiesDriftIsRefused(t *testing.T) {
	cases := []struct {
		name, want string
		mutate     func(props *yaml.Node, events []activityEntry) []activityEntry
	}{
		{"missing key", `missing property "restart_decision"`, func(props *yaml.Node, events []activityEntry) []activityEntry {
			removeMappingKey(props, "restart_decision")
			return events
		}},
		{"extra key", `"secret" is not a key`, func(props *yaml.Node, events []activityEntry) []activityEntry {
			props.Content = append(props.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "secret"}, lookup(props, "force"))
			return events
		}},
		{"narrow bound", "source: maxLength must be 512", func(props *yaml.Node, events []activityEntry) []activityEntry {
			lookup(lookup(props, "source"), "maxLength").Value = "16"
			return events
		}},
		{"wrong type", "host: type must be string", func(props *yaml.Node, events []activityEntry) []activityEntry {
			lookup(lookup(props, "host"), "type").Value = "integer"
			return events
		}},
		{"wrong prefix", "batch_id: pattern must be", func(props *yaml.Node, events []activityEntry) []activityEntry {
			lookup(lookup(props, "batch_id"), "pattern").Value = "^trf_[0-7][0-9abcdefghjkmnpqrstvwxyz]{25}$"
			return events
		}},
		{"conflicting catalog types", `property "host" is string`, func(_ *yaml.Node, events []activityEntry) []activityEntry {
			return append(events, activityEntry{Name: "zz:test", Properties: map[string]activityProperty{"host": {Type: "int"}}})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			document, events := activityPropertiesInputs(t)
			props := lookup(lookup(lookup(lookup(document, "components"), "schemas"), activityPropertiesSchema), "properties")
			events = c.mutate(props, events)
			err := checkActivityProperties(document, events)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
		})
	}
}

func removeMappingKey(n *yaml.Node, key string) {
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content = append(n.Content[:i], n.Content[i+2:]...)
			return
		}
	}
}
