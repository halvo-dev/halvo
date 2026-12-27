package importer

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/shared/units"
)

// Import in shell mode (SPEC-0002 D63, D67): an egg whose startup needs a
// shell keeps its lines as the author wrote them, and the container's own
// shell runs them. The importer never runs or splits such a line; it only
// decides the mode, rewrites the placeholders and says so in the report. The
// egg reaches the mode when an admin confirms the preview that shows it.

// startupEntry is one startup command of the source.
type startupEntry struct{ label, text, src string }

// startupEntries lists the startup commands of the source. bad holds those
// that are no strings.
func (t *translator) startupEntries() (entries, bad []startupEntry) {
	if t.format != FormatPLCNv3 {
		if s, ok := t.root.Get("startup").Str(); ok {
			entries = append(entries, startupEntry{"Default", s, "/startup"})
		}
		return entries, nil
	}
	sc := t.root.Get("startup_commands")
	if sc == nil || sc.Kind != Object {
		return nil, nil
	}
	for i, k := range sc.Keys {
		e := startupEntry{label: k, src: pointer("/startup_commands", k)}
		var ok bool
		if e.text, ok = sc.Vals[i].Str(); ok {
			entries = append(entries, e)
		} else {
			bad = append(bad, e)
		}
	}
	return entries, bad
}

// shellWords are the keywords and builtin commands of sh and bash that are no
// program of their own, so a line that starts with one runs only in a shell.
// Builtins that images also have as a program (echo, test, kill) are not here.
var shellWords = []string{
	"!", "[[", "case", "coproc", "do", "done", "elif", "else", "esac", "fi", "for", "function", "if", "in", "select", "then", "time", "until", "while", "{", "}",
	"alias", "bg", "bind", "break", "builtin", "caller", "cd", "command", "compgen", "complete", "compopt", "continue", "declare", "dirs", "disown",
	"enable", "eval", "exec", "exit", "export", "fc", "fg", "getopts", "hash", "help", "history", "jobs", "let", "local", "logout", "mapfile",
	"popd", "pushd", "read", "readarray", "readonly", "return", "set", "shift", "shopt", "source", "suspend", "times", "trap", "type", "typeset",
	"ulimit", "umask", "unalias", "unset", "wait",
}

// needsShell reports why a source startup line cannot run as an argv: the
// construct § Startup tokenization rejects, the part of § Program rule it
// breaks, or a first word that only a shell knows (exec, ulimit). Both are
// empty for a line that can, and for an empty line. The answer does not depend
// on the placeholder rewriting, which changes only the text between the
// braces.
func needsShell(line string) (construct *TokenError, program format.ProgramViolation) {
	argv, err := Tokenize(line)
	if err != nil {
		if !errors.Is(err, ErrEmptyStartup) {
			errors.As(err, &construct)
		}
		return construct, format.ProgramOK
	}
	if program = format.CheckProgram(argv); program == format.ProgramOK && slices.Contains(shellWords, argv[0]) {
		construct = &TokenError{Construct: "the shell command " + argv[0], Offset: len(line) - len(strings.TrimLeft(line, " \t"))}
	}
	return construct, program
}

// NeedsShell reports whether an egg with this source startup line is imported
// in shell mode (D67). The export uses it to report a line that would come
// back in the other mode.
func NeedsShell(line string) bool {
	construct, program := needsShell(line)
	return construct != nil || program != format.ProgramOK
}

// classify decides the startup mode of the egg (D67): one command that needs
// a shell puts all of them in shell mode, because the mode belongs to the egg
// (D63). It runs before the variables, whose names depend on the mode (D66).
func (t *translator) classify() {
	entries, _ := t.startupEntries()
	for _, e := range entries[:min(len(entries), format.MaxStartupCommands)] {
		if NeedsShell(e.text) {
			t.shell = true
			return
		}
	}
}

// reservedName reports whether a variable must be renamed: a name Halvo sets
// itself, or one that changes how the shell of a shell-mode egg behaves (D66).
func (t *translator) reservedName(env string) bool {
	return format.Reserved(env) || t.shell && format.ShellReserved(env)
}

// shellLine translates one startup command of a shell-mode egg: the source
// line byte for byte, with only its placeholders rewritten (D67).
func (t *translator) shellLine(def *format.Definition, e startupEntry, tgt string) []string {
	if strings.Trim(e.text, " \t") == "" {
		t.errorf(CodeFieldMissing, e.src, tgt+"/argv", "The startup command is empty.")
		return []string{}
	}
	switch construct, program := needsShell(e.text); {
	case construct != nil:
		t.warnf(CodeStartupShellConstruct, e.src, tgt+"/argv", "The startup command uses a shell construct: %s; the egg is imported in shell mode.", construct.Error())
	case program != format.ProgramOK:
		t.warnf(CodeStartupShellInterpreter, e.src, tgt+"/argv/0", "The startup command breaks the program rule: %s; the egg is imported in shell mode.", string(program))
	}
	at := tgt + "/argv/0"
	line := t.rewrite(e.text, e.src, at)
	declared := func(name string) bool { _, ok := def.Variable(name); return ok }
	_, kind := format.Placeholders(line, declared)
	switch {
	case !format.ValidShellText(line):
		t.errorf(CodeFieldInvalid, e.src, at, "The startup command contains a line break or another control character.")
	case kind == egg.ErrorTooLong:
		t.errorf(CodeLimitExceeded, e.src, at, "The startup command is longer than %s or has more than %d placeholders.",
			units.Bound(egg.MaxTemplateBytes), egg.MaxPlaceholdersPerTemplate)
	case kind == egg.ErrorSyntax:
		t.errorf(CodeFieldInvalid, e.src, at, "The startup command has an incomplete or nested placeholder.")
	}
	for _, name := range t.renamedReferences(line) {
		t.warnf(CodeScriptReferencesRenamed, e.src, at, "The startup command refers to %s, which was renamed to %s; shell code is not rewritten.", quote(name), quote(t.rename[name]))
	}
	return []string{truncateBytes(line, egg.MaxTemplateBytes)}
}

// parameterRe matches a parameter expansion and captures its name: $NAME,
// ${NAME}, ${NAME:-…}, ${#NAME} and ${!NAME}.
var parameterRe = regexp.MustCompile(`\$(?:\{[#!]?)?([A-Za-z_][A-Za-z0-9_]*)`)

// renamedReferences returns the source names of renamed variables that line
// reads as a shell parameter, each once and in the order of the line.
func (t *translator) renamedReferences(line string) []string {
	var names []string
	seen := map[string]bool{}
	for _, m := range parameterRe.FindAllStringSubmatch(line, -1) {
		if env, ok := t.rename[m[1]]; ok && env != m[1] && !seen[m[1]] {
			names = append(names, m[1])
		}
		seen[m[1]] = true
	}
	return names
}
