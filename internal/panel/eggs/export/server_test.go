package export_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// The startup line of a server is the one of the exported file, and in shell
// mode it comes back from it unchanged.
//
// Task: TASK-0528 AC-02
func TestServerStartupLine(t *testing.T) {
	argv := base()
	argv.Startup = []format.StartupCommand{{Label: "Default", Argv: []string{"java", "-Xmx{{server.heap_mib}}M", "a b", "{{var.HALVO_TEST_GREETING}}"}}}
	shell := base()
	shell.StartupMode = ptr(format.StartupModeShell)
	shell.Startup = []format.StartupCommand{{Label: "Default", Argv: []string{`java $( [ -f x ] && echo -x) -p {{server.container_port}} "{{var.HALVO_TEST_GREETING}}"`}}}
	for name, c := range map[string]struct {
		def  format.Definition
		line string
	}{
		"argv":  {argv, `java -Xmx{{SERVER_MEMORY}}M "a b" {{HALVO_TEST_GREETING}}`},
		"shell": {shell, `java $( [ -f x ] && echo -x) -p {{SERVER_PORT}} "{{HALVO_TEST_GREETING}}"`},
	} {
		got := export.StartupLine(c.def, c.def.Startup[0].Argv)
		if file := member(t, c.def, export.FormatPTDLv2, "startup"); got != c.line || got != file {
			t.Errorf("%s: %q, the file has %q, want %q", name, got, file, c.line)
		}
	}
	native := shell.Startup[0].Argv[0]
	if got := importer.StartupLine(shell, export.StartupLine(shell, []string{native})); got != native {
		t.Errorf("the line came back as %q", got)
	}
	// A placeholder without a counterpart is left out here and stays there.
	if got := export.StartupLine(shell, []string{"./srv {{server.disk_mib}} -x"}); got != "./srv  -x" {
		t.Errorf("without a counterpart: %q", got)
	}
	for line, want := range map[string]string{
		"./srv {{ SERVER_IP }} {{env.HALVO_TEST_GREETING}} $HOME": "./srv {{server.ip}} {{var.HALVO_TEST_GREETING}} $HOME",
		"./srv {{MISSING}} {{var.HALVO_TEST_GREETING}} {{":        "./srv {{MISSING}} {{var.HALVO_TEST_GREETING}} {{",
	} {
		if got := importer.StartupLine(shell, line); got != want {
			t.Errorf("%q became %q, want %q", line, got, want)
		}
	}
}

// The rules of a variable are the ones of the exported file.
//
// Task: TASK-0528 AC-01
func TestServerRuleList(t *testing.T) {
	def := base()
	for i, r := range []format.Rules{
		{Type: "string", Required: true, MaxLength: ptr[int64](20)},
		{Type: "integer", Minimum: ptr[int64](1), Maximum: ptr[int64](9)},
		{Type: "enum", Required: true, Values: []string{"a", "b|c"}},
	} {
		name := fmt.Sprintf("V%d", i)
		def.Variables = append(def.Variables, format.Variable{EnvName: name, Name: name, UserAccess: "write", Rules: r})
	}
	for i, v := range def.Variables {
		text, list := member(t, def, export.FormatPTDLv2, "variables", fmt.Sprint(i), "rules"), member(t, def, export.FormatPLCNv3, "variables", fmt.Sprint(i), "rules")
		if got := strings.Join(export.RuleList(v.Rules, export.FormatPTDLv2), "|"); got != text {
			t.Errorf("%s: %q, the file has %q", v.EnvName, got, text)
		}
		want := []string{}
		for _, rule := range list.([]any) {
			want = append(want, rule.(string))
		}
		if got := export.RuleList(v.Rules, export.FormatPLCNv3); !slices.Equal(got, want) {
			t.Errorf("%s: %q, the file has %q", v.EnvName, got, want)
		}
	}
}
