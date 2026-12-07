package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// scanGo returns the test and fuzz functions of a _test.go file and its
// line comments. A test is `func TestXxx(*testing.T)` or
// `func FuzzXxx(*testing.F)` as `go test` defines them; TestMain is not.
func scanGo(rel, pkg string, src []byte) ([]*TestDecl, []comment, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, fmt.Errorf("parse: %w", err)
	}
	var decls []*TestDecl
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Body == nil || !isGoTest(fd) {
			continue
		}
		top := &TestDecl{
			Kind: "go",
			File: rel,
			Line: fset.Position(fd.Pos()).Line,
			End:  fset.Position(fd.End()).Line,
			Name: fd.Name.Name,
			Pkg:  pkg,
		}
		decls = append(decls, top)
		decls = append(decls, subtests(fset, fd.Body, top)...)
	}
	lines := strings.Split(string(src), "\n")
	var comments []comment
	for _, g := range f.Comments {
		for _, c := range g.List {
			if !strings.HasPrefix(c.Text, "//") {
				continue // D21: `//` comments only
			}
			pos := fset.Position(c.Slash)
			full := pos.Line-1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[pos.Line-1]), "//")
			comments = append(comments, comment{
				Line: pos.Line,
				Text: strings.TrimLeft(strings.TrimPrefix(c.Text, "//"), " \t"),
				Full: full,
			})
		}
	}
	return decls, comments, nil
}

func isGoTest(fd *ast.FuncDecl) bool {
	name := fd.Name.Name
	var want string
	switch {
	case strings.HasPrefix(name, "Test"):
		want = "T"
		name = strings.TrimPrefix(name, "Test")
	case strings.HasPrefix(name, "Fuzz"):
		want = "F"
		name = strings.TrimPrefix(name, "Fuzz")
	default:
		return false
	}
	if r, _ := utf8.DecodeRuneInString(name); name != "" && unicode.IsLower(r) {
		return false
	}
	params := fd.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == want
}

// subtests returns the `x.Run(name, func(...) {...})` calls inside a test
// body as declarations of their own, so a reference inside a subtest needs
// that subtest's result (a skipped subtest does not count although its
// parent passes). A literal name becomes "Parent/name" as go test reports
// it (spaces as underscores); any other name is Dynamic: then every
// subtest of the parent must pass.
func subtests(fset *token.FileSet, body ast.Node, parent *TestDecl) []*TestDecl {
	var out []*TestDecl
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Run" {
			return true
		}
		fn, ok := call.Args[1].(*ast.FuncLit)
		if !ok || len(fn.Type.Params.List) != 1 {
			return true
		}
		d := &TestDecl{
			Kind:   "go",
			File:   parent.File,
			Line:   fset.Position(call.Pos()).Line,
			End:    fset.Position(call.End()).Line,
			Pkg:    parent.Pkg,
			Parent: parent,
		}
		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING && !parent.Dynamic {
			if name, err := strconv.Unquote(lit.Value); err == nil {
				d.Name = parent.Name + "/" + strings.ReplaceAll(name, " ", "_")
			}
		}
		if d.Name == "" {
			d.Name, d.Dynamic = parent.Name+"/*", true
		}
		out = append(out, d)
		out = append(out, subtests(fset, fn.Body, d)...)
		return false
	})
	return out
}
