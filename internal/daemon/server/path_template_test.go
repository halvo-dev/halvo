package server

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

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

// A value that names a directory of the server skips this file only: the start
// goes on and patches the others, and the log has the name as the egg writes it.
// Task: TASK-0563 AC-02
func TestConfigFileNameOfADirectory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		var logs syncBuffer
		e.o.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		e.restart(t)
		if e.spec.Environment == nil {
			e.spec.Environment = map[string]string{}
		}
		e.spec.Environment["WORLD"] = "hunter2"
		e.spec.ConfigFiles = append(e.spec.ConfigFiles, &daemonv1.ConfigFile{Path: "worlds/{{var.WORLD}}", PathTemplate: true, Create: true, Parser: daemonv1.ConfigParser_CONFIG_PARSER_JSON,
			Edits: []*daemonv1.ConfigEdit{{Key: "a", Value: "1", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO}}})
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "worlds", "hunter2"), 0o750); err != nil {
			t.Fatal(err)
		}
		c := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("start %+v", got)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "server.properties")); string(b) != "level=b\nserver-port=25565\n" { //nolint:gosec // test path
			t.Fatalf("other file not patched: %q", b)
		}
		out := logs.String()
		if !strings.Contains(out, `"error_code":"config_patch_failed"`) || !strings.Contains(out, `"path":"worlds/{{var.WORLD}}"`) || strings.Contains(out, "hunter2") {
			t.Fatalf("log %s", out)
		}
	})
}

// A tenant's value cannot turn an edit into one of a file that the egg denies:
// neither an existing file is patched nor a missing one created. The console
// says which edit was left out, without the value. A denied file that the egg
// names itself is patched.
// Task: TASK-0566 AC-02
func TestConfigFileNameOnTheDenylist(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		var logs syncBuffer
		e.o.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		e.restart(t)
		e.spec.Environment["NAME"], e.spec.Environment["OTHER"], e.spec.Environment["FREE"] = "whitelist", "ops", "motd"
		e.spec.FileDenylist = []string{"whitelist.json", "/private/", "banned.json"}
		file := func(path string) *daemonv1.ConfigFile {
			return &daemonv1.ConfigFile{Path: path, PathTemplate: strings.Contains(path, "{{"), Create: true, Parser: daemonv1.ConfigParser_CONFIG_PARSER_JSON,
				Edits: []*daemonv1.ConfigEdit{{Key: "a", Value: "1", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_INTEGER}}}
		}
		e.spec.ConfigFiles = append(e.spec.ConfigFiles, file("{{var.NAME}}.json"), file("private/{{var.OTHER}}.json"), file("banned.json"), file("{{var.FREE}}.json"))
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		if err := os.WriteFile(filepath.Join(dir, "whitelist.json"), []byte(`{"a":0}`), 0600); err != nil {
			t.Fatal(err)
		}
		c := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("start %+v", got)
		}
		read := func(name string) string {
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name))) //nolint:gosec // test path
			if err != nil {
				return "missing"
			}
			return strings.Join(strings.Fields(string(b)), "")
		}
		for name, want := range map[string]string{"whitelist.json": `{"a":0}`, "private/ops.json": "missing", "banned.json": `{"a":1}`, "motd.json": `{"a":1}`} {
			if got := read(name); got != want {
				t.Errorf("%s: %s, want %s", name, got, want)
			}
		}
		var notes []string
		for _, line := range tail(t, e.m, e.spec.GetServerId()) {
			if strings.HasPrefix(line, "[halvo] config file") {
				notes = append(notes, line)
			}
		}
		if len(notes) != 2 || !strings.Contains(notes[0], `"{{var.NAME}}.json"`) || !strings.Contains(notes[1], `"private/{{var.OTHER}}.json"`) || strings.Contains(strings.Join(notes, ""), "whitelist") {
			t.Errorf("console %q", notes)
		}
		if n := strings.Count(logs.String(), `"error_code":"config_patch_failed"`); n != 2 {
			t.Errorf("%d warnings in the log: %s", n, logs.String())
		}
	})
}
