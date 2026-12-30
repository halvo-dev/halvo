package application

import (
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// Any line is a startup of an egg in shell mode. An egg with arguments has only
// its own commands.
//
// Task: TASK-0528 AC-02 (D32)
func TestStartupOfAnEgg(t *testing.T) {
	t.Parallel()
	args := format.TestServer()
	shell := format.Definition{StartupMode: new(format.StartupModeShell), Startup: []format.StartupCommand{{Label: "Default", Argv: []string{"sh ./run.sh {{var.GREETING}}"}}},
		Variables: []format.Variable{{EnvName: "GREETING"}}}
	for _, tc := range []struct {
		def        format.Definition
		line       string
		label, own string
		ok         bool
	}{
		{args, export.StartupLine(args, args.Startup[0].Argv), args.Startup[0].Label, "", true},
		{args, "sh -c 'something else'", "", "", false},
		{shell, "sh ./run.sh {{GREETING}}", "Default", "", true},
		{shell, "sh -c 'something else'", "", "sh -c 'something else'", true},
	} {
		label, own, ok := startupOf(tc.def, tc.line)
		if text(label) != tc.label || text(own) != tc.own || ok != tc.ok {
			t.Errorf("%s: %q, %q, %v", tc.line, text(label), text(own), ok)
		}
	}
}
