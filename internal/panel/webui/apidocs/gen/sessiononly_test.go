package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
)

const module = "github.com/halvo/halvo/"

// refusals are the functions of the panel that answer a key with
// api_key_not_allowed or root_session_required: true when they refuse every
// key, so that whoever calls them does too; false when something else
// decides, which the comment names.
var refusals = map[string]bool{
	"internal/panel/auth/http.refuseKey":          true,
	"internal/panel/auth.requireRootSudo":         true,
	"internal/panel/notifications/http.caller":    true,
	"internal/panel/platform/updates.sudoSession": true,
	"internal/panel/auth.Admit":                   false, // sessions only
	"internal/panel/auth.AdmitKey":                false, // the access class
	"internal/panel/auth.admitKey":                false, // sessionOnlyOperations
	"internal/panel/auth.actorForm":               false, // the adminRule
	"internal/panel/auth.begin":                   false, // the adminRule
	"internal/panel/auth/http.serveKey":           false, // the access class
	"internal/panel/httpapi.refuseSetupKeys":      false, // the access class
	"internal/panel/compat/core.authenticate":     false, // the access class
	"internal/panel/admin.precheckUpdate":         false, // the field email_verified
	"internal/panel/activity/http.checkRootOnly":  false, // the settings of the request
	"internal/panel/infra/http.checkRootOnly":     false, // the settings of the request
}

// panelFunc is a function of the panel and what it calls whatever its input
// is: calls inside a branch do not count.
type panelFunc struct {
	dir, name string
	handler   bool
	calls     []string // "name" of this package, "import path.name" else
	refuses   bool
}

// The list of the operations that refuse every key follows the code: every
// handler that reaches one of the refusals above on its straight path.
//
// Task: TASK-0591 AC-02
func TestSessionOnlyFollowsTheCode(t *testing.T) {
	t.Parallel()
	funcs, listed, named := panelFuncs(t)
	for name := range named {
		if _, known := refusals[name]; !known {
			t.Errorf("%s refuses keys: add it to refusals, and say whether it refuses all of them", name)
		}
	}
	for name := range refusals {
		if !named[name] {
			t.Errorf("refusals: %s does not refuse keys any more", name)
		}
	}
	refusing := map[string]bool{}
	for _, f := range funcs {
		if key := f.dir + "." + f.name; f.refuses || refusals[key] {
			refusing[key] = true
		}
	}
	for before := -1; before != len(refusing); {
		before = len(refusing)
		for _, f := range funcs {
			if slices.ContainsFunc(f.calls, func(call string) bool { return refusing[call] }) {
				refusing[f.dir+"."+f.name] = true
			}
		}
	}
	got := listed
	for _, f := range funcs {
		id := strings.ToLower(f.name[:1]) + f.name[1:]
		if f.handler && refusing[f.dir+"."+f.name] && forKeys(id) {
			got = append(got, id)
		}
	}
	slices.Sort(got)
	if got = slices.Compact(got); !slices.Equal(got, sessionOnly) {
		t.Errorf("operations that refuse keys: %v, listed %v", got, sessionOnly)
	}
}

// forKeys reports whether the access class of an operation admits a key.
func forKeys(id string) bool {
	class, ok := permissions.OperationClass(id)
	if !ok || class == permissions.ClassPublic {
		return false
	}
	account, _ := permissions.ClassAccess(class, permissions.CredentialAccountKey)
	application, _ := permissions.ClassAccess(class, permissions.CredentialApplicationKey)
	return account == permissions.AccessAllow || application == permissions.AccessAllow
}

// panelFuncs reads the functions of the panel, the keys of
// sessionOnlyOperations, and the functions that name one of the errors.
func panelFuncs(t *testing.T) (funcs []panelFunc, listed []string, named map[string]bool) {
	t.Helper()
	named = map[string]bool{}
	source := os.DirFS(repository)
	err := fs.WalkDir(source, "internal/panel", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return err
		}
		text, err := fs.ReadFile(source, file)
		if err != nil {
			return err
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, text, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := path.Dir(file)
		var imports []string
		for _, spec := range parsed.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if local, ok := strings.CutPrefix(name, module); ok {
				imports = append(imports, local)
			}
		}
		listed = append(listed, sessionOnlyKeys(parsed)...)
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			f := panelFunc{dir: dir, name: fn.Name.Name, handler: isHandler(fn)}
			straight(fn.Body.List, func(n ast.Node) {
				switch n := n.(type) {
				case *ast.CallExpr:
					f.calls = append(f.calls, callees(n, dir, imports)...)
				case *ast.CompositeLit:
					f.refuses = f.refuses || humanRule(n)
				}
			})
			funcs = append(funcs, f)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && slices.Contains([]string{"ErrKeyNotAllowed", "ApiKeyNotAllowed", "ErrRootSessionRequired", "RootSessionRequired"}, id.Name) {
					named[dir+"."+f.name] = true
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return funcs, listed, named
}

func isHandler(fn *ast.FuncDecl) bool {
	if fn.Recv == nil || !fn.Name.IsExported() || len(fn.Type.Params.List) < 2 {
		return false
	}
	writer, _ := fn.Type.Params.List[0].Type.(*ast.SelectorExpr)
	return writer != nil && writer.Sel.Name == "ResponseWriter"
}

// callees are the functions a call may mean. The types are not resolved, so
// a method is one of its name in this package or in an imported one.
func callees(call *ast.CallExpr, dir string, imports []string) []string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return []string{dir + "." + fun.Name}
	case *ast.SelectorExpr:
		names := []string{dir + "." + fun.Sel.Name}
		if fun.Sel.IsExported() {
			for _, imported := range imports {
				names = append(names, imported+"."+fun.Sel.Name)
			}
		}
		return names
	}
	return nil
}

// humanRule reports an adminRule that admits no key (auth.actorForm).
func humanRule(lit *ast.CompositeLit) bool {
	if name, _ := lit.Type.(*ast.Ident); name == nil || name.Name != "adminRule" {
		return false
	}
	return slices.ContainsFunc(lit.Elts, func(element ast.Expr) bool {
		field, _ := element.(*ast.KeyValueExpr)
		if field == nil {
			return false
		}
		key, _ := field.Key.(*ast.Ident)
		value, _ := field.Value.(*ast.Ident)
		return key != nil && value != nil && value.Name == "true" && (key.Name == "humanOnly" || key.Name == "root")
	})
}

func sessionOnlyKeys(file *ast.File) (ids []string) {
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || spec.Names[0].Name != "sessionOnlyOperations" {
			return true
		}
		for _, element := range spec.Values[0].(*ast.CompositeLit).Elts {
			if id, err := strconv.Unquote(element.(*ast.KeyValueExpr).Key.(*ast.BasicLit).Value); err == nil {
				ids = append(ids, id)
			}
		}
		return false
	})
	return ids
}

// straight visits what a list of statements evaluates whatever its input is:
// the head of a branch or a loop but not its body, and the function literals
// it passes on, such as the body of a transaction.
func straight(list []ast.Stmt, visit func(ast.Node)) {
	var walk func(n ast.Node) bool
	head := func(nodes ...ast.Node) {
		for _, n := range nodes {
			ast.Inspect(n, walk)
		}
	}
	walk = func(n ast.Node) bool {
		switch n := n.(type) {
		case nil:
			return false
		case *ast.FuncLit:
			straight(n.Body.List, visit)
			return false
		case *ast.IfStmt:
			if n.Init != nil {
				head(n.Init)
			}
			head(n.Cond)
			return false
		case *ast.ForStmt, *ast.SelectStmt, *ast.TypeSwitchStmt:
			return false
		case *ast.RangeStmt:
			head(n.X)
			return false
		case *ast.SwitchStmt:
			if n.Init != nil {
				head(n.Init)
			}
			if n.Tag != nil {
				head(n.Tag)
			}
			return false
		}
		visit(n)
		return true
	}
	for _, statement := range list {
		ast.Inspect(statement, walk)
	}
}
