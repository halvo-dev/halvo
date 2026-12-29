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

// Variables are the declared variables of a source, as far as its startup
// lines depend on them. The rules of a variable are read once, however often
// the lines name it (S-07).
type Variables struct {
	declared func(name string) bool
	// rules returns the source rules of a declared variable; ok is false if
	// they cannot be read.
	rules func(name string) (list []string, ok bool)
	tick  func() error
	free  map[string]bool
}

// NewVariables returns the variables with these source rules by name.
func NewVariables(rules map[string][]string) *Variables {
	return &Variables{
		declared: func(name string) bool { _, ok := rules[name]; return ok },
		rules:    func(name string) ([]string, bool) { list, ok := rules[name]; return list, ok },
		tick:     func() error { return nil },
		free:     map[string]bool{},
	}
}

// NeedsShell reports whether an egg with this source startup line is imported
// in shell mode (D67). The export uses it to report a line that would come
// back in the other mode.
func (v *Variables) NeedsShell(line string) bool {
	need, _ := v.needsShell(line)
	return need
}

func (v *Variables) needsShell(line string) (bool, error) {
	if construct, program := needsShell(line); construct == nil && program == format.ProgramOK {
		names, err := v.argumentWords(line)
		return len(names) > 0, err
	}
	return true, nil
}

// freeText reports whether the rules of a declared variable are such.
func (v *Variables) freeText(name string) bool {
	free, known := v.free[name]
	if !known {
		list, ok := v.rules(name)
		free = ok && freeText(list)
		v.free[name] = free
	}
	return free
}

// argumentName matches the names that community eggs give a variable for
// arguments of the operator's choice: ARGS, EXTRA_ARGS, STARTUP_PARAMS,
// OPTIONS. The name decides, because nothing else tells such a variable from
// a single optional value: "+set g_password {{PASSWORD}}" and
// "+map {{MAP}}" have the same place and the same rules, and there an empty
// or a spaced value has to stay one argument. DMFLAGS is such a value too, so
// the word must stand alone between the underscores.
var argumentName = regexp.MustCompile(`(?i)(?:^|[_-])(?:args?|arguments?|flags?|opts?|options?|params?|parameters?|switches)(?:[_-]|$)`)

// argumentWords returns the variables that line passes on as optional
// arguments, by source name, each once and in the order of the line (D67). In
// an argv, an empty value would be an empty argument and several arguments
// would stay one word; a shell drops the first and splits the second. Such a
// variable stands alone as an unquoted word, is called arguments, and its own
// rules allow free text and no value. A line over the limit of a shell line
// has none, so that no egg fails only because of its mode. The error is the
// deadline of the import.
func (v *Variables) argumentWords(line string) ([]string, error) {
	if len(line) > egg.MaxTemplateBytes {
		return nil, nil
	}
	words, _ := tokenize(line) // a line with an error has no words; it needs a shell anyway
	var names []string
	for _, w := range words {
		if err := v.tick(); err != nil {
			return nil, err
		}
		key, isOpen := strings.CutPrefix(w.text, "{{")
		key, isClosed := strings.CutSuffix(key, "}}")
		if w.quoted || !isOpen || !isClosed {
			continue
		}
		name, ok := variableOf(strings.TrimSpace(key), v.declared)
		if ok && argumentName.MatchString(name) && !slices.Contains(names, name) && v.freeText(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// sourceVariables are the variables of the source. Of two with one name the
// first counts.
func (t *translator) sourceVariables() *Variables {
	nodes := map[string]*Node{}
	list, _ := items(t.root.Get("variables"))
	for _, e := range list {
		if env, ok := e.Get("env_variable").Str(); ok && nodes[env] == nil {
			nodes[env] = e
		}
	}
	return &Variables{
		declared: func(name string) bool { return nodes[name] != nil },
		rules: func(name string) ([]string, bool) {
			list, _, err := rulesOf(nodes[name].Get("rules"))
			return list, err == nil // with an error the variable fails the import on its own
		},
		tick: t.b.tick,
		free: map[string]bool{},
	}
}

// freeText reports whether source rules allow an empty value and any text:
// neither required nor a list, a number or a boolean. It compiles no pattern.
func freeText(list []string) bool {
	for _, raw := range list {
		name, args, _ := strings.Cut(strings.TrimSpace(raw), ":")
		switch name {
		case "required", "in", "boolean", "integer", "numeric":
			return false
		case "regex": // the export writes a number with bounds as a pattern
			if body, flags, err := splitDelimited(args); err == nil && body == patternNumeric && strings.Trim(flags, "u") == "" {
				return false
			}
		}
	}
	return true
}

// classify decides the startup mode of the egg (D67): one command that needs
// a shell puts all of them in shell mode, because the mode belongs to the egg
// (D63). It runs before the variables, whose names depend on the mode (D66).
func (t *translator) classify() error {
	t.vars = t.sourceVariables()
	entries, _ := t.startupEntries()
	if t.inheritsStartup(entries) {
		t.shell = t.parent.Shell()
		return nil
	}
	for _, e := range entries[:min(len(entries), format.MaxStartupCommands)] {
		if need, err := t.vars.needsShell(e.text); err != nil || need {
			t.shell = need
			return err
		}
	}
	return nil
}

// reservedName reports whether a variable must be renamed: a name Halvo sets
// itself, or one that changes how the shell of a shell-mode egg behaves (D66).
func (t *translator) reservedName(env string) bool {
	return format.Reserved(env) || t.shell && format.ShellReserved(env)
}

// shellLine translates one startup command of a shell-mode egg: the source
// line byte for byte, with only its placeholders rewritten (D67).
func (t *translator) shellLine(def *format.Definition, e startupEntry, tgt string) ([]string, error) {
	if strings.Trim(e.text, " \t") == "" {
		t.errorf(CodeFieldMissing, e.src, tgt+"/argv", "The startup command is empty.")
		return []string{}, nil
	}
	switch construct, program := needsShell(e.text); {
	case construct != nil:
		t.warnf(CodeStartupShellConstruct, e.src, tgt+"/argv", "The startup command uses a shell construct: %s; the egg is imported in shell mode.", construct.Error())
	case program != format.ProgramOK:
		t.warnf(CodeStartupShellInterpreter, e.src, tgt+"/argv/0", "The startup command breaks the program rule: %s; the egg is imported in shell mode.", string(program))
	default:
		names, err := t.vars.argumentWords(e.text)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			t.warnf(CodeStartupShellConstruct, e.src, tgt+"/argv", "The variable %s holds optional arguments, which only a shell leaves out or splits; the egg is imported in shell mode.", quote(t.rename[name]))
		}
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
	return []string{truncateBytes(line, egg.MaxTemplateBytes)}, nil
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
