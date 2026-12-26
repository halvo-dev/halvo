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
	regex, equal := "regex:^(?P<name>old)(-x)$", "old-x"
	for _, secret := range []string{"pa$1word", "a$$b", "a${name}b", "end$", "$name", "$$1", "plain"} {
		for _, c := range []struct {
			name, value, want string
			parser            daemonv1.ConfigParser
			when              *string
		}{
			{"json regex", "${1}:{{var.SECRET}}:$2", "old:" + secret + ":-x", daemonv1.ConfigParser_CONFIG_PARSER_JSON, &regex},
			{"yaml regex", "${name}:{{var.SECRET}}:$2", "old:" + secret + ":-x", daemonv1.ConfigParser_CONFIG_PARSER_YAML, &regex},
			{"json condition", "$1:{{var.SECRET}}", "$1:" + secret, daemonv1.ConfigParser_CONFIG_PARSER_JSON, &equal},
			{"yaml condition", "$1:{{var.SECRET}}", "$1:" + secret, daemonv1.ConfigParser_CONFIG_PARSER_YAML, &equal},
			{"json", "$1:{{var.SECRET}}", "$1:" + secret, daemonv1.ConfigParser_CONFIG_PARSER_JSON, nil},
			{"yaml", "$1:{{var.SECRET}}", "$1:" + secret, daemonv1.ConfigParser_CONFIG_PARSER_YAML, nil},
		} {
			t.Run(c.name+" "+secret, func(t *testing.T) {
				a := &actor{manager: &Manager{}, spec: &daemonv1.ServerSpec{
					Environment: map[string]string{"SECRET": secret},
					ConfigFiles: []*daemonv1.ConfigFile{{Path: "config", Parser: c.parser, Edits: []*daemonv1.ConfigEdit{
						{Key: "l[0].key", Value: c.value, Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_STRING, WhenCurrentEquals: c.when},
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
