package runtime

import (
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
	"github.com/halvo/halvo/internal/daemon/egg/template"
)

// Placeholders in a config file name need path_template, and the text around
// them must be a path inside the server.
// Task: TASK-0563 AC-02
func TestConfigFileNameTemplatePolicy(t *testing.T) {
	for _, c := range []struct {
		path     string
		template bool
		want     string
	}{
		{"worlds/{{var.WORLD}}/{{server.id}}.json", true, ""},
		{"config.json", true, ""},
		{"config.json", false, ""},
		{"worlds/{{var.WORLD}}.json", false, "validation_failed"},
		{"../{{var.WORLD}}.json", true, "validation_failed"},
		{"/{{var.WORLD}}.json", true, "validation_failed"},
		{"{{var.WORLD}}/", true, "validation_failed"},
		{"{{var.WORLD", true, "validation_failed"},
		{"{{var.OTHER}}.json", true, template.Code},
		{"{{config.token}}.json", true, template.Code},
	} {
		err := validateConfigFiles(&daemonv1.ServerSpec{
			Environment: map[string]string{"WORLD": "hub"},
			ConfigFiles: []*daemonv1.ConfigFile{{Path: c.path, PathTemplate: c.template, Parser: daemonv1.ConfigParser_CONFIG_PARSER_JSON, Edits: []*daemonv1.ConfigEdit{
				{Key: "a", Value: "1", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO},
			}}},
		}, &configfile.Patterns{})
		if got := Code(err); (err == nil) != (c.want == "") || (err != nil && got != c.want) {
			t.Errorf("%q (template %v): %v, want %q", c.path, c.template, err, c.want)
		}
	}
}
