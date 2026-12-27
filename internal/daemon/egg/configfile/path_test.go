package configfile

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/daemon/egg/template"
)

// renderer renders with the variables as the daemon does.
func renderer(vars map[string]string) func(string) (string, error) {
	return func(text string) (string, error) { return template.Render(text, template.Context{Vars: vars}) }
}

func rendered(t *testing.T, target Target, vars map[string]string) Target {
	t.Helper()
	if err := target.RenderPath(renderer(vars)); err != nil {
		t.Fatal(err)
	}
	return target
}

func stringOf[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// The vectors of the contract for the location config_path.
// Task: TASK-0563 AC-02
func TestRenderPathVectors(t *testing.T) {
	seen := 0
	for _, v := range egg.LocationVectors() {
		if v.Location != "config_path" {
			continue
		}
		seen++
		t.Run(v.Name, func(t *testing.T) {
			c := template.Context{Vars: v.Context.Vars, ServerID: stringOf(v.Context.ServerId), ContainerPort: stringOf(v.Context.ServerContainerPort), IP: stringOf(v.Context.ServerIp)}
			target := Target{Path: v.Template}
			err := target.RenderPath(func(text string) (string, error) { return template.Render(text, c) })
			var te *template.Error
			switch v.Error {
			case "":
				if err != nil || target.refused != nil || target.Path != v.Output {
					t.Fatalf("%q, refused %v, err %v", target.Path, target.refused, err)
				}
			case egg.ErrorValueInvalid:
				if err != nil || !errors.Is(target.refused, ErrPatch) || target.Path != v.Template {
					t.Fatalf("%q, refused %v, err %v", target.Path, target.refused, err)
				}
			default:
				if !errors.As(err, &te) || te.Kind != v.Error || target.Path != v.Template {
					t.Fatalf("%q, err %v, want %s", target.Path, err, v.Error)
				}
			}
		})
	}
	if seen < 12 {
		t.Fatalf("%d vectors", seen)
	}
}

// escapes are values that must not become part of a file name.
var escapes = []string{
	"", ".", "..", "../x", "../../etc/passwd", "/etc/passwd", "/", "a/b", "a/../../b", "./a", "a/", "\x00", "a\x00", "a\x00.json",
	`..\x`, `a\b`, "a\n", "\n", "a\r", "a\x7f", " a", "a ", "~", "%2e%2e", "..%2f", ".ssh", "...", "\u2025", "\uff0e\uff0e", "a\u202e", "\xff", "\u00e4",
	"{{server.id}}", "{{var.OTHER}}", "{{", "}}", "${HOME}", "$(id)", "a;b", "*", "a:b", strings.Repeat("a", 65), strings.Repeat("a", 4096),
}

// A hostile value of a variable leaves every file alone: no file, no
// directory, and a warning that names the file by the text of the egg only.
// Task: TASK-0563 AC-02
func TestInterpolatedNameEscapes(t *testing.T) {
	r, dir, staging := volume(t)
	outside := filepath.Join(filepath.Dir(dir), "outside.json")
	templates := []string{"{{var.NAME}}", "{{var.NAME}}.json", "config/{{var.NAME}}/a.json", "config/{{var.NAME}}", "config/a{{var.NAME}}b.json", "../{{var.NAME}}", "/{{var.NAME}}", "config//{{var.NAME}}", "{{var.NAME}}/../../outside.json"}
	for _, parser := range []Parser{Properties, JSON, XML} {
		for _, text := range templates {
			values := escapes
			if !ValidPathTemplate(text) {
				values = append(slices.Clone(escapes), "ok") // no value makes this text valid
			}
			var targets []Target
			var want []Warning
			for _, value := range values {
				target := rendered(t, Target{Path: text, Parser: parser, Create: true, Edits: set1("a", "1")}, map[string]string{"NAME": value, "OTHER": "ok"})
				if !errors.Is(target.refused, ErrPatch) || (len(value) > 8 && strings.Contains(target.refused.Error(), value)) {
					t.Fatalf("%q with %q: %v", text, value, target.refused)
				}
				targets, want = append(targets, target), append(want, Warning{Path: text, Code: CodeFailed})
			}
			var warnings []Warning
			plan, err := PlanWarn(context.Background(), r, staging, targets, func(w Warning) { warnings = append(warnings, w) })
			if err != nil || len(plan) != 0 || !slices.Equal(warnings, want) {
				t.Fatalf("%q: plan %+v, warnings %+v, err %v", text, plan, warnings, err)
			}
			var fe *FileError
			if _, err = Plan(context.Background(), r, staging, targets); !errors.As(err, &fe) || !errors.Is(err, ErrPatch) || fe.Path != text {
				t.Fatalf("%q: err %v", text, err)
			}
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || slices.ContainsFunc(entries, func(e os.DirEntry) bool { return !strings.HasPrefix(e.Name(), ".") }) {
		t.Fatalf("the volume has %v, %v", entries, err)
	}
	if _, err := os.Lstat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file outside the volume: %v", err)
	}
}

// A valid name is one file of the volume and nothing else. What is there
// instead of a file is never followed, opened or replaced: the value of a
// variable chose the name, so only its file is skipped, with a warning. A name
// the egg spells out fails the start as before.
// Task: TASK-0563 AC-02
func TestInterpolatedNameOnDisk(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host.json")
	if err := os.WriteFile(host, []byte(`{"a":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	for name, setup := range map[string]func(dir string) error{
		"directory": func(dir string) error { return os.MkdirAll(filepath.Join(dir, "c", "world.json"), 0750) },
		"symlink out of the server": func(dir string) error {
			return errors.Join(os.Mkdir(filepath.Join(dir, "c"), 0750), os.Symlink(host, filepath.Join(dir, "c", "world.json")))
		},
		"symlinked directory": func(dir string) error {
			return errors.Join(os.Symlink(filepath.Dir(host), filepath.Join(dir, "c")), os.Rename(host, filepath.Join(filepath.Dir(host), "world.json")), os.Link(filepath.Join(filepath.Dir(host), "world.json"), host))
		},
		"hard link": func(dir string) error {
			return errors.Join(os.Mkdir(filepath.Join(dir, "c"), 0750), os.Link(host, filepath.Join(dir, "c", "world.json")))
		},
		"file instead of the directory": func(dir string) error { return os.WriteFile(filepath.Join(dir, "c"), nil, 0600) },
		"fifo": func(dir string) error {
			return errors.Join(os.Mkdir(filepath.Join(dir, "c"), 0750), unix.Mkfifo(filepath.Join(dir, "c", "world.json"), 0600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, dir, staging := volume(t)
			if err := setup(dir); err != nil {
				t.Fatal(err)
			}
			files := func(text string) []Target {
				f := Target{Path: text, Parser: JSON, Create: true, Edits: set1("a", "1")}
				if strings.Contains(text, "{{") {
					f = rendered(t, f, map[string]string{"NAME": "world"})
				}
				return []Target{f, {Path: "other.json", Parser: JSON, Create: true, Edits: set1("a", "1")}}
			}
			const text = "c/{{var.NAME}}.json"
			var warnings []Warning
			plan, err := PlanWarn(context.Background(), r, staging, files(text), func(w Warning) { warnings = append(warnings, w) })
			if err != nil || len(plan) != 1 || plan[0].Path != "other.json" || !slices.Equal(warnings, []Warning{{Path: text, Code: CodeFailed}}) {
				t.Fatalf("plan %+v, warnings %+v, err %v", plan, warnings, err)
			}
			var fe *FileError
			if _, err = Plan(context.Background(), r, staging, files(text)); !errors.As(err, &fe) || fe.Path != text || strings.Contains(err.Error(), "world") {
				t.Fatalf("err = %v", err)
			}
			_, err = PlanWarn(context.Background(), r, staging, files("c/world.json"), func(w Warning) { t.Errorf("warning %+v", w) })
			if !errors.As(err, &fe) || fe.Path != "c/world.json" {
				t.Fatalf("literal name: err = %v", err)
			}
			if b, _ := os.ReadFile(host); string(b) != `{"a":0}` { //nolint:gosec // test file
				t.Fatalf("host file %q", b)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		r, dir, staging := volume(t)
		target := rendered(t, Target{Path: "c/{{var.NAME}}/{{var.NAME}}-{{var.PORT}}.json", Parser: JSON, Create: true, Edits: set1("a", "1")}, map[string]string{"NAME": "world", "PORT": "25565"})
		plan, err := Plan(context.Background(), r, staging, []Target{target})
		if err != nil || len(plan) != 1 || plan[0].Path != "c/world/world-25565.json" {
			t.Fatalf("%+v, %v", plan, err)
		}
		if err = Publish(context.Background(), r, staging, plan, func(int) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if got := content(t, dir, "c/world/world-25565.json"); got != "{\n  \"a\": 1\n}\n" {
			t.Fatalf("got %q", got)
		}
	})
}

// Two entries never patch the same file: a literal name keeps its file
// whatever a variable says, then the first interpolated name does. The other
// entry is skipped with a warning.
// Task: TASK-0563 AC-02
func TestInterpolatedNameCollision(t *testing.T) {
	vars := map[string]string{"A": "server", "B": "server", "C": "other", "D": "dir"}
	target := func(path, value string) Target {
		f := Target{Path: path, Parser: JSON, Create: true, Edits: set1("by", value)}
		if strings.Contains(path, "{{") {
			f = rendered(t, f, vars)
		}
		return f
	}
	for _, c := range []struct {
		name  string
		files []Target
		want  map[string]string // file: who wrote it
		warn  []string
	}{
		{"literal name later in the egg", []Target{target("{{var.A}}.json", "template"), target("server.json", "literal")}, map[string]string{"server.json": "literal"}, []string{"{{var.A}}.json"}},
		{"two interpolated names", []Target{target("{{var.A}}.json", "first"), target("{{var.B}}.json", "second"), target("{{var.C}}.json", "third")}, map[string]string{"server.json": "first", "other.json": "third"}, []string{"{{var.B}}.json"}},
		{"directory of a literal name", []Target{target("{{var.D}}", "template"), target("dir/a.json", "literal")}, map[string]string{"dir/a.json": "literal"}, []string{"{{var.D}}"}},
		{"file as a directory", []Target{target("{{var.D}}", "first"), target("{{var.D}}/{{var.A}}.json", "second")}, map[string]string{"dir": "first"}, []string{"{{var.D}}/{{var.A}}.json"}},
		{"common prefix is no collision", []Target{target("dir2/a.json", "literal"), target("{{var.D}}", "template")}, map[string]string{"dir2/a.json": "literal", "dir": "template"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, dir, staging := volume(t)
			var warned []string
			plan, err := PlanWarn(context.Background(), r, staging, c.files, func(w Warning) { warned = append(warned, w.Path) })
			if err != nil || !slices.Equal(warned, c.warn) || len(plan) != len(c.want) {
				t.Fatalf("plan %+v, warned %q, err %v", plan, warned, err)
			}
			if err = Publish(context.Background(), r, staging, plan, func(int) error { return nil }); err != nil {
				t.Fatal(err)
			}
			for name, by := range c.want {
				if got := content(t, dir, name); got != "{\n  \"by\": \""+by+"\"\n}\n" {
					t.Errorf("%s = %q, want it by %s", name, got, by)
				}
			}
		})
	}
	// A refused name takes no file from another entry.
	r, _, staging := volume(t)
	vars["A"] = ".."
	files := []Target{target("{{var.A}}", "refused"), target("{{var.B}}.json", "second")}
	if plan, err := PlanWarn(context.Background(), r, staging, files, func(Warning) {}); err != nil || len(plan) != 1 || plan[0].Path != "server.json" {
		t.Fatalf("%+v, %v", plan, err)
	}
}

// Task: TASK-0563 AC-02
func TestValidPathTemplate(t *testing.T) {
	for text, want := range map[string]bool{
		"a/{{var.A}}.json": true, "{{var.A}}": true, "{{var.A}}{{var.B}}": true, "a/..{{var.A}}": true, "a.json": true,
		"": false, "/{{var.A}}": false, "../{{var.A}}": false, "a/../{{var.A}}": false, "a//{{var.A}}": false, "{{var.A}}/": false, "./{{var.A}}": false,
		`a\{{var.A}}`: false, "a\x00{{var.A}}": false, "{{var.A}}\n": false, "\xff{{var.A}}": false, "${A}/{{var.A}}": false, "{{var.A": false, "{{var.A}}{{": false,
		strings.Repeat("a/", 15) + "{{var.A}}": true, strings.Repeat("a/", 16) + "{{var.A}}": false, strings.Repeat("a", 256): false,
	} {
		if got := ValidPathTemplate(text); got != want {
			t.Errorf("ValidPathTemplate(%q) = %v", text, got)
		}
	}
	// Valid parts can still be too long together.
	long := rendered(t, Target{Path: strings.Repeat("{{var.A}}", 4)}, map[string]string{"A": strings.Repeat("a", 64)})
	if long.refused == nil {
		t.Errorf("a name of %d bytes is accepted", len(long.Path))
	}
}

// Every rendered name is a valid path below the text of the egg, and only
// values that are one segment get there.
func FuzzConfigFileName(f *testing.F) {
	for _, value := range escapes {
		f.Add("config/{{var.NAME}}/{{var.OTHER}}.json", value, "world")
		f.Add("{{var.NAME}}{{var.OTHER}}", "world", value)
	}
	f.Add("{{var.NAME}", "a", "b")
	f.Add("{{{{var.NAME}}}}", "a", "b")
	f.Fuzz(func(t *testing.T, text, name, other string) {
		target := Target{Path: text}
		if err := target.RenderPath(renderer(map[string]string{"NAME": name, "OTHER": other})); err != nil || target.refused != nil {
			if target.Path != text {
				t.Fatalf("refused, but the path is %q", target.Path)
			}
			return
		}
		if !ValidPathTemplate(text) || !ValidPath(target.Path) || !filepath.IsLocal(target.Path) || filepath.Clean(target.Path) != target.Path {
			t.Fatalf("%q became %q", text, target.Path)
		}
		if strings.Count(target.Path, "/") != strings.Count(text, "/") {
			t.Fatalf("a value added a directory: %q became %q", text, target.Path)
		}
	})
}

// A message never has the value of a variable: it names an interpolated file
// by the text of the egg, whatever refuses the file and whenever.
// Task: TASK-0563 AC-02
func TestMessagesNameTheTemplate(t *testing.T) {
	const text, value = "c/{{var.NAME}}.txt", "hunter2"
	for name, c := range map[string]struct {
		parser  Parser
		content string
		edits   []Edit
		key     string // of the warning; without one the plan fails
	}{
		"refused edit of a lenient parser": {XML, "<a/>", set1("b.c", "1"), "b.c"},
		"refused edit":                     {JSON, `{"l":1}`, set1("l.k", "1"), ""},
		"file over the size limit":         {JSON, strings.Repeat(" ", MaxFileBytes+1), set1("a", "1"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, dir, staging := volume(t)
			if err := errors.Join(os.Mkdir(filepath.Join(dir, "c"), 0750), os.WriteFile(filepath.Join(dir, "c", value+".txt"), []byte(c.content), 0600)); err != nil {
				t.Fatal(err)
			}
			target := rendered(t, Target{Path: text, Parser: c.parser, Edits: c.edits}, map[string]string{"NAME": value})
			var warnings []Warning
			_, err := PlanWarn(context.Background(), r, staging, []Target{target}, func(w Warning) { warnings = append(warnings, w) })
			if c.key != "" {
				if err != nil || !slices.Equal(warnings, []Warning{{Path: text, Key: c.key, Code: CodeFailed}}) {
					t.Fatalf("warnings %+v, err %v", warnings, err)
				}
				return
			}
			var fe *FileError
			if len(warnings) != 0 || !errors.As(err, &fe) || fe.Path != text || strings.Contains(err.Error(), value) {
				t.Fatalf("warnings %+v, err %v", warnings, err)
			}
		})
	}
	t.Run("publication", func(t *testing.T) {
		r, dir, staging := volume(t)
		files := []Target{rendered(t, Target{Path: text, Parser: JSON, Create: true, Edits: set1("a", "1")}, map[string]string{"NAME": value})}
		plan, err := Plan(context.Background(), r, staging, files)
		if err != nil || len(plan) != 1 || plan[0].Path != "c/"+value+".txt" {
			t.Fatalf("%+v, %v", plan, err)
		}
		// The journal of the command keeps the text of the egg over a restart.
		journal, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		var again []Entry
		if err := json.Unmarshal(journal, &again); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "c", value+".txt"), 0750); err != nil {
			t.Fatal(err)
		}
		var fe *FileError
		err = Publish(context.Background(), r, staging, again, func(int) error { return nil })
		if !errors.As(err, &fe) || fe.Path != text || strings.Contains(err.Error(), value) {
			t.Fatalf("err = %v", err)
		}
	})
}
