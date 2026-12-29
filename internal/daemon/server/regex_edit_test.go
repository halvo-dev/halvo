package server

import (
	"context"
	"encoding/json"
	"testing"

	"go.yaml.in/yaml/v4"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
)

// In a regex edit the groups of the egg's template are expanded, and a
// variable is written as it is, whatever dollar signs it contains (S-05).
// Every other edit writes the raw value.
// Task: TASK-0562 AC-01
func TestRegexEditKeepsVariablesLiteral(t *testing.T) {
	regex, equal := "^(?P<name>old)(-x)$", "old-x"
	for _, secret := range []string{"pa$1word", "a$$b", "a${name}b", "end$", "$name", "$$1", "plain"} {
		for _, c := range []struct {
			name, value, want string
			parser            daemonv1.ConfigParser
			matches, when     *string
		}{
			{"json regex", "${1}:{{var.SECRET}}:$2", "old:" + secret + ":-x", daemonv1.ConfigParser_CONFIG_PARSER_JSON, &regex, nil},
			{"yaml regex", "${name}:{{var.SECRET}}:$2", "old:" + secret + ":-x", daemonv1.ConfigParser_CONFIG_PARSER_YAML, &regex, nil},
			{"json condition", "$1:{{var.SECRET}}", "$1:" + secret, daemonv1.ConfigParser_CONFIG_PARSER_JSON, nil, &equal},
			{"yaml condition", "$1:{{var.SECRET}}", "$1:" + secret, daemonv1.ConfigParser_CONFIG_PARSER_YAML, nil, &equal},
			{"json", "$1:{{var.SECRET}}", "$1:" + secret, daemonv1.ConfigParser_CONFIG_PARSER_JSON, nil, nil},
			{"yaml", "$1:{{var.SECRET}}", "$1:" + secret, daemonv1.ConfigParser_CONFIG_PARSER_YAML, nil, nil},
		} {
			t.Run(c.name+" "+secret, func(t *testing.T) {
				a := &actor{manager: &Manager{}, spec: &daemonv1.ServerSpec{
					Environment: map[string]string{"SECRET": secret},
					ConfigFiles: []*daemonv1.ConfigFile{{Path: "config", Parser: c.parser, Edits: []*daemonv1.ConfigEdit{
						{Key: "l[0].key", Value: c.value, Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_STRING, WhenCurrentEquals: c.when, WhenCurrentMatches: c.matches},
					}}},
				}}
				targets, err := a.targets("172.30.0.1")
				if err != nil || len(targets) != 1 {
					t.Fatalf("targets = %+v, %v", targets, err)
				}
				out, err := configfile.Apply(context.Background(), targets[0].Parser, []byte(`{"l": [{"key": "old-x"}]}`), targets[0].Edits)
				if err != nil {
					t.Fatal(err)
				}
				var got struct {
					L []struct {
						Key string `json:"key" yaml:"key"`
					} `json:"l" yaml:"l"`
				}
				if targets[0].Parser == configfile.JSON {
					err = json.Unmarshal(out, &got)
				} else {
					err = yaml.Unmarshal(out, &got)
				}
				if err != nil || len(got.L) != 1 || got.L[0].Key != c.want {
					t.Fatalf("got %q, %v; want %q", out, err, c.want)
				}
			})
		}
	}
}

// A substituted value never completes or extends a reference that the egg's
// template leaves open next to a placeholder (S-05).
// Task: TASK-0562 AC-01
func TestRegexEditReferencesAreDecidedBeforeSubstitution(t *testing.T) {
	regex := "^(?P<name>old)(-x)$"
	for _, c := range []struct{ template, variable, want string }{
		{"cost ${{var.S}}", "$1", "cost $$1"},
		{"cost ${{var.S}}", "5", "cost $5"},
		{"cost ${{var.S}}", "1", "cost $1"},
		{"cost ${{var.S}}", "{1}", "cost ${1}"},
		{"cost ${{var.S}}", "name", "cost $name"},
		{"$2{{var.S}}", "25565", "-x25565"},
		{"$name{{var.S}}", "x", "oldx"},
		{"${1{{var.S}}", "}", "${1}"},
		{"$$${{var.S}}", "$1", "$$$1"},
		{"$$1{{var.S}}", "$", "$1$"},
		{"{{var.S}}{{var.S}}1", "$", "$$1"},
		{"$2{{server.cpu_percent}}", "", "-x0"},
	} {
		t.Run(c.template+" "+c.variable, func(t *testing.T) {
			a := &actor{manager: &Manager{}, spec: &daemonv1.ServerSpec{
				Environment: map[string]string{"S": c.variable},
				ConfigFiles: []*daemonv1.ConfigFile{{Path: "config", Parser: daemonv1.ConfigParser_CONFIG_PARSER_JSON, Edits: []*daemonv1.ConfigEdit{
					{Key: "key", Value: c.template, Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_STRING, WhenCurrentMatches: &regex},
				}}},
			}}
			targets, err := a.targets("172.30.0.1")
			if err != nil {
				t.Fatal(err)
			}
			out, err := configfile.Apply(context.Background(), targets[0].Parser, []byte(`{"key": "old-x"}`), targets[0].Edits)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Key string `json:"key"`
			}
			if err = json.Unmarshal(out, &got); err != nil || got.Key != c.want {
				t.Fatalf("got %q, %v; want %q", got.Key, err, c.want)
			}
		})
	}
}
