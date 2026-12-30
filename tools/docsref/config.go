package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	gensettings "github.com/halvo/halvo/gen/settings"
)

// keyPattern is a Halvo configuration variable name.
var keyPattern = regexp.MustCompile(`^HALVOD?_[A-Z0-9]+(?:_[A-Z0-9]+)*$`)

// keyUse is one place a HALVO_*/HALVOD_* name occurs in non-test code.
type keyUse struct {
	Key   string
	Name  string // the constant or variable holding it, "" for none
	Doc   string // the declaration's own comment
	Group string // the comment of its const or var group
	Pos   string // the file (no line, so unrelated edits do not move the page)
	Kind  string // const, var, getenv, literal
	Build string
	File  *goFile
}

// Categories of the reference.
const (
	catPanel    = "panel"
	catSettings = "settings"
	catHelper   = "helper"
	catDaemon   = "daemon"
	catTest     = "test"
	catOther    = "other"
)

// category sorts a use into a section of the reference.
func (u keyUse) category() string {
	dir := u.File.pkg.dir
	switch {
	case dir == "gen/settings":
		return catSettings
	case strings.Contains(u.Build, "halvo_e2e") || strings.HasSuffix(u.File.pkg.name, "test"):
		return catTest
	case u.Kind == "literal":
		return catOther
	case strings.HasPrefix(u.Key, "HALVO_TEST_") || strings.Contains(u.Key, "_TEST_"):
		return catTest
	case strings.HasPrefix(dir, "internal/panel/platform/updates/helper"):
		return catHelper
	case strings.HasPrefix(dir, "internal/daemon/") || dir == "cmd/halvod":
		return catDaemon
	case strings.HasPrefix(dir, "internal/") || strings.HasPrefix(dir, "cmd/"):
		return catPanel
	}
	return catOther
}

// keyUses finds every HALVO_*/HALVOD_* name in the loaded non-test code:
// constant and variable values (literal or a constant expression), the
// arguments of os.Getenv and os.LookupEnv, and any other string literal.
func (s *source) keyUses() []keyUse {
	var out []keyUse
	for _, ip := range s.dirs {
		for _, f := range s.packages[ip].files {
			handled := map[ast.Node]bool{}
			add := func(n ast.Node, u keyUse) {
				u.Pos, u.Build, u.File = f.rel, f.build, f
				out = append(out, u)
			}
			ast.Inspect(f.ast, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.GenDecl:
					if n.Tok != token.CONST && n.Tok != token.VAR {
						return true
					}
					for _, spec := range n.Specs {
						vs := spec.(*ast.ValueSpec)
						for i, name := range vs.Names {
							if i >= len(vs.Values) {
								continue
							}
							v, ok := s.stringValue(f, vs.Values[i])
							if !ok || !keyPattern.MatchString(v) {
								continue
							}
							if lit, ok := vs.Values[i].(*ast.BasicLit); ok {
								handled[lit] = true
							}
							u := keyUse{Key: v, Name: name.Name, Doc: docText(vs.Doc, vs.Comment), Group: docText(n.Doc), Kind: strings.ToLower(n.Tok.String())}
							if u.Doc == "" && len(n.Specs) == 1 {
								u.Doc, u.Group = u.Group, ""
							}
							add(vs, u)
						}
					}
				case *ast.CallExpr:
					sel, ok := n.Fun.(*ast.SelectorExpr)
					if !ok || len(n.Args) != 1 || (sel.Sel.Name != "Getenv" && sel.Sel.Name != "LookupEnv") {
						return true
					}
					x, ok := sel.X.(*ast.Ident)
					if !ok {
						return true
					}
					if ip, ok := s.importName(f, x.Name); !ok || ip != "os" {
						return true
					}
					lit, ok := n.Args[0].(*ast.BasicLit)
					if !ok {
						return true
					}
					v, err := strconv.Unquote(lit.Value)
					if err != nil || !keyPattern.MatchString(v) {
						return true
					}
					handled[lit] = true
					add(n, keyUse{Key: v, Doc: "read with os." + sel.Sel.Name, Kind: "getenv"})
				}
				return true
			})
			ast.Inspect(f.ast, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING || handled[lit] {
					return true
				}
				if v, err := strconv.Unquote(lit.Value); err == nil && keyPattern.MatchString(v) {
					add(lit, keyUse{Key: v, Kind: "literal"})
				}
				return true
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].Pos < out[j].Pos
	})
	return out
}

// panelFlagsByKey maps a variable to the halvo flags whose usage text
// names it ("(env HALVO_LISTEN, …)").
func (s *source) panelFlagsByKey() map[string][]flagDef {
	out := map[string][]flagDef{}
	envRef := regexp.MustCompile(`\benv (HALVO_[A-Z0-9_]+)`)
	for _, ip := range s.dirs {
		p := s.packages[ip]
		if !strings.HasPrefix(p.dir, "internal/panel/") && p.dir != "cmd/halvo" {
			continue
		}
		for _, f := range p.files {
			ast.Inspect(f.ast, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if d, ok := s.flagCall(f, call); ok {
					for _, m := range envRef.FindAllStringSubmatch(d.Usage, -1) {
						if !slices.ContainsFunc(out[m[1]], func(x flagDef) bool { return x.Name == d.Name }) {
							out[m[1]] = append(out[m[1]], d)
						}
					}
				}
				return true
			})
		}
	}
	for k := range out {
		slices.SortFunc(out[k], func(a, b flagDef) int { return strings.Compare(a.Name, b.Name) })
	}
	return out
}

func flagNames(defs []flagDef) []string {
	out := make([]string, len(defs))
	for i, d := range defs {
		out[i] = "--" + d.Name
	}
	return out
}

// ownDoc is the first declaration comment of a key's uses.
func ownDoc(us []keyUse) string {
	for _, u := range us {
		if u.Doc != "" {
			return u.Doc
		}
	}
	return ""
}

// configReference renders docs/operator/reference/config.md.
func configReference(s *source) (string, error) {
	uses := s.keyUses()
	byCat := map[string]map[string][]keyUse{}
	for _, u := range uses {
		c := u.category()
		if byCat[c] == nil {
			byCat[c] = map[string][]keyUse{}
		}
		byCat[c][u.Key] = append(byCat[c][u.Key], u)
	}
	var b strings.Builder
	b.WriteString(generatedHeader("Configuration key reference",
		"Every `HALVO_*` and `HALVOD_*` name in the non-test code of `cmd/`, `internal/` and `gen/`, found by `go/ast` (constants, `os.Getenv`/`os.LookupEnv` arguments and string literals), and the environment form of every `halvod` flag. How the files are read, their modes and the precedence are explained in [Configuration](../configuration.md)."))

	b.WriteString("## Panel: `/etc/halvo/halvo.env`\n\n")
	b.WriteString("The panel (`halvo serve`) and every `halvo` command that reads configuration read these variables from the process environment and from `/etc/halvo/halvo.env` (or `--env-file`). A flag named in the table wins over its variable. Secret values never go into the file: use the credential files or the `_FILE` form.\n\n")
	flags := s.panelFlagsByKey()
	b.WriteString("| Variable | Flag | Declared as | Description |\n|---|---|---|---|\n")
	for _, key := range sortedKeys(byCat[catPanel]) {
		us := byCat[catPanel][key]
		doc := ownDoc(us)
		if doc == "" && len(flags[key]) > 0 {
			doc = "flag: " + flags[key][0].Usage
		}
		if doc == "" {
			doc = firstDoc(us)
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", key, codes(flagNames(flags[key])), declared(us), cell(doc))
	}

	settings, err := settingsTable(s, byCat[catSettings])
	if err != nil {
		return "", err
	}
	b.WriteString(settings)

	b.WriteString("\n## Root update helper: `/etc/halvo/update.env`\n\n")
	b.WriteString("Only the root update helper (`halvo update apply|rollback|resolve`, `halvo-update.service`) reads `/etc/halvo/update.env` (`0600 root`); every other key there is refused. It never reads `halvo.env`.\n\n")
	b.WriteString("| Variable | Declared as | Description |\n|---|---|---|\n")
	for _, key := range sortedKeys(byCat[catHelper]) {
		us := byCat[catHelper][key]
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", key, declared(us), cell(firstDoc(us)))
	}

	daemon, err := daemonTable(s, byCat[catDaemon])
	if err != nil {
		return "", err
	}
	b.WriteString(daemon)

	b.WriteString("\n## Test builds and test helpers\n\n")
	b.WriteString("Read only by test builds (build tag `halvo_e2e`) or test helper packages. Production builds ignore or refuse them; never set them on a production host.\n\n")
	b.WriteString("| Variable | Declared as | Build | Description |\n|---|---|---|---|\n")
	for _, key := range sortedKeys(byCat[catTest]) {
		us := byCat[catTest][key]
		build := us[0].Build
		if build == "" {
			build = "test helper package"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", key, declared(us), code(build), cell(firstDoc(us)))
	}

	b.WriteString("\n## Other occurrences\n\n")
	b.WriteString("Names that appear in the code but are not read as Halvo configuration (for example an egg variable of the built-in test server).\n\n")
	b.WriteString("| Name | Where |\n|---|---|\n")
	for _, key := range sortedKeys(byCat[catOther]) {
		fmt.Fprintf(&b, "| `%s` | %s |\n", key, declared(byCat[catOther][key]))
	}
	return b.String(), nil
}

// withoutEffect are the settings that can be set but that nothing reads yet,
// with the note about them. The task that reads one of them removes it here
// (the compatibility API: TASK-0527, its WebSocket: TASK-0530).
var withoutEffect = map[gensettings.Key]string{
	gensettings.CompatCorsOrigins:      noCompatAPI,
	gensettings.CompatEnabled:          noCompatAPI,
	gensettings.CompatWebsocketEnabled: noCompatAPI,
}

const noCompatAPI = "has no effect yet: the compatibility API is not available"

// settingsTable lists the environment locks of the instance settings.
func settingsTable(s *source, literals map[string][]keyUse) (string, error) {
	cases, err := s.describeCases("gen/settings")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("\n## Instance settings set from the environment\n\n")
	b.WriteString("Every instance setting (`contracts/settings.yaml`) can be set in `halvo.env` or the process environment. A value there **locks** the setting: the admin area shows it read-only. A secret setting is never written into the file: set its `_FILE` form to a file (mode `0600`) or to `credential:<name>`. The format `cidr_list` is a comma-separated list of networks such as `10.0.0.0/8`, and `https_url` is an absolute `https` URL without a user name, a password or a fragment.\n\n")
	b.WriteString("| Variable | Setting | Type | Default | Notes |\n|---|---|---|---|---|\n")
	seen := map[string]bool{}
	for _, c := range cases {
		env := s.fieldString(c, "Env")
		if env == "" {
			continue
		}
		seen[env] = true
		var notes []string
		vals := s.fieldStrings(c, "Values")
		if gensettings.Key(c.Value) == gensettings.IntegrationsTelemetryEnabled {
			notes = append(notes, "only `false` has an effect: it forces telemetry off, `true` is ignored")
		}
		if len(vals) > 0 {
			notes = append(notes, "one of "+strings.Join(quoteAll(vals), ", "))
		}
		if mn, mx := s.fieldString(c, "Min"), s.fieldString(c, "Max"); mx != "" && mx != "0" {
			notes = append(notes, "range "+mn+"–"+mx)
		}
		if n := s.fieldString(c, "MaxLen"); n != "" && n != "0" {
			notes = append(notes, "at most "+n+" characters")
		}
		if f := s.fieldString(c, "Format"); f != "" {
			note := "format `" + f + "`"
			if items := s.fieldString(c, "MaxItems"); items != "" && items != "0" {
				note += " (at most " + items + " items)"
			}
			notes = append(notes, note)
		}
		if s.fieldBool(c, "Secret") {
			notes = append(notes, "secret: set `"+env+"_FILE` instead")
		}
		if s.fieldBool(c, "RootOnly") {
			notes = append(notes, "root-only in the UI")
		}
		if note, ok := withoutEffect[gensettings.Key(c.Value)]; ok {
			notes = append(notes, note)
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s | %s |\n", env, c.Value, s.fieldString(c, "Type"), code(s.fieldString(c, "Default")), cell(strings.Join(notes, "; ")))
	}
	for key := range literals {
		if !seen[key] {
			return "", fmt.Errorf("gen/settings: %s is not the Env of a Describe case", key)
		}
	}
	return b.String(), nil
}

// daemonTable lists the HALVOD_* forms of the halvod flags (SPEC-0014
// D52): EnvKey of every flag of the commands in knownKeys, except noEnv.
func daemonTable(s *source, literals map[string][]keyUse) (string, error) {
	d, err := loadDaemonFlags(s)
	if err != nil {
		return "", err
	}
	commands, err := s.stringSet(d.pkg, "knownKeys")
	if err != nil {
		return "", err
	}
	noEnv, err := s.stringSet(d.pkg, "noEnv")
	if err != nil {
		return "", err
	}
	type row struct {
		def      flagDef
		commands []string
	}
	rows := map[string]*row{}
	for _, c := range commands {
		flags, err := d.flags(c, "")
		if err != nil {
			return "", err
		}
		for _, fl := range flags {
			if slices.Contains(noEnv, fl.Name) {
				continue
			}
			key := daemonEnvKey(fl.Name)
			if rows[key] == nil {
				rows[key] = &row{def: fl}
			}
			rows[key].commands = append(rows[key].commands, c)
		}
	}
	var b strings.Builder
	b.WriteString("\n## Daemon: `/etc/halvo/halvod.env`\n\n")
	fmt.Fprintf(&b, "Every flag of `halvod %s` has an environment form: `HALVOD_` and the flag name in upper snake case (`--disk-reserve` → `HALVOD_DISK_RESERVE`). The flag wins over the process environment, which wins over `/etc/halvo/halvod.env` (or `--env-file`). A repeatable flag takes a comma-separated list. Flags without an environment form: %s. Unknown `HALVOD_*` keys and keys that would hold a secret value fail the start.\n\n",
		strings.Join(commands, "|"), codes(prefixAll("--", noEnv)))
	b.WriteString("| Variable | Flag | Default | Commands | Description |\n|---|---|---|---|---|\n")
	for _, key := range sortedKeys(rows) {
		r := rows[key]
		fmt.Fprintf(&b, "| `%s` | `--%s` | %s | %s | %s |\n", key, r.def.Name, code(r.def.Default), strings.Join(r.commands, ", "), cell(r.def.Usage))
	}
	if len(literals) > 0 {
		b.WriteString("\nOther names the daemon code declares:\n\n| Variable | Declared as | Description |\n|---|---|---|\n")
		for _, key := range sortedKeys(literals) {
			us := literals[key]
			fmt.Fprintf(&b, "| `%s` | %s | %s |\n", key, declared(us), cell(firstDoc(us)))
		}
	}
	return b.String(), nil
}

// daemonEnvKey is config.EnvKey: HALVOD_ and the flag name in upper snake
// case.
func daemonEnvKey(flag string) string {
	return "HALVOD_" + strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func declared(us []keyUse) string {
	var parts []string
	for _, u := range us {
		where := "`" + u.Pos + "`"
		if u.Name != "" {
			where = "`" + u.Name + "` (" + where + ")"
		}
		if !slices.Contains(parts, where) {
			parts = append(parts, where)
		}
	}
	return strings.Join(parts, "<br>")
}

// firstDoc is the first declaration comment, else the first group
// comment, of a key's uses.
func firstDoc(us []keyUse) string {
	if d := ownDoc(us); d != "" {
		return d
	}
	for _, u := range us {
		if u.Group != "" {
			return u.Group
		}
	}
	return "–"
}

func codes(items []string) string {
	if len(items) == 0 {
		return "–"
	}
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = "`" + s + "`"
	}
	return strings.Join(out, ", ")
}

func prefixAll(p string, items []string) []string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = p + s
	}
	slices.Sort(out)
	return out
}

func quoteAll(items []string) []string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = "`" + s + "`"
	}
	return out
}
