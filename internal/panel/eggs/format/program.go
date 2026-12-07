package format

import (
	"regexp"
	"slices"
	"strings"
)

// MaxProgramBytes bounds argv[0] (§ Program rule, rule 1).
const MaxProgramBytes = 4096

// ShellInterpreters are the names § Program rule rejects as argv[0]
// (exact names, no case folding; rule 5).
var ShellInterpreters = []string{"sh", "bash", "dash", "ash", "zsh", "ksh", "mksh", "csh", "tcsh", "fish"}

var programComponent = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)

// ProgramViolation names the part of § Program rule an argv breaks.
type ProgramViolation string

// The violations of § Program rule.
const (
	ProgramOK          ProgramViolation = ""
	ProgramEmpty       ProgramViolation = "argv is empty"
	ProgramPlaceholder ProgramViolation = "argv[0] contains a placeholder"
	ProgramNotPath     ProgramViolation = "argv[0] is not a literal program path"
	ProgramShell       ProgramViolation = "an argv element names a shell interpreter"
	ProgramWrapper     ProgramViolation = "an argv element is a wrapper (env, busybox)"
	ProgramEval        ProgramViolation = "a placeholder follows a code-evaluation option"
)

// validProgramPath is rule 1: fully literal, non-empty, ≤ 4096 bytes, no
// whitespace, control character or NUL; an absolute path, a ./-relative
// path or a bare name whose components match [A-Za-z0-9._+-]+ and none of
// which is . or .. (except a leading ./).
func validProgramPath(p string) ProgramViolation {
	if p == "" || len(p) > MaxProgramBytes {
		return ProgramNotPath
	}
	if strings.Contains(p, "{{") {
		return ProgramPlaceholder
	}
	rest := p
	switch {
	case strings.HasPrefix(rest, "/"):
		rest = rest[1:]
	case strings.HasPrefix(rest, "./"):
		rest = rest[2:]
	}
	if rest == "" {
		return ProgramNotPath
	}
	for c := range strings.SplitSeq(rest, "/") {
		if c == "." || c == ".." || !programComponent.MatchString(c) {
			return ProgramNotPath
		}
	}
	return ProgramOK
}

func baseName(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

func isShell(p string) bool { return slices.Contains(ShellInterpreters, baseName(p)) }

// Wrappers are rejected outright as argv[0] (D56): they could hand the
// command to a program chosen by later, possibly templated, elements.
var Wrappers = []string{"env", "busybox"}

// CheckProgram applies § Program rule (D50 rules 1, 2, 5, D56 and D57) to
// an argv of templates: argv[0] is a fully literal program path; no element
// names a shell interpreter, env or busybox (wrappers are never parsed);
// the operand of a code-evaluation option (-c, -e, …) has no placeholder. The importer, the panel validator and the daemon policy
// apply the same rule.
func CheckProgram(argv []string) ProgramViolation {
	if len(argv) == 0 {
		return ProgramEmpty
	}
	if v := validProgramPath(argv[0]); v != ProgramOK {
		return v
	}
	// D57 (a): no element at all may name a shell or a wrapper, so a
	// literal wrapper (nohup, timeout, nice, setsid, stdbuf, xargs, chroot,
	// …) cannot hand the command to one.
	for _, el := range argv {
		switch name := baseName(el); {
		case isShell(el):
			return ProgramShell
		case slices.Contains(Wrappers, name):
			return ProgramWrapper
		}
	}
	// D57 (b): the operand of a code-evaluation option is literal.
	for i := 0; i+1 < len(argv); i++ {
		if slices.Contains(EvalOptions, argv[i]) && strings.Contains(argv[i+1], "{{") {
			return ProgramEval
		}
	}
	return ProgramOK
}

// EvalOptions are the exact code-evaluation options of common interpreters
// whose operand must not contain a placeholder (D57 b).
var EvalOptions = []string{"-c", "-e", "-E", "--eval", "--command", "-r", "--exec"}
