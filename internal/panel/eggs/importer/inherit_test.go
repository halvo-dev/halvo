package importer_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// child is the base source without anything it can inherit.
func child(t *testing.T, mut func(m map[string]any)) []byte {
	t.Helper()
	return source(t, func(m map[string]any) {
		m["name"], m["startup"] = "Child", nil
		m["config_from"], m["copy_script_from"] = 7, 7
		m["config"] = map[string]any{"files": "{}", "startup": "{}", "stop": ""}
		m["scripts"] = map[string]any{"installation": map[string]any{"script": nil, "container": "alpine:3.4", "entrypoint": "ash"}}
		if mut != nil {
			mut(m)
		}
	})
}

func importWith(t *testing.T, data []byte, parent *format.Definition) importer.Result {
	t.Helper()
	res, err := importer.Import(data, importer.Options{Parent: parent})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// parentEgg is an imported egg whose values differ from every default.
func parentEgg(t *testing.T) format.Definition {
	t.Helper()
	d := def(t, run(t, source(t, func(m map[string]any) { m["name"] = "Parent" })))
	d.Stop, d.StopTimeoutSeconds, d.StartupTimeoutSeconds = format.Stop{Kind: format.StopSignal, Signal: new("SIGINT")}, 77, 88
	d.Started = format.Started{Substrings: []string{"Ready"}, Regexes: []string{"^Up"}, StripAnsi: true}
	d.Install.TimeoutSeconds = 99
	if errs := format.Validate(d); len(errs) > 0 {
		t.Fatal(errs)
	}
	return d
}

// inherited are the parts that config_from and copy_script_from name.
func inherited(d format.Definition) format.Definition {
	return format.Definition{Startup: d.Startup, StartupMode: d.StartupMode, Stop: d.Stop, StopTimeoutSeconds: d.StopTimeoutSeconds,
		StartupTimeoutSeconds: d.StartupTimeoutSeconds, Started: d.Started, ConfigFiles: d.ConfigFiles, Install: d.Install}
}

// A source that has nothing of its own gets every part from its parent, and
// from an egg that has them from its own parent.
//
// Task: TASK-0566 AC-01
func TestInheritedEgg(t *testing.T) {
	parent := parentEgg(t)
	before := parent.Clone()
	res := importWith(t, child(t, nil), &parent)
	first := def(t, res)
	if res.ErrorCount != 0 || res.WarningCount != 0 || !reflect.DeepEqual(inherited(first), inherited(parent)) || first.Name != "Child" {
		t.Fatalf("%+v\n%s", first, dump(res))
	}
	expectIssue(t, res, "info", "inheritance_dropped", "/config_from", "")
	expectIssue(t, res, "info", "inheritance_dropped", "/copy_script_from", "/install")

	res = importWith(t, child(t, func(m map[string]any) {
		m["name"], m["config_from"], m["copy_script_from"] = "Grandchild", nil, 8
		obj(m, "config")["extends"] = 8
	}), &first)
	second := def(t, res)
	if res.ErrorCount != 0 || !reflect.DeepEqual(inherited(second), inherited(parent)) || second.Name != "Grandchild" {
		t.Fatalf("second level: %+v\n%s", second, dump(res))
	}
	expectIssue(t, res, "info", "inheritance_dropped", "/config/extends", "")

	// The copy shares nothing with the parent (D48).
	second.Startup[0].Argv[0], second.ConfigFiles[0].Edits[0].Value, second.Install.Script = "x", "x", "x"
	if !reflect.DeepEqual(parent, before) {
		t.Errorf("the parent changed with its copy: %+v", parent)
	}
}

// The source keeps each part that it has.
//
// Task: TASK-0566 AC-01
func TestInheritedEggKeepsItsOwnParts(t *testing.T) {
	parent := parentEgg(t)
	want := def(t, run(t, source(t, nil)))
	for _, c := range []struct {
		name string
		set  func(m map[string]any)
		copy func(own *format.Definition) // takes the inherited parts from want
	}{
		{"startup", func(m map[string]any) { m["startup"] = "java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}" },
			func(d *format.Definition) { d.Startup = want.Startup }},
		{"stop", func(m map[string]any) { obj(m, "config")["stop"] = "stop" },
			func(d *format.Definition) { d.Stop, d.StopTimeoutSeconds = want.Stop, want.StopTimeoutSeconds }},
		{"started", func(m map[string]any) { obj(m, "config")["startup"] = `{"done":"Done"}` },
			func(d *format.Definition) {
				d.Started, d.StartupTimeoutSeconds = want.Started, want.StartupTimeoutSeconds
			}},
		{"files", func(m map[string]any) {
			obj(m, "config")["files"] = `{"server.properties":{"parser":"properties","find":{"server-port":"{{server.build.default.port}}"}}}`
		}, func(d *format.Definition) { d.ConfigFiles = want.ConfigFiles }},
		{"script", func(m map[string]any) {
			m["scripts"] = map[string]any{"installation": map[string]any{"script": "#!/bin/ash\necho hi\n", "container": "ghcr.io/pterodactyl/installers:alpine", "entrypoint": "ash"}}
		}, func(d *format.Definition) { d.Install = want.Install }},
	} {
		res := importWith(t, child(t, c.set), &parent)
		expected := inherited(parent)
		c.copy(&expected)
		if got := inherited(def(t, res)); res.ErrorCount != 0 || !reflect.DeepEqual(got, expected) {
			t.Errorf("%s: got %+v\nwant %+v\n%s", c.name, got, expected, dump(res))
		}
	}
}

// Without a parent, or without the part in the parent, the import has an
// error; a variable that a copied part reads must be the source's own.
//
// Task: TASK-0566 AC-01
func TestInheritedEggErrors(t *testing.T) {
	res := importWith(t, child(t, nil), nil)
	expectIssue(t, res, "error", "inheritance_unresolved", "/config_from", "")
	expectIssue(t, res, "error", "inheritance_unresolved", "/copy_script_from", "/install")

	parent := parentEgg(t)
	parent.Install = nil
	res = importWith(t, child(t, nil), &parent)
	expectIssue(t, res, "error", "inheritance_unresolved", "/copy_script_from", "/install")
	if res.ErrorCount != 1 {
		t.Errorf("a parent without a script:\n%s", dump(res))
	}

	parent = parentEgg(t)
	parent.ConfigFiles[0].Path, parent.ConfigFiles[0].PathTemplate = "{{var.SERVER_JARFILE}}.yml", true
	res = importWith(t, child(t, func(m map[string]any) { m["variables"] = []any{} }), &parent)
	expectIssue(t, res, "error", "placeholder_unknown", "/config_from", "/startup/0/argv/3")
	expectIssue(t, res, "error", "placeholder_unknown", "/config_from", "/config_files/0/path")
	if res.ErrorCount != 2 {
		t.Errorf("an undeclared variable:\n%s", dump(res))
	}

	parent = parentEgg(t)
	parent.Runtime = new(format.RuntimeJVM)
	for i := range parent.Images {
		parent.Images[i].JavaMajor = new(int64(21))
	}
	parent.Startup[0].Argv = []string{"java", format.SpliceJVMOpts, "-jar", "server.jar"}
	if errs := format.Validate(parent); len(errs) > 0 {
		t.Fatal(errs)
	}
	res = importWith(t, child(t, nil), &parent)
	expectIssue(t, res, "error", "inheritance_unresolved", "/config_from", "/startup")
	if res.ErrorCount != 1 {
		t.Errorf("a parent with planned JVM flags:\n%s", dump(res))
	}
}

// Every issue about a missing part names the parent as the source does, cut and
// escaped like any other value of a source.
//
// Task: TASK-0566 AC-01
func TestUnresolvedInheritanceNamesTheParent(t *testing.T) {
	details := func(res importer.Result) (out []string) {
		for _, i := range res.Issues {
			if i.Code == "inheritance_unresolved" {
				out = append(out, i.Detail)
			}
		}
		return out
	}
	noScript, jvm := parentEgg(t), parentEgg(t)
	noScript.Install = nil
	jvm.Runtime = new(format.RuntimeJVM)
	for i := range jvm.Images {
		jvm.Images[i].JavaMajor = new(int64(21))
	}
	jvm.Startup[0].Argv = []string{"java", format.SpliceJVMOpts, "-jar", "server.jar"}
	long := strings.Repeat("ä", importer.MaxDetailSourceBytes)
	for _, c := range []struct {
		name           string
		config, script any // extends instead of config_from if config is nil
		extends        any
		parent         *format.Definition
		want           []string // one per issue
	}{
		{"numbers", 7, 7, nil, nil, []string{`from the parent egg "7" but`, `from the parent egg "7" but`}},
		{"extends", nil, nil, "9b2f-uuid", nil, []string{`from the parent egg "9b2f-uuid" but`}},
		{"a parent without a script", 7, 7, nil, &noScript, []string{`from the parent egg "7", but`}},
		{"a parent with planned JVM flags", 7, 7, nil, &jvm, []string{`of the parent egg "7" uses`}},
		{"control characters", "a\n\u202eb\x1b[0m", nil, nil, nil, []string{`the parent egg "a\n\u202eb\x1b[0m" but`}},
		{"a long text", long, nil, nil, nil, []string{`the parent egg "` + long[:importer.MaxDetailSourceBytes] + `"… but`}},
		{"no text", map[string]any{"id": 7}, nil, nil, nil, []string{"from the parent egg but"}},
	} {
		got := details(importWith(t, child(t, func(m map[string]any) {
			m["config_from"], m["copy_script_from"] = c.config, c.script
			obj(m, "config")["extends"] = c.extends
			if c.script == nil {
				obj(obj(m, "scripts"), "installation")["script"] = "echo own"
			}
		}), c.parent))
		if len(got) != len(c.want) {
			t.Errorf("%s: %q", c.name, got)
			continue
		}
		for i, want := range c.want {
			if !strings.Contains(got[i], want) {
				t.Errorf("%s: %q does not contain %q", c.name, got[i], want)
			}
		}
	}
}

// The mode belongs to the startup commands: they run in the parent's, and the
// own script then gets a writable installer. A name that shell mode reserves
// is renamed as in an egg with a shell line of its own.
//
// Task: TASK-0566 AC-01
func TestInheritedShellMode(t *testing.T) {
	shell := def(t, run(t, source(t, func(m map[string]any) { m["startup"] = "./run && echo {{SERVER_JARFILE}}" })))
	if !shell.Shell() || !shell.WritableInstaller() {
		t.Fatal("the parent is not in shell mode")
	}
	data := child(t, func(m map[string]any) {
		m["copy_script_from"] = nil
		m["scripts"] = map[string]any{"installation": map[string]any{"script": "echo", "container": "ghcr.io/pterodactyl/installers:alpine", "entrypoint": "ash"}}
		m["variables"] = append(m["variables"].([]any), //nolint:forcetypeassert // test fixture
			map[string]any{"name": "Env", "env_variable": "BASH_ENV", "default_value": "", "user_viewable": true, "user_editable": true, "rules": "nullable"})
	})
	res := importWith(t, data, &shell)
	d := def(t, res)
	if !d.Shell() || !d.WritableInstaller() || !reflect.DeepEqual(d.Startup, shell.Startup) || res.ErrorCount != 0 || d.Variables[1].EnvName != "EGG_BASH_ENV" {
		t.Errorf("%+v\n%s", d, dump(res))
	}
	// The parent's script needs its writable installer in an argv egg too.
	res = importWith(t, child(t, func(m map[string]any) { m["startup"] = "./run" }), &shell)
	if d := def(t, res); d.Shell() || !d.WritableInstaller() || res.ErrorCount != 0 {
		t.Errorf("argv egg with a copied script: %+v\n%s", d, dump(res))
	}
	// A shell egg needs one even if the parent's is not.
	parent := parentEgg(t)
	res = importWith(t, child(t, func(m map[string]any) { m["startup"] = "./run && echo" }), &parent)
	if d := def(t, res); parent.WritableInstaller() || !d.Shell() || !d.WritableInstaller() || d.Install.Script != parent.Install.Script || res.ErrorCount != 0 {
		t.Errorf("shell egg with a copied script: %+v\n%s", d, dump(res))
	}
}

// A parent that the source does not name is not used, also for a native file.
//
// Task: TASK-0566 AC-01
func TestParentWithoutInheritance(t *testing.T) {
	parent := parentEgg(t)
	native, err := format.Canonical(def(t, run(t, source(t, nil))))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"source": source(t, nil), "native": native} {
		alone, res := run(t, data), importWith(t, data, &parent)
		if !reflect.DeepEqual(alone.Definition, res.Definition) || !strings.Contains(dump(res), "the parent egg was not used") {
			t.Errorf("%s: %+v\n%s", name, res.Definition, dump(res))
		}
	}
	// Its own values without config files: the warning says where they are.
	res := run(t, source(t, func(m map[string]any) { m["config_from"], obj(m, "config")["files"] = 7, "{}" }))
	if res.ErrorCount != 0 || !strings.Contains(dump(res), "no config files of its own") {
		t.Errorf("own values without files:\n%s", dump(res))
	}
}

// What the parent denies stays denied: its list comes first, exceptions of the
// source cannot undo it, and a list beyond the limits is refused as a whole.
//
// Task: TASK-0566 AC-01
func TestInheritedDenylist(t *testing.T) {
	list := func(prefix string, n int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("%s%d.yml", prefix, i))
		}
		return out
	}
	const deep = "a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a/a"
	for _, c := range []struct {
		name              string
		parent, own, want []string
		warning, error    bool
	}{
		{"only the parent's", []string{"secret.yml"}, nil, []string{"secret.yml"}, false, false},
		{"both", []string{"secret.yml", "a"}, []string{"a", "b"}, []string{"secret.yml", "a", "b"}, false, false},
		{"only its own", nil, []string{"*.yml", "!b.yml"}, []string{"*.yml", "!b.yml"}, false, false},
		{"an exception of the source", []string{"*.yml"}, []string{"b", "!a.yml"}, []string{"*.yml", "b"}, true, false},
		{"an exception of the parent", []string{"b", "!b"}, []string{"b"}, []string{"b", "!b", "b"}, false, false},
		{"too many entries", list("p", 100), list("c", 29), append(list("p", 100), list("c", 29)...), false, true},
		{"as many as allowed", list("p", 100), list("c", 28), append(list("p", 100), list("c", 28)...), false, false},
		{"too many segments", slices.Repeat([]string{deep}, 80), list(deep+"/c", 6), append(slices.Repeat([]string{deep}, 80), list(deep+"/c", 6)...), false, true},
	} {
		parent := parentEgg(t)
		parent.FileDenylist = c.parent
		res := importWith(t, child(t, func(m map[string]any) { m["file_denylist"] = c.own }), &parent)
		if got := def(t, res).FileDenylist; !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if got := hasIssue(res, "warning", "inheritance_dropped", "/file_denylist", "/file_denylist"); got != c.warning {
			t.Errorf("%s: warning %v\n%s", c.name, got, dump(res))
		}
		if got := hasIssue(res, "error", "limit_exceeded", "/file_denylist", "/file_denylist"); got != c.error || res.ErrorCount != map[bool]int{true: 1}[c.error] {
			t.Errorf("%s: error %v\n%s", c.name, got, dump(res))
		}
		reported := hasIssue(res, "info", "inheritance_dropped", "/config_from", "/file_denylist")
		if reported != (len(c.parent) > 0) {
			t.Errorf("%s: the parent's entries are reported: %v\n%s", c.name, reported, dump(res))
		}
	}

	// The script alone brings no list, and without the parent the report says
	// that its list is missing.
	parent := parentEgg(t)
	parent.FileDenylist = []string{"secret.yml"}
	res := importWith(t, source(t, func(m map[string]any) { m["copy_script_from"] = 7 }), &parent)
	if got := def(t, res).FileDenylist; len(got) != 0 {
		t.Errorf("a source with only the script of its parent: %q", got)
	}
	res = importWith(t, source(t, func(m map[string]any) { m["config_from"] = 7 }), nil)
	if s := dump(res); !strings.Contains(s, `from the parent egg "7"; Halvo`) || !strings.Contains(s, "The files that its parent denies are only taken over") {
		t.Errorf("without the parent:\n%s", s)
	}
}

// A source with one parent for its configuration and another one for its
// script gets no script from the only parent an import has.
//
// Task: TASK-0566 AC-01
func TestTwoDifferentParents(t *testing.T) {
	parent := parentEgg(t)
	for _, p := range []*format.Definition{&parent, nil} {
		res := importWith(t, child(t, func(m map[string]any) { m["copy_script_from"] = 9 }), p)
		if def(t, res).Install != nil || !strings.Contains(dump(res), `its configuration from the parent egg "7" and its install script from the parent egg "9"`) {
			t.Errorf("parent %v: install %+v\n%s", p != nil, def(t, res).Install, dump(res))
		}
		expectIssue(t, res, "error", "inheritance_unresolved", "/copy_script_from", "/install")
	}
	res := importWith(t, child(t, func(m map[string]any) { m["config_from"], m["copy_script_from"] = 7, "7" }), &parent)
	if def(t, res).Install == nil || res.ErrorCount != 0 {
		t.Errorf("the same parent as a number and as a text:\n%s", dump(res))
	}
	// A script of its own needs no parent.
	res = importWith(t, source(t, func(m map[string]any) { m["config_from"], m["copy_script_from"] = 7, 9 }), &parent)
	if def(t, res).Install == nil || res.ErrorCount != 0 {
		t.Errorf("its own script:\n%s", dump(res))
	}
}
