package format_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// shellBase is a valid shell-mode definition with a writable installer.
func shellBase() format.Definition {
	d := base()
	d.StartupMode = ptr(format.StartupModeShell)
	d.Install.Rootfs = ptr(format.RootfsWritable)
	d.Startup = []format.StartupCommand{
		{Label: "Default", Argv: []string{`./update.sh && exec java -Xmx{{server.heap_mib}}M -jar "{{var.SERVER_JARFILE}}" | tee $(date +%F).log`}},
		{Label: "Bash", Argv: []string{"bash -c\t'./start.sh ${BUILD}'"}},
	}
	return d
}

// AC-02: the startup mode and the installer rootfs are part of the
// definition with their own rules (SPEC-0002 D63, D66, D68).
// Task: TASK-0564 AC-02
func TestShellModeRules(t *testing.T) {
	if errs := format.Validate(shellBase()); len(errs) > 0 {
		t.Fatalf("shell base invalid: %v", pointers(errs))
	}
	line := func(s string) func(*format.Definition) {
		return func(d *format.Definition) { d.Startup[0].Argv = []string{s} }
	}
	for name, mut := range map[string]func(*format.Definition){
		"line of 4 KiB":      line(strings.Repeat("a", egg.MaxTemplateBytes)),
		"64 placeholders":    line(strings.Repeat("{{server.id}}", egg.MaxPlaceholdersPerTemplate)),
		"a tab":              line("java\t-jar x.jar"),
		"a wrapper":          line("env X=1 busybox sh -c 'exec {{var.BUILD}}'"),
		"no install script":  func(d *format.Definition) { d.Install = nil },
		"read-only explicit": func(d *format.Definition) { d.Install.Rootfs = ptr(format.RootfsReadOnly) },
	} {
		d := shellBase()
		mut(&d)
		if errs := format.Validate(d); len(errs) > 0 {
			t.Errorf("%s rejected: %v", name, pointers(errs))
		}
	}
	bad := []struct {
		name    string
		mut     func(*format.Definition)
		pointer string
	}{
		{"unknown rootfs", func(d *format.Definition) { d.Install.Rootfs = ptr("rw") }, "/install/rootfs"},
		{"two elements", func(d *format.Definition) { d.Startup[1].Argv = []string{"java", "-jar"} }, "/startup/1/argv"},
		{"no element", func(d *format.Definition) { d.Startup[0].Argv = nil }, "/startup/0/argv"},
		{"empty line", line(""), "/startup/0/argv/0"},
		{"blank line", line(" \t "), "/startup/0/argv/0"},
		{"newline", line("java\nid"), "/startup/0/argv/0"},
		{"carriage return", line("java\r"), "/startup/0/argv/0"},
		{"NUL", line("java\x00"), "/startup/0/argv/0"},
		{"escape character", line("java \x1b[0m"), "/startup/0/argv/0"},
		{"delete character", line("java\x7f"), "/startup/0/argv/0"},
		{"invalid UTF-8", line("java \xff"), "/startup/0/argv/0"},
		{"line over 4 KiB", line(strings.Repeat("a", egg.MaxTemplateBytes+1)), "/startup/0/argv/0"},
		{"65 placeholders", line(strings.Repeat("{{server.id}}", egg.MaxPlaceholdersPerTemplate+1)), "/startup/0/argv/0"},
		{"environment form", line("java {{SERVER_JARFILE}}"), "/startup/0/argv/0"},
		{"daemon configuration", line("java {{config.token}}"), "/startup/0/argv/0"},
		{"undeclared variable", line("java {{var.NOPE}}"), "/startup/0/argv/0"},
		{"splice", line("java {{JVM_OPTS}} -jar x.jar"), "/startup/0/argv/0"},
		{"runtime jvm", func(d *format.Definition) {
			d.Runtime = ptr(format.RuntimeJVM)
			d.Images[0].JavaMajor = ptr[int64](21)
		}, "/runtime"},
	}
	for _, c := range bad {
		d := shellBase()
		c.mut(&d)
		if got := pointers(format.Validate(d)); !slices.Equal(got, []string{c.pointer}) {
			t.Errorf("%s: pointers %q, want only %s", c.name, got, c.pointer)
		}
	}
	for _, mode := range []string{"", "bash", "SHELL"} {
		d := base()
		d.StartupMode = ptr(mode)
		if got := pointers(format.Validate(d)); !slices.Equal(got, []string{"/startup_mode"}) {
			t.Errorf("mode %q: pointers %q", mode, got)
		}
	}
	// The same line is no argv: the program rule still guards argv mode (D50).
	d := shellBase()
	d.StartupMode = nil
	if got := pointers(format.Validate(d)); !slices.Contains(got, "/startup/0/argv/0") {
		t.Errorf("a shell line passes as an argv: %v", got)
	}
}

// AC-02: names that change how a shell starts or expands (D66) are refused
// where a shell sees them, and only there: no stored argv egg turns invalid.
// Task: TASK-0564 AC-02
func TestShellReservedNames(t *testing.T) {
	if len(egg.ShellReservedEnv()) == 0 {
		t.Fatal("no shell-sensitive names")
	}
	declare := func(d format.Definition, name string) []string {
		d.Variables = append(d.Variables, format.Variable{EnvName: name, Name: "Shell name", UserAccess: "write",
			Rules: format.Rules{Type: "string"}})
		return pointers(format.Validate(d))
	}
	for _, name := range egg.ShellReservedEnv() {
		want := []string{"/variables/5/env_name"}
		if got := declare(shellBase(), name); !slices.Equal(got, want) {
			t.Errorf("%s in shell mode: %v", name, got)
		}
		argv := base()
		argv.Install.Rootfs = ptr(format.RootfsWritable)
		if got := declare(argv, name); !slices.Equal(got, want) {
			t.Errorf("%s with a writable installer: %v", name, got)
		}
		if format.Reserved(name) {
			continue // reserved in every egg
		}
		if got := declare(base(), name); len(got) > 0 {
			t.Errorf("%s in argv mode with a read-only installer: %v", name, got)
		}
	}
}

// AC-02: canonical JSON has startup_mode and rootfs only for shell and
// writable, so the bytes of every argv egg stay what they were.
// Task: TASK-0564 AC-02
func TestShellModeRoundTrip(t *testing.T) {
	canon, err := format.Canonical(shellBase())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(canon, []byte(`,"startup_mode":"shell"}`)) || !bytes.Contains(canon, []byte(`"timeout_seconds":1800,"rootfs":"writable"}`)) {
		t.Fatalf("startup_mode or rootfs missing: %s", canon)
	}
	back, errs, err := format.DecodeJSON(canon)
	if err != nil || len(errs) > 0 {
		t.Fatalf("decode: %v %v", err, pointers(errs))
	}
	stored, err := format.ParseCanonical(canon)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []format.Definition{back, stored, stored.Clone()} {
		if again, _ := format.Canonical(d); !bytes.Equal(canon, again) || !d.Shell() || !d.WritableInstaller() {
			t.Fatalf("shell definition does not round-trip: %s", again)
		}
	}

	plain, _ := format.Canonical(base())
	explicit := base()
	explicit.StartupMode, explicit.Install.Rootfs = ptr(format.StartupModeArgv), ptr(format.RootfsReadOnly)
	if errs := format.Validate(explicit); len(errs) > 0 {
		t.Fatalf("explicit defaults rejected: %v", pointers(errs))
	}
	if got, _ := format.Canonical(explicit); !bytes.Equal(got, plain) {
		t.Fatalf("explicit defaults change the canonical form: %s", got)
	}
	if explicit.StartupMode == nil || explicit.Install.Rootfs == nil {
		t.Error("Canonical changed its argument")
	}
	if explicit.Shell() || explicit.WritableInstaller() || base().Shell() {
		t.Error("the defaults read as shell mode")
	}
	if bytes.Contains(plain, []byte("startup_mode")) || bytes.Contains(plain, []byte("rootfs")) {
		t.Fatalf("absent members rendered: %s", plain)
	}

	for _, c := range []struct{ old, bad, pointer string }{
		{`"startup_mode":"shell"`, `"startup_mode":null`, "/startup_mode"},
		{`"startup_mode":"shell"`, `"startup_mode":true`, "/startup_mode"},
		{`"rootfs":"writable"`, `"rootfs":null`, "/install/rootfs"},
		{`"rootfs":"writable"`, `"rootfs":1`, "/install/rootfs"},
	} {
		src := bytes.Replace(canon, []byte(c.old), []byte(c.bad), 1)
		if _, errs, err := format.DecodeJSON(src); err != nil || !slices.Contains(pointers(errs), c.pointer) {
			t.Errorf("%s: %v %v", c.bad, err, pointers(errs))
		}
	}
}

// AC-03: the panel accepts exactly the startup_shell templates the daemon
// can render; whether a server value fits its pattern is known only there.
// Task: TASK-0564 AC-03
func TestShellConformanceVectors(t *testing.T) {
	seen := 0
	for _, v := range egg.LocationVectors() {
		if v.Location != format.StartupShell {
			continue
		}
		seen++
		d := shellBase()
		d.Startup = d.Startup[:1]
		d.Startup[0].Argv = []string{v.Template}
		d.Variables = nil
		for name := range v.Context.Vars {
			d.Variables = append(d.Variables, format.Variable{EnvName: name, Name: name, UserAccess: "write", Rules: format.Rules{Type: "string"}})
		}
		valid := len(format.Validate(d)) == 0
		if want := v.Error == "" || v.Error == egg.ErrorValueInvalid; valid != want {
			t.Errorf("%s: valid %v, want %v (%s)", v.Name, valid, want, v.Error)
		}
	}
	if seen == 0 {
		t.Fatal("no startup_shell vectors")
	}
}
