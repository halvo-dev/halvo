package server

import (
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/template"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// A file name is rendered only with path_template; a value that is not one
// path segment never gets into the path (S-05, S-12).
// Task: TASK-0563 AC-02
func TestConfigFileNameTemplate(t *testing.T) {
	for _, c := range []struct {
		name, path, value, want string
		template                bool
		code                    string
	}{
		{name: "rendered", path: "worlds/{{var.WORLD}}/{{server.id}}.json", value: "hub", template: true, want: "worlds/hub/srv_1.json"},
		{name: "literal", path: "config.json", value: "hub", want: "config.json"},
		{name: "not a template", path: "worlds/{{var.WORLD}}.json", value: "hub", want: "worlds/{{var.WORLD}}.json"},
		{name: "refused value", path: "worlds/{{var.WORLD}}.json", value: "../../x", template: true, want: "worlds/{{var.WORLD}}.json"},
		{name: "undeclared variable", path: "{{var.OTHER}}.json", value: "hub", template: true, code: template.Code},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := &actor{manager: &Manager{}, spec: &daemonv1.ServerSpec{
				ServerId:    "srv_1",
				Environment: map[string]string{"WORLD": c.value},
				ConfigFiles: []*daemonv1.ConfigFile{{Path: c.path, PathTemplate: c.template, Parser: daemonv1.ConfigParser_CONFIG_PARSER_JSON, Edits: []*daemonv1.ConfigEdit{
					{Key: "a", Value: "1", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO},
				}}},
			}}
			targets, err := a.targets("172.30.0.1")
			if c.code != "" {
				if runtime.Code(err) != c.code {
					t.Fatalf("err = %v, want %s", err, c.code)
				}
				return
			}
			if err != nil || len(targets) != 1 || targets[0].Path != c.want {
				t.Fatalf("targets = %+v, %v; want %q", targets, err, c.want)
			}
		})
	}
}
