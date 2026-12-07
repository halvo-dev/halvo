package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// secretName matches keys and argument names that hold credentials (S-13).
var secretName = regexp.MustCompile(`(?i)password|passwd|token|secret|private_?key|cookie`)

// secretType is the only type allowed under such a name.
const secretType = module + "/internal/shared/secret.Secret"

// listedPackage is the part of `go list -json` output the check needs.
type listedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	CgoFiles   []string
	Export     string
	DepOnly    bool
	Error      *struct{ Err string }
}

// checkSecrets type-checks the packages matched by patterns (run in dir) and
// reports every log/slog, log or fmt call that passes a value under a
// credential-like key or argument name without it being a secret.Secret.
// Test files are not checked.
func checkSecrets(dir string, patterns []string) ([]string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	pkgs, err := goList(dir, patterns)
	if err != nil {
		return nil, err
	}
	exports := map[string]string{}
	for _, p := range pkgs {
		if p.Export != "" {
			exports[p.ImportPath] = p.Export
		}
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		f, ok := exports[path]
		if !ok {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(f) //nolint:gosec // path comes from go list -export
	})
	var problems []string
	wrappers := map[string]logFunc{} // log wrappers found so far, by types.Func.FullName
	for _, p := range pkgs {
		if p.DepOnly {
			continue
		}
		if p.Error != nil {
			return nil, fmt.Errorf("%s: %s", p.ImportPath, p.Error.Err)
		}
		if len(p.CgoFiles) > 0 {
			return nil, fmt.Errorf("%s: cgo packages are not supported by the secrets check", p.ImportPath)
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			files = append(files, f)
		}
		info := &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
		conf := types.Config{Importer: imp}
		if _, err := conf.Check(p.ImportPath, fset, files, info); err != nil {
			return nil, fmt.Errorf("type-check %s: %w", p.ImportPath, err)
		}
		c := &secretsChecker{fset: fset, info: info, dir: dir, wrappers: wrappers, reported: map[string]bool{}}
		c.findWrappers(files)
		for _, f := range files {
			c.checkFile(f)
		}
		problems = append(problems, c.problems...)
	}
	sort.Strings(problems)
	return problems, nil
}

func goList(dir string, patterns []string) ([]listedPackage, error) {
	args := append([]string{"list", "-e", "-export", "-deps", "-json=ImportPath,Dir,GoFiles,CgoFiles,Export,DepOnly,Error"}, patterns...)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...) //nolint:gosec // fixed go list flags plus package patterns from the repocheck command line
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var pkgs []listedPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, p)
	}
	return pkgs, nil
}

// logKind says how a log function reads its arguments.
type logKind int

const (
	positional logKind = iota + 1 // fmt and log: every argument is printed
	keyValue                      // slog: key-value pairs and Attrs from kvFrom on
	attrCtor                      // slog.String(key, v) and friends
	valueCtor                     // slog.StringValue(v) and friends
)

type logFunc struct {
	kind   logKind
	kvFrom int
}

type secretsChecker struct {
	fset     *token.FileSet
	info     *types.Info
	dir      string
	wrappers map[string]logFunc
	problems []string
	reported map[string]bool // one problem per source line
}

func (c *secretsChecker) report(n ast.Node, format string, args ...any) {
	pos := c.fset.Position(n.Pos())
	if rel, err := filepath.Rel(c.dir, pos.Filename); err == nil {
		pos.Filename = filepath.ToSlash(rel)
	}
	line := fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
	if c.reported[line] {
		return
	}
	c.reported[line] = true
	c.problems = append(c.problems, fmt.Sprintf("%s: %s (S-13: use secret.Secret)", pos, fmt.Sprintf(format, args...)))
}

var (
	slogKV = map[string]int{
		"Debug": 1, "Info": 1, "Warn": 1, "Error": 1,
		"DebugContext": 2, "InfoContext": 2, "WarnContext": 2, "ErrorContext": 2,
		"Log": 3, "LogAttrs": 3, "With": 0, "Group": 1, "GroupAttrs": 1,
	}
	slogAttrCtors  = map[string]bool{"String": true, "Int": true, "Int64": true, "Uint64": true, "Float64": true, "Bool": true, "Time": true, "Duration": true, "Any": true}
	slogValueCtors = map[string]bool{"StringValue": true, "IntValue": true, "Int64Value": true, "Uint64Value": true, "Float64Value": true, "BoolValue": true, "TimeValue": true, "DurationValue": true, "AnyValue": true, "GroupValue": true}
)

// classify returns how fn logs or formats its arguments.
func (c *secretsChecker) classify(fn *types.Func) (logFunc, bool) {
	if fn == nil || fn.Pkg() == nil {
		return logFunc{}, false
	}
	if lf, ok := c.wrappers[fn.FullName()]; ok {
		return lf, true
	}
	name, recv := fn.Name(), fn.Signature().Recv()
	switch fn.Pkg().Path() {
	case "fmt":
		if recv == nil && (name == "Errorf" || hasAnyPrefix(name, "Print", "Sprint", "Fprint", "Append")) {
			return logFunc{kind: positional}, true
		}
	case "log":
		if hasAnyPrefix(name, "Print", "Fatal", "Panic") || name == "Output" {
			return logFunc{kind: positional}, true
		}
	case "log/slog":
		if n, ok := slogKV[name]; ok && (recv == nil || name != "Group" && name != "GroupAttrs") {
			return logFunc{kind: keyValue, kvFrom: n}, true
		}
		if recv == nil && slogAttrCtors[name] {
			return logFunc{kind: attrCtor}, true
		}
		if recv == nil && slogValueCtors[name] {
			return logFunc{kind: valueCtor}, true
		}
	}
	return logFunc{}, false
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func (c *secretsChecker) callee(call *ast.CallExpr) *types.Func {
	f, _ := c.funcOf(ast.Unparen(call.Fun))
	return f
}

// funcOf resolves an identifier or selector to the function it names.
func (c *secretsChecker) funcOf(e ast.Expr) (*types.Func, *ast.Ident) {
	switch e := e.(type) {
	case *ast.Ident:
		f, _ := c.info.Uses[e].(*types.Func)
		return f, e
	case *ast.SelectorExpr:
		if sel, ok := c.info.Selections[e]; ok {
			f, _ := sel.Obj().(*types.Func)
			return f, e.Sel
		}
		f, _ := c.info.Uses[e.Sel].(*types.Func)
		return f, e.Sel
	case *ast.IndexExpr: // generic instantiation
		return c.funcOf(e.X)
	}
	return nil, nil
}

// findWrappers registers every function that forwards its variadic
// parameter to a log function as a log wrapper, until nothing changes, so
// its call sites are checked like the log call itself.
func (c *secretsChecker) findWrappers(files []*ast.File) {
	for changed := true; changed; {
		changed = false
		for _, f := range files {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				fn, _ := c.info.Defs[fd.Name].(*types.Func)
				if fn == nil || !fn.Signature().Variadic() {
					continue
				}
				if _, done := c.wrappers[fn.FullName()]; done {
					continue
				}
				params := fn.Signature().Params()
				variadic := params.At(params.Len() - 1)
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok || !call.Ellipsis.IsValid() {
						return true
					}
					inner, ok := c.classify(c.callee(call))
					if !ok {
						return true
					}
					last, ok := ast.Unparen(call.Args[len(call.Args)-1]).(*ast.Ident)
					if !ok || c.info.Uses[last] != variadic {
						return true
					}
					lf := logFunc{kind: positional}
					if inner.kind == keyValue && len(call.Args)-1 >= inner.kvFrom {
						lf = logFunc{kind: keyValue, kvFrom: params.Len() - 1}
					}
					c.wrappers[fn.FullName()] = lf
					changed = true
					return false
				})
			}
		}
	}
}

func (c *secretsChecker) checkFile(f *ast.File) {
	// Identifiers in call position; every other use of a log function is a
	// function value whose calls the check cannot see.
	callees := map[*ast.Ident]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if _, id := c.funcOf(ast.Unparen(call.Fun)); id != nil {
				callees[id] = true
			}
		}
		return true
	})
	for _, d := range f.Decls {
		var fd *ast.FuncDecl
		if x, ok := d.(*ast.FuncDecl); ok {
			fd = x
		}
		ast.Inspect(d, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if lf, ok := c.classify(c.callee(n)); ok {
					c.checkCall(n, lf, fd)
				}
			case *ast.Ident:
				if fn, ok := c.info.Uses[n].(*types.Func); ok && !callees[n] {
					if _, isLog := c.classify(fn); isLog {
						c.report(n, "log function %s used as a function value; call it directly", fn.Name())
					}
				}
			case *ast.CompositeLit:
				c.attrLiteral(n)
			}
			return true
		})
	}
}

func (c *secretsChecker) checkCall(call *ast.CallExpr, lf logFunc, encl *ast.FuncDecl) {
	args := call.Args
	if call.Ellipsis.IsValid() && len(args) > 0 {
		last := args[len(args)-1]
		args = args[: len(args)-1 : len(args)-1]
		switch elems, why := c.expandSpread(last, encl); why {
		case "":
			args = append(args, elems...)
		case "wrapper":
			// The enclosing function is a log wrapper: its callers are checked.
		default:
			c.report(last, "cannot check the arguments spread into %s (%s)", c.callee(call).Name(), why)
		}
	}
	for _, arg := range args {
		c.checkValue(arg)
	}
	switch lf.kind {
	case attrCtor:
		if len(args) >= 2 {
			if key, ok := c.constString(args[0]); ok && secretName.MatchString(key) && !c.isSecret(args[1]) {
				c.report(args[1], "slog key %q has a value of type %s", key, c.typeOf(args[1]))
			}
		}
	case keyValue:
		// Key-value pairs as slog reads them: a string (constant or not) is
		// a key and consumes the next argument; anything else stands alone.
		for i := lf.kvFrom; i < len(args); i++ {
			if !c.isString(args[i]) {
				continue
			}
			if i+1 >= len(args) {
				break
			}
			if key, ok := c.constString(args[i]); ok && secretName.MatchString(key) && !c.isSecret(args[i+1]) {
				c.report(args[i+1], "slog key %q has a value of type %s", key, c.typeOf(args[i+1]))
			}
			i++
		}
	}
}

// checkValue reports an argument whose expression mentions a credential-like
// name or reveals a Secret, unless the argument itself is a Secret.
func (c *secretsChecker) checkValue(arg ast.Expr) {
	if c.isSecret(arg) {
		return
	}
	if reveal := c.revealIn(arg); reveal != nil {
		c.report(reveal, "a revealed secret.Secret is logged or formatted")
		return
	}
	if name := c.secretArgName(arg); name != "" {
		c.report(arg, "argument mentioning %s, of type %s, is logged or formatted", name, c.typeOf(arg))
	}
}

// expandSpread returns the elements of a slice spread into a log call, or
// why they cannot be known: "wrapper" when it is the variadic parameter of
// the enclosing log wrapper, another reason otherwise.
func (c *secretsChecker) expandSpread(e ast.Expr, encl *ast.FuncDecl) ([]ast.Expr, string) {
	e = ast.Unparen(e)
	if lit, ok := e.(*ast.CompositeLit); ok {
		return lit.Elts, ""
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil, "not a literal or a local variable"
	}
	v, ok := c.info.Uses[id].(*types.Var)
	if !ok || encl == nil {
		return nil, "not a local variable"
	}
	if fn, ok := c.info.Defs[encl.Name].(*types.Func); ok {
		params := fn.Signature().Params()
		if fn.Signature().Variadic() && params.At(params.Len()-1) == v {
			if _, isWrapper := c.wrappers[fn.FullName()]; isWrapper {
				return nil, "wrapper"
			}
		}
	}
	var init *ast.CompositeLit
	writes := 0
	ast.Inspect(encl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if c.rootVar(lhs) != v {
					continue
				}
				writes++
				if len(n.Lhs) == len(n.Rhs) {
					init, _ = ast.Unparen(n.Rhs[i]).(*ast.CompositeLit)
				}
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				if c.info.Defs[name] == v {
					writes++
					if i < len(n.Values) {
						init, _ = ast.Unparen(n.Values[i]).(*ast.CompositeLit)
					}
				}
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND && c.rootVar(n.X) == v {
				writes += 2 // address taken: unknown writes
			}
		}
		return true
	})
	if writes != 1 || init == nil {
		return nil, "the slice is not a single local composite literal"
	}
	// Fail closed on every other use: copy, append into its backing array,
	// index writes, aliases, closures and calls can all change what is
	// logged without assigning the variable (security re-review, S3).
	if !c.onlyLogSpreads(v, encl.Body) {
		return nil, "the slice is used other than as a log call argument"
	}
	return init.Elts, ""
}

// onlyLogSpreads reports whether every use of v in body is a v... argument
// of a log function call.
func (c *secretsChecker) onlyLogSpreads(v *types.Var, body *ast.BlockStmt) bool {
	allowed := map[*ast.Ident]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !call.Ellipsis.IsValid() || len(call.Args) == 0 {
			return true
		}
		if _, isLog := c.classify(c.callee(call)); !isLog {
			return true
		}
		if id, ok := ast.Unparen(call.Args[len(call.Args)-1]).(*ast.Ident); ok && c.info.Uses[id] == v {
			allowed[id] = true
		}
		return true
	})
	only := true
	ast.Inspect(body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && c.info.Uses[id] == v && !allowed[id] {
			only = false
		}
		return only
	})
	return only
}

// rootVar returns the variable at the root of x, x[i], x.f or *x.
func (c *secretsChecker) rootVar(e ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			if v, ok := c.info.Defs[x].(*types.Var); ok {
				return v
			}
			v, _ := c.info.Uses[x].(*types.Var)
			return v
		case *ast.IndexExpr:
			e = x.X
		case *ast.SelectorExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		default:
			return nil
		}
	}
}

// attrLiteral checks slog.Attr{Key: "token", Value: ...} and the positional
// form slog.Attr{"token", ...}.
func (c *secretsChecker) attrLiteral(lit *ast.CompositeLit) {
	t := c.info.Types[lit].Type
	if t == nil || types.TypeString(t, nil) != "log/slog.Attr" {
		return
	}
	var key, value ast.Expr
	for i, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok {
				switch id.Name {
				case "Key":
					key = kv.Value
				case "Value":
					value = kv.Value
				}
			}
			continue
		}
		switch i {
		case 0:
			key = e
		case 1:
			value = e
		}
	}
	if key != nil {
		if k, ok := c.constString(key); ok && secretName.MatchString(k) && !c.secretValue(value) {
			c.report(lit, "slog.Attr with key %q", k)
			return
		}
		c.checkValue(key)
	}
}

// secretValue reports whether e is slog.AnyValue(<a Secret>).
func (c *secretsChecker) secretValue(e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	fn := c.callee(call)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "log/slog" && fn.Name() == "AnyValue" && c.isSecret(call.Args[0])
}

func (c *secretsChecker) constString(e ast.Expr) (string, bool) {
	tv, ok := c.info.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

func (c *secretsChecker) isString(e ast.Expr) bool {
	t := c.info.Types[e].Type
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

func (c *secretsChecker) typeOf(e ast.Expr) string {
	if t := c.info.Types[e].Type; t != nil {
		return types.TypeString(t, nil)
	}
	return "unknown"
}

func (c *secretsChecker) isSecretType(t types.Type) bool {
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	return types.TypeString(t, nil) == secretType
}

func (c *secretsChecker) isSecret(e ast.Expr) bool {
	return c.isSecretType(c.info.Types[e].Type)
}

// skip reports nodes that are checked on their own: nested log calls and
// slog.Attr literals.
func (c *secretsChecker) skip(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CallExpr:
		_, ok := c.classify(c.callee(n))
		return ok
	case *ast.CompositeLit:
		t := c.info.Types[n].Type
		return t != nil && types.TypeString(t, nil) == "log/slog.Attr"
	}
	return false
}

// revealIn returns a call to Secret.Reveal or RevealBytes inside e.
func (c *secretsChecker) revealIn(e ast.Expr) ast.Node {
	var found ast.Node
	ast.Inspect(e, func(n ast.Node) bool {
		if found != nil || n != e && c.skip(n) {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if fn := c.callee(call); fn != nil {
				if recv := fn.Signature().Recv(); recv != nil && c.isSecretType(recv.Type()) && strings.HasPrefix(fn.Name(), "Reveal") {
					found = call
					return false
				}
			}
		}
		return true
	})
	return found
}

// secretArgName returns the first variable, field or function name in e
// that matches secretName, or "". Package names, types and constants are not
// values at run time; a variable of type Secret is redacted when printed.
func (c *secretsChecker) secretArgName(e ast.Expr) string {
	var name string
	ast.Inspect(e, func(n ast.Node) bool {
		if name != "" || n != e && c.skip(n) {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok || !secretName.MatchString(id.Name) {
			return true
		}
		switch obj := c.info.Uses[id].(type) {
		case *types.Var:
			if !c.isSecretType(obj.Type()) {
				name = id.Name
			}
		case *types.Func:
			name = id.Name
		}
		return true
	})
	return name
}
