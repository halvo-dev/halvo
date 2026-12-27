package format

import (
	"strings"

	"github.com/halvo/halvo/gen/egg"
)

// StartupShell is the template location of a shell-mode startup line (D65):
// the daemon renders a declared {{var.NAME}} as the literal text {{NAME}},
// which the image's entrypoint reads from the environment. The panel renders
// nothing and never puts a variable value into the line.
const StartupShell = "startup_shell"

// ValidShellText reports whether line is startup text a shell-mode egg may
// carry: not blank and without a control character other than tab (D67).
func ValidShellText(line string) bool {
	return strings.Trim(line, " \t") != "" && !hasControl(strings.ReplaceAll(line, "\t", " "))
}

// shellLine checks one startup command of a shell-mode egg (D63): exactly one
// template, the startup line. § Startup tokenization and § Program rule do not
// apply; the template grammar, the allowlist and the limits do.
func (v *validator) shellLine(p string, argv []string, declared func(string) bool) {
	if !v.count(p, len(argv), 1, 1) {
		return
	}
	if v.text(p+"/0", argv[0], 1, egg.MaxTemplateBytes) && (!ValidShellText(argv[0]) || !ValidTemplate(argv[0], declared)) {
		v.fail(p + "/0")
	}
}

// shellMode checks the startup mode (D63): argv, shell or absent, and no
// runtime: jvm in shell mode, because the planner cannot splice its flags into
// a line that nothing tokenizes.
func (v *validator) shellMode(d Definition) {
	if d.StartupMode != nil {
		v.oneOf("/startup_mode", *d.StartupMode, StartupModes)
	}
	if d.Shell() && d.JVM() {
		v.fail("/runtime")
	}
}
