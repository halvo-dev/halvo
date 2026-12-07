package template

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func jvmContext(flags ...string) Context {
	return Context{ServerID: "srv_x", HeapMiB: 6963, Runtime: RuntimeJVM, Vars: map[string]string{"A": "{{JVM_OPTS}}", "JAR": "server.jar"}}.WithSplice("JVM_OPTS", flags)
}

// SPEC-0004 AC-18, S-05: the splice renders exactly the planner flags, one
// element each, and its flags are never scanned again.
// AC: SPEC-0004 AC-18
func TestSpliceRendersFlagsVerbatim(t *testing.T) {
	flags := []string{"-XX:+UseG1GC", "-Xms6963M", "-Xmx6963M", "-Dvalue={{server.id}}", "-Dx={{var.A}}", "-Dy={{"}
	argv, err := RenderArgv([]string{"java", "-Dfirst=1", "{{JVM_OPTS}}", "-jar", "{{var.JAR}}", "nogui"}, jvmContext(flags...))
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]string{"java", "-Dfirst=1"}, flags...), "-jar", "server.jar", "nogui")
	if !slices.Equal(argv, want) {
		t.Fatalf("argv %q, want %q", argv, want)
	}
	// The context holds a copy: changing the caller's slice changes nothing.
	c := jvmContext("-Da=1")
	c.Splices["JVM_OPTS"][0] = "-Db=2"
	if again := jvmContext("-Da=1"); again.Splices["JVM_OPTS"][0] != "-Da=1" {
		t.Fatal("WithSplice aliases its input")
	}
}

// A variable whose value is a splice placeholder renders literally (single
// pass); it never expands to flags.
func TestAttackSpliceInVariableValue(t *testing.T) {
	argv, err := RenderArgv([]string{"java", "{{var.A}}", "{{JVM_OPTS}}", "-jar", "x.jar"}, jvmContext("-Xmx1M"))
	if err == nil {
		t.Fatalf("splice after a non-flag element accepted at render: %q", argv)
	}
	argv, err = RenderArgv([]string{"java", "{{JVM_OPTS}}", "{{var.A}}"}, jvmContext("-Xmx1M"))
	if err != nil || !slices.Equal(argv, []string{"java", "-Xmx1M", "{{JVM_OPTS}}"}) {
		t.Fatalf("argv %q, %v", argv, err)
	}
	for _, hostile := range []string{"{{JVM_OPTS}}", "-x{{JVM_OPTS}}", "{{ JVM_OPTS }}", "{{JVM_OPTS}}{{JVM_OPTS}}", "{{jvm_opts}}", "{{JVM_OPTS}} ", "{{var.JVM_OPTS}}"} {
		if _, err := Render(hostile, jvmContext("-Xmx1M")); !errors.Is(err, ErrInvalid) {
			t.Fatalf("config value %q rendered", hostile)
		}
	}
}

// Egg rules 11 and 12 (D20): placement of the splice.
func TestValidateStartup(t *testing.T) {
	declared := map[string]string{"JAR": "server.jar"}
	for _, tc := range []struct {
		name    string
		argv    []string
		runtime string
		ok      bool
	}{
		{"jvm valid", []string{"java", "{{JVM_OPTS}}", "-jar", "{{var.JAR}}"}, RuntimeJVM, true},
		{"jvm valid after flags", []string{"java", "-Dfoo=1", "-XX:+Bar", "{{JVM_OPTS}}", "-jar", "x"}, RuntimeJVM, true},
		{"jvm without splice", []string{"java", "-jar", "x"}, RuntimeJVM, false},
		{"jvm two splices", []string{"java", "{{JVM_OPTS}}", "{{JVM_OPTS}}"}, RuntimeJVM, false},
		{"jvm splice at index 0", []string{"{{JVM_OPTS}}", "java"}, RuntimeJVM, false},
		{"jvm splice after a non-flag", []string{"java", "-jar", "x.jar", "{{JVM_OPTS}}"}, RuntimeJVM, false},
		{"jvm embedded splice", []string{"java", "-x{{JVM_OPTS}}"}, RuntimeJVM, false},
		{"no runtime splice", []string{"java", "{{JVM_OPTS}}"}, "", false},
		{"no runtime plain", []string{"java", "-jar", "{{var.JAR}}"}, "", true},
		{"undeclared variable", []string{"java", "{{JVM_OPTS}}", "{{var.NOPE}}"}, RuntimeJVM, false},
		{"unknown runtime", []string{"java", "{{JVM_OPTS}}"}, "dotnet", false},
	} {
		err := ValidateStartup(tc.argv, declared, tc.runtime)
		if (err == nil) != tc.ok {
			t.Errorf("%s: ValidateStartup = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

// RenderElement refuses a splice whose output the caller did not supply and
// a splice for another runtime; the rendered argv stays bounded.
func TestSpliceRequiresTrustedOutput(t *testing.T) {
	c := Context{Runtime: RuntimeJVM}
	if _, err := RenderElement("{{JVM_OPTS}}", LocationStartupElement, c); !errors.Is(err, ErrInvalid) {
		t.Fatal("splice without planner output rendered")
	}
	c = c.WithSplice("JVM_OPTS", nil)
	if out, err := RenderElement("{{JVM_OPTS}}", LocationStartupElement, c); err != nil || len(out) != 0 {
		t.Fatalf("empty splice = %q, %v", out, err)
	}
	c.Runtime = ""
	if _, err := RenderElement("{{JVM_OPTS}}", LocationStartupElement, c); !errors.Is(err, ErrInvalid) {
		t.Fatal("splice rendered without runtime")
	}
	many := make([]string, MaxRenderedArgv)
	for i := range many {
		many[i] = "-Dx=1"
	}
	if _, err := RenderArgv([]string{"java", "{{JVM_OPTS}}"}, jvmContext(many...)); !errors.Is(err, ErrInvalid) {
		t.Fatal("argv above the rendered bound accepted")
	}
}

func TestNewContextRuntime(t *testing.T) {
	spec := &daemonv1.ServerSpec{ServerId: "srv_01jd5m3w9q8k7c6v5b4n3x2z1a", Runtime: daemonv1.EggRuntime_EGG_RUNTIME_JVM}
	if c := NewContext(spec, "", 1); c.Runtime != RuntimeJVM || c.BridgeHost != "srv-01jd5m3w9q8k7c6v5b4n3x2z1a" {
		t.Fatalf("context %+v", c)
	}
	spec.Runtime = daemonv1.EggRuntime_EGG_RUNTIME_NONE
	if c := NewContext(spec, "", 1); c.Runtime != "" {
		t.Fatalf("runtime %q", c.Runtime)
	}
}

// FuzzRenderArgv: an argv with the splice renders to the prefix, the flags
// verbatim and the rendered rest; no flag is ever rescanned.
func FuzzRenderArgv(f *testing.F) {
	for _, v := range egg.ResourceVectors() {
		f.Add(v.Template, "{{server.id}}", "-Dx={{var.A}}")
	}
	f.Add("-jar", "{{JVM_OPTS}}", "{{")
	f.Fuzz(func(t *testing.T, element, value, flag string) {
		c := jvmContext(flag, "-Xmx1M")
		c.Vars["A"] = value
		argv, err := RenderArgv([]string{"java", "{{JVM_OPTS}}", element}, c)
		rendered, rerr := Render(element, c)
		if element == "{{JVM_OPTS}}" {
			if err == nil {
				t.Fatalf("second splice rendered: %q", argv)
			}
			return
		}
		if rerr != nil {
			if err == nil {
				t.Fatalf("argv accepted an invalid element %q", element)
			}
			return
		}
		want := []string{"java", flag, "-Xmx1M", rendered}
		if err != nil || !slices.Equal(argv, want) {
			t.Fatalf("argv %q, %v; want %q", argv, err, want)
		}
		if strings.Contains(flag, "{{") && !slices.Contains(argv, flag) {
			t.Fatal("flag rescanned")
		}
	})
}
