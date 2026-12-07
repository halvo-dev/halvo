package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// flagDef is one flag definition found in the source.
type flagDef struct {
	Name    string
	Kind    string // the flag method without Var: String, Bool, Duration, …
	Default string // as the flag package prints it; "" for none
	Usage   string
	Pos     string // file:line
}

// flagMethods maps the flag.FlagSet (and package flag) methods to the
// argument positions of name, default and usage (-1: none).
var flagMethods = map[string]struct{ args, name, def, usage int }{
	"String": {3, 0, 1, 2}, "Bool": {3, 0, 1, 2}, "Int": {3, 0, 1, 2}, "Int64": {3, 0, 1, 2},
	"Uint": {3, 0, 1, 2}, "Uint64": {3, 0, 1, 2}, "Float64": {3, 0, 1, 2}, "Duration": {3, 0, 1, 2},
	"StringVar": {4, 1, 2, 3}, "BoolVar": {4, 1, 2, 3}, "IntVar": {4, 1, 2, 3}, "Int64Var": {4, 1, 2, 3},
	"UintVar": {4, 1, 2, 3}, "Uint64Var": {4, 1, 2, 3}, "Float64Var": {4, 1, 2, 3}, "DurationVar": {4, 1, 2, 3},
	"TextVar": {4, 1, 2, 3}, "Var": {3, 1, -1, 2}, "Func": {3, 0, -1, 1}, "BoolFunc": {3, 0, -1, 1},
}

var flagName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// flagCall reports the flag a call defines: a flag method with a constant
// flag name and a constant usage string.
func (s *source) flagCall(f *goFile, call *ast.CallExpr) (flagDef, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return flagDef{}, false
	}
	m, ok := flagMethods[sel.Sel.Name]
	if !ok || len(call.Args) != m.args {
		return flagDef{}, false
	}
	name, ok := s.stringValue(f, call.Args[m.name])
	if !ok || !flagName.MatchString(name) {
		return flagDef{}, false
	}
	usage, ok := s.stringValue(f, call.Args[m.usage])
	if !ok {
		return flagDef{}, false
	}
	d := flagDef{Name: name, Kind: strings.TrimSuffix(sel.Sel.Name, "Var"), Usage: usage}
	if d.Kind == "" {
		d.Kind = "Value"
	}
	if m.def >= 0 {
		d.Default = s.display(f, call.Args[m.def])
	}
	p := s.pos(call)
	d.Pos = f.rel + ":" + strconv.Itoa(p.Line)
	return d, true
}

// condEnv are the values a flag walk assumes, by expression source
// ("command", "c.Maintenance").
type condEnv map[string]string

// walkFlags collects the flag definitions of a statement list. An if whose
// condition compares a known expression with a string constant takes only
// the branch that holds; any other if contributes both branches.
func (s *source) walkFlags(f *goFile, list []ast.Stmt, env condEnv, out *[]flagDef) {
	for _, st := range list {
		switch st := st.(type) {
		case *ast.ExprStmt:
			if call, ok := st.X.(*ast.CallExpr); ok {
				if d, ok := s.flagCall(f, call); ok {
					*out = append(*out, d)
				}
			}
		case *ast.BlockStmt:
			s.walkFlags(f, st.List, env, out)
		case *ast.IfStmt:
			switch s.cond(f, st.Cond, env) {
			case condTrue:
				s.walkFlags(f, st.Body.List, env, out)
			case condFalse:
				s.walkElse(f, st.Else, env, out)
			default:
				s.walkFlags(f, st.Body.List, env, out)
				s.walkElse(f, st.Else, env, out)
			}
		}
	}
}

func (s *source) walkElse(f *goFile, e ast.Stmt, env condEnv, out *[]flagDef) {
	if e != nil {
		s.walkFlags(f, []ast.Stmt{e}, env, out)
	}
}

type condResult int

const (
	condUnknown condResult = iota
	condTrue
	condFalse
)

func boolCond(b bool) condResult {
	if b {
		return condTrue
	}
	return condFalse
}

// cond evaluates X == "lit", X != "lit" and their && / || combinations
// for the expressions in env.
func (s *source) cond(f *goFile, e ast.Expr, env condEnv) condResult {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return s.cond(f, e.X, env)
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND, token.LOR:
			x, y := s.cond(f, e.X, env), s.cond(f, e.Y, env)
			if e.Op == token.LAND {
				if x == condFalse || y == condFalse {
					return condFalse
				}
				if x == condTrue && y == condTrue {
					return condTrue
				}
				return condUnknown
			}
			if x == condTrue || y == condTrue {
				return condTrue
			}
			if x == condFalse && y == condFalse {
				return condFalse
			}
			return condUnknown
		case token.EQL, token.NEQ:
			known, lit := e.X, e.Y
			if _, ok := known.(*ast.BasicLit); ok {
				known, lit = lit, known
			}
			have, ok := env[s.text(known)]
			if !ok {
				return condUnknown
			}
			want, ok := s.stringValue(f, lit)
			if !ok {
				return condUnknown
			}
			return boolCond((have == want) == (e.Op == token.EQL))
		}
	}
	return condUnknown
}

// funcDecl finds a top-level function of a package.
func funcDecl(p *goPackage, name string) (*goFile, *ast.FuncDecl, bool) {
	for _, f := range p.files {
		for _, d := range f.ast.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name && fd.Body != nil {
				return f, fd, true
			}
		}
	}
	return nil, nil, false
}

// flagSetNames maps each function of p that creates a flag.NewFlagSet with
// a constant name to that name.
func (s *source) flagSetNames(p *goPackage) map[string]string {
	out := map[string]string{}
	for _, f := range p.files {
		for _, d := range f.ast.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Recv != nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "NewFlagSet" {
					return true
				}
				if name, ok := s.stringValue(f, call.Args[0]); ok {
					out[fd.Name.Name] = name
				}
				return true
			})
		}
	}
	return out
}

// calls reports whether fn's body calls the package function name.
func calls(fn *ast.FuncDecl, name string) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
				found = true
			}
		}
		return !found
	})
	return found
}

// daemonFlags are the flag definitions of halvod (internal/daemon/platform/
// config): the dedicated flag sets ("halvod version", "halvod update
// apply", …) and the shared set of the other commands, evaluated per
// command and subcommand together with the functions that extend it.
type daemonFlags struct {
	src *source
	pkg *goPackage
	// dedicated maps a command ("version", "update apply") to its function.
	dedicated map[string]string
	shared    string   // the function creating the shared "halvod" set
	extenders []string // functions that call shared and define more flags
}

const daemonConfigDir = "internal/daemon/platform/config"

func loadDaemonFlags(s *source) (*daemonFlags, error) {
	p, err := s.pkg(daemonConfigDir)
	if err != nil {
		return nil, err
	}
	d := &daemonFlags{src: s, pkg: p, dedicated: map[string]string{}}
	for fn, name := range s.flagSetNames(p) {
		cmd, ok := strings.CutPrefix(name, "halvod")
		cmd = strings.TrimSpace(cmd)
		switch {
		case !ok:
			continue
		case cmd == "":
			if d.shared != "" {
				return nil, fmt.Errorf("%s: two shared halvod flag sets (%s, %s)", daemonConfigDir, d.shared, fn)
			}
			d.shared = fn
		default:
			d.dedicated[cmd] = fn
		}
	}
	if d.shared == "" {
		return nil, fmt.Errorf("%s: no shared halvod flag set", daemonConfigDir)
	}
	for _, f := range p.files {
		for _, decl := range f.ast.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil && fd.Recv == nil && fd.Name.Name != d.shared && calls(fd, d.shared) {
				d.extenders = append(d.extenders, fd.Name.Name)
			}
		}
	}
	slices.Sort(d.extenders)
	return d, nil
}

// flags returns the flags of `halvod <command> [<sub>]`, sorted by name.
func (d *daemonFlags) flags(command, sub string) ([]flagDef, error) {
	full := strings.TrimSpace(command + " " + sub)
	var out []flagDef
	if fn, ok := d.dedicated[full]; ok {
		f, fd, _ := funcDecl(d.pkg, fn)
		d.src.walkFlags(f, fd.Body.List, condEnv{}, &out)
	} else {
		env := condEnv{"command": command, "c.Command": command, "c.Maintenance": sub}
		for _, fn := range append([]string{d.shared}, d.extenders...) {
			f, fd, ok := funcDecl(d.pkg, fn)
			if !ok {
				return nil, fmt.Errorf("%s: function %s not found", daemonConfigDir, fn)
			}
			d.src.walkFlags(f, fd.Body.List, env, &out)
		}
	}
	slices.SortFunc(out, func(a, b flagDef) int { return strings.Compare(a.Name, b.Name) })
	return slices.CompactFunc(out, func(a, b flagDef) bool { return a.Name == b.Name }), nil
}

// stringSet reads the string keys of a package-level map or slice
// composite literal (var name = map[string]bool{"a": true} or the []string
// literal inside name's initializer).
func (s *source) stringSet(p *goPackage, name string) ([]string, error) {
	for _, f := range p.files {
		for _, decl := range f.ast.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if n.Name != name || i >= len(vs.Values) {
						continue
					}
					var out []string
					ast.Inspect(vs.Values[i], func(node ast.Node) bool {
						cl, ok := node.(*ast.CompositeLit)
						if !ok {
							return true
						}
						for _, elt := range cl.Elts {
							e := elt
							if kv, ok := elt.(*ast.KeyValueExpr); ok {
								e = kv.Key
							}
							if v, ok := s.stringValue(f, e); ok {
								out = append(out, v)
							}
						}
						return false
					})
					if len(out) == 0 {
						return nil, fmt.Errorf("%s: %s holds no string literal", p.dir, name)
					}
					return out, nil
				}
			}
		}
	}
	return nil, errors.New(p.dir + ": variable " + name + " not found")
}
