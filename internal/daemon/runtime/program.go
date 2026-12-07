package runtime

import (
	"regexp"
	"slices"
	"strings"
)

// shells are the interpreters of § Program rule, rule 2 (exact names).
var shells = []string{"sh", "bash", "dash", "ash", "zsh", "ksh", "mksh", "csh", "tcsh", "fish"}

var programComponent = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)

// name is the last path component of x.
func name(x string) string {
	if i := strings.LastIndex(x, "/"); i >= 0 {
		return x[i+1:]
	}
	return x
}

// literalProgram is rule 1: argv[0] is fully literal and a program path — an
// absolute path, a ./-relative path or a bare command name, every component
// matching [A-Za-z0-9._+-]+ and none "." (except a leading ./) or "..".
func literalProgram(p string) bool {
	if p == "" || len(p) > 4096 || strings.Contains(p, "{{") {
		return false
	}
	for _, r := range p {
		if r <= ' ' || r == 0x7f || r == 0x85 || r == 0xa0 {
			return false
		}
	}
	rest := p
	switch {
	case strings.HasPrefix(rest, "/"):
		rest = rest[1:]
	case strings.HasPrefix(rest, "./"):
		rest = rest[2:]
	}
	for _, c := range strings.Split(rest, "/") {
		if c == "." || c == ".." || !programComponent.MatchString(c) {
			return false
		}
	}
	return true
}

// evalOptions are the exact code-evaluation options of common interpreters
// whose following element must not hold a placeholder (D57 b).
var evalOptions = []string{"-c", "-e", "-E", "--eval", "--command", "-r", "--exec"}

// forbidden reports a shell interpreter (rule 2), env or busybox (D56).
func forbidden(element string) bool {
	n := name(element)
	return slices.Contains(shells, n) || n == "env" || n == "busybox"
}

// ProgramAllowed is § Program rule (D50, D56, D57) as the daemon policy
// applies it before Docker:
//   - argv[0] is a literal program path (rule 1);
//   - no argv element's last path component is a shell interpreter (rule 2),
//     env or busybox (D56, D57 a), so wrappers such as nohup, timeout, nice,
//     setsid, stdbuf, xargs or chroot cannot start a shell; names compare
//     exactly (rule 5);
//   - the element directly after an exact code-evaluation option (-c, -e,
//     -E, --eval, --command, -r, --exec) holds no placeholder (D57 b).
//
// The runtime applies it again to the rendered argv, so a variable value
// that renders to an interpreter name anywhere in the argv is refused too.
func ProgramAllowed(argv []string) bool {
	if len(argv) == 0 || !literalProgram(argv[0]) {
		return false
	}
	for i, a := range argv {
		if forbidden(a) {
			return false
		}
		if i+1 < len(argv) && slices.Contains(evalOptions, a) && strings.Contains(argv[i+1], "{{") {
			return false
		}
	}
	return true
}
