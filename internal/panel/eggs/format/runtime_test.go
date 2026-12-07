package format_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// jvmBase is a valid runtime: jvm definition (SPEC-0004 D20).
func jvmBase() format.Definition {
	d := base()
	d.Runtime = ptr(format.RuntimeJVM)
	d.Images[0].JavaMajor = ptr[int64](21)
	d.Startup[0].Argv = []string{"java", "-Dterminal.jline=false", "{{JVM_OPTS}}", "-jar", "{{var.SERVER_JARFILE}}", "nogui"}
	return d
}

// SPEC-0004 AC-30: egg validation rules 10–12 with their pointers.
// AC: SPEC-0004 AC-30
func TestRuntimeRules(t *testing.T) {
	if errs := format.Validate(jvmBase()); len(errs) > 0 {
		t.Fatalf("jvm base invalid: %v", pointers(errs))
	}
	argv := func(a ...string) func(*format.Definition) {
		return func(d *format.Definition) { d.Startup[0].Argv = a }
	}
	cases := []struct {
		name    string
		jvm     bool
		mut     func(*format.Definition)
		pointer string
	}{
		// Rule 10.
		{"unknown runtime", true, func(d *format.Definition) { d.Runtime = ptr("python") }, "/runtime"},
		{"jvm without java_major", true, func(d *format.Definition) { d.Images[0].JavaMajor = nil }, "/images/0/java_major"},
		{"java_major without runtime", false, func(d *format.Definition) { d.Images[0].JavaMajor = ptr[int64](21) }, "/images/0/java_major"},
		{"java_major 7", true, func(d *format.Definition) { d.Images[0].JavaMajor = ptr[int64](7) }, "/images/0/java_major"},
		{"java_major 100", true, func(d *format.Definition) { d.Images[0].JavaMajor = ptr[int64](100) }, "/images/0/java_major"},
		{"second image without java_major", true, func(d *format.Definition) {
			d.Images = append(d.Images, format.Image{Label: "Java 17", Ref: "ghcr.io/pterodactyl/yolks:java_17"})
		}, "/images/1/java_major"},
		// Rule 11.
		{"no splice", true, argv("java", "-jar", "server.jar"), "/startup/0/argv"},
		{"two splices", true, argv("java", "{{JVM_OPTS}}", "{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/2"},
		{"splice at index 0", true, argv("{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/0"},
		{"non-option before the splice", true, argv("java", "server", "{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/1"},
		{"literal heap flag", true, argv("java", "{{JVM_OPTS}}", "-Xmx2G", "-jar", "s.jar"), "/startup/0/argv/2"},
		{"templated heap flag", true, argv("java", "-Xms{{server.heap_mib}}M", "{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/1"},
		{"GC flag", true, argv("java", "-XX:+UseG1GC", "{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/1"},
		{"heap alias", true, argv("java", "{{JVM_OPTS}}", "-XX:MaxHeapSize=1g", "-jar", "s.jar"), "/startup/0/argv/2"},
		{"processor count", true, argv("java", "{{JVM_OPTS}}", "-XX:ActiveProcessorCount=2", "-jar", "s.jar"), "/startup/0/argv/2"},
		{"THP flag", true, argv("java", "{{JVM_OPTS}}", "-XX:-UseTransparentHugePages", "-jar", "s.jar"), "/startup/0/argv/2"},
		{"option file", true, argv("java", "-XX:VMOptionsFile=opts", "{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/1"},
		{"RAM percentage", true, argv("java", "-XX:MaxRAMPercentage=75", "{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/1"},
		// Rule 12.
		{"splice without runtime", false, argv("java", "{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/1"},
		{"splice inside an element", true, argv("java", "-x{{JVM_OPTS}}", "{{JVM_OPTS}}", "-jar", "s.jar"), "/startup/0/argv/1"},
		{"splice in a config value", true, func(d *format.Definition) { d.ConfigFiles[0].Edits[0].Value = "{{JVM_OPTS}}" }, "/config_files/0/edits/0/value"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := base()
			if c.jvm {
				d = jvmBase()
			}
			c.mut(&d)
			if got := pointers(format.Validate(d)); !slices.Contains(got, c.pointer) {
				t.Fatalf("pointers %v, want %s", got, c.pointer)
			}
		})
	}
	// Planner-owned flags outside the splice are fine without runtime (an
	// imported egg keeps its own flags, D26).
	d := base()
	d.Startup[0].Argv = []string{"java", "-Xmx{{server.heap_mib}}M", "-XX:+UseG1GC", "-jar", "s.jar"}
	if errs := format.Validate(d); len(errs) > 0 {
		t.Fatalf("egg without runtime: %v", pointers(errs))
	}
}

// SPEC-0004 AC-30: a halvo.egg/v1 source with runtime round-trips; a
// definition without runtime keeps its SPEC-0002 canonical bytes.
// AC: SPEC-0004 AC-30
func TestRuntimeRoundTrip(t *testing.T) {
	canon, err := format.Canonical(jvmBase())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(canon, []byte(`,"runtime":"jvm"}`)) || !strings.Contains(string(canon), `"java_major":21}`) {
		t.Fatalf("runtime or java_major missing: %s", canon)
	}
	back, errs, err := format.DecodeJSON(canon)
	if err != nil || len(errs) > 0 {
		t.Fatalf("decode: %v %v", err, pointers(errs))
	}
	again, _ := format.Canonical(back)
	if !bytes.Equal(canon, again) {
		t.Fatal("runtime definition does not round-trip")
	}
	plain, _ := format.Canonical(base())
	if strings.Contains(string(plain), "runtime") || strings.Contains(string(plain), "java_major") {
		t.Fatalf("absent runtime rendered: %s", plain)
	}
	for _, bad := range []string{`,"runtime":null}`, `,"runtime":1}`} {
		src := bytes.Replace(canon, []byte(`,"runtime":"jvm"}`), []byte(bad), 1)
		if _, errs, err := format.DecodeJSON(src); err != nil || !slices.Contains(pointers(errs), "/runtime") {
			t.Fatalf("%s: %v %v", bad, err, pointers(errs))
		}
	}
	src := bytes.Replace(canon, []byte(`"java_major":21`), []byte(`"java_major":null`), 1)
	if _, errs, _ := format.DecodeJSON(src); !slices.Contains(pointers(errs), "/images/0/java_major") {
		t.Fatalf("null java_major: %v", pointers(errs))
	}
}
