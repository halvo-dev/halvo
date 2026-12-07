package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/constant"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// sourceDirs are the trees whose non-test Go files the references read:
// the binaries, the product packages and the generated catalogs. test/
// (harnesses, test images) and testdata/ directories are test code.
var sourceDirs = []string{"cmd", "internal", "gen"}

// goFile is one parsed non-test Go file.
type goFile struct {
	rel   string // slash path relative to the repository root
	ast   *ast.File
	build string // the //go:build expression, "" for none
	pkg   *goPackage
}

// goPackage is one directory's non-test Go files.
type goPackage struct {
	dir        string // slash path relative to the repository root
	importPath string
	name       string
	files      []*goFile
	consts     map[string]constSpec
}

// constSpec is one package-level constant with the file it is declared in.
type constSpec struct {
	expr ast.Expr
	file *goFile
}

// source is the parsed Go tree of a repository.
type source struct {
	root     string
	module   string
	fset     *token.FileSet
	packages map[string]*goPackage // by import path
	dirs     []string              // sorted import paths
}

// loadSource parses every non-test Go file below sourceDirs. Every read
// goes through an os.Root of the repository, so no path leaves it.
func loadSource(root string) (*source, error) {
	fsys, closeRoot, err := repoFS(root)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	module, err := modulePath(fsys)
	if err != nil {
		return nil, err
	}
	s := &source{root: root, module: module, fset: token.NewFileSet(), packages: map[string]*goPackage{}}
	for _, top := range sourceDirs {
		err := fs.WalkDir(fsys, top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if name := d.Name(); name == "testdata" || (strings.HasPrefix(name, ".") && p != top) || name == "node_modules" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			return s.parseFile(fsys, p)
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	for ip := range s.packages {
		s.dirs = append(s.dirs, ip)
	}
	sort.Strings(s.dirs)
	for _, ip := range s.dirs {
		p := s.packages[ip]
		sort.Slice(p.files, func(i, j int) bool { return p.files[i].rel < p.files[j].rel })
		p.consts = map[string]constSpec{}
		for _, f := range p.files {
			for _, decl := range f.ast.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					continue
				}
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							p.consts[name.Name] = constSpec{expr: vs.Values[i], file: f}
						}
					}
				}
			}
		}
	}
	return s, nil
}

func (s *source) parseFile(fsys fs.FS, rel string) error {
	src, err := fs.ReadFile(fsys, rel)
	if err != nil {
		return err
	}
	f, err := parser.ParseFile(s.fset, rel, src, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", rel, err)
	}
	dir := path.Dir(rel)
	ip := s.module + "/" + dir
	pkg := s.packages[ip]
	if pkg == nil {
		pkg = &goPackage{dir: dir, importPath: ip, name: f.Name.Name}
		s.packages[ip] = pkg
	}
	gf := &goFile{rel: rel, ast: f, build: buildExpr(f), pkg: pkg}
	pkg.files = append(pkg.files, gf)
	return nil
}

// buildExpr returns the file's //go:build expression.
func buildExpr(f *ast.File) string {
	for _, cg := range f.Comments {
		if cg.Pos() > f.Package {
			break
		}
		for _, c := range cg.List {
			if constraint.IsGoBuild(c.Text) {
				if e, err := constraint.Parse(c.Text); err == nil {
					return e.String()
				}
			}
		}
	}
	return ""
}

// repoFS opens the repository root as an os.Root file system.
func repoFS(root string) (fs.FS, func(), error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, err
	}
	return r.FS(), func() { _ = r.Close() }, nil
}

func modulePath(fsys fs.FS) (string, error) {
	b, err := fs.ReadFile(fsys, "go.mod")
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(rest), nil
		}
	}
	return "", errors.New("go.mod has no module line")
}

// pkg returns the package of a repository directory (slash path).
func (s *source) pkg(dir string) (*goPackage, error) {
	p := s.packages[s.module+"/"+dir]
	if p == nil {
		return nil, fmt.Errorf("package %s not found", dir)
	}
	return p, nil
}

func (s *source) pos(n ast.Node) token.Position { return s.fset.Position(n.Pos()) }

// text prints an expression as Go source.
func (s *source) text(e ast.Node) string {
	var b strings.Builder
	_ = printer.Fprint(&b, s.fset, e)
	return b.String()
}

// value is a constant with a marker for time.Duration arithmetic.
type value struct {
	c        constant.Value
	duration bool
}

var timeUnits = map[string]time.Duration{
	"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
	"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour,
}

// importName maps a file's import names to import paths.
func (s *source) importName(f *goFile, name string) (string, bool) {
	for _, im := range f.ast.Imports {
		ip, err := strconv.Unquote(im.Path.Value)
		if err != nil {
			continue
		}
		local := path.Base(ip)
		if p := s.packages[ip]; p != nil {
			local = p.name
		}
		if im.Name != nil {
			local = im.Name.Name
		}
		if local == name {
			return ip, true
		}
	}
	return "", false
}

// eval evaluates a constant expression of file f: literals, true/false,
// package-level constants of the module (same package or imported), the
// time units and arithmetic on them.
func (s *source) eval(f *goFile, e ast.Expr) (value, bool) {
	return s.evalDepth(f, e, 0)
}

func (s *source) evalDepth(f *goFile, e ast.Expr, depth int) (value, bool) {
	if depth > 32 {
		return value{}, false
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		c := constant.MakeFromLiteral(e.Value, e.Kind, 0)
		return value{c: c}, c.Kind() != constant.Unknown
	case *ast.ParenExpr:
		return s.evalDepth(f, e.X, depth+1)
	case *ast.Ident:
		switch e.Name {
		case "true", "false":
			return value{c: constant.MakeBool(e.Name == "true")}, true
		}
		if spec, ok := f.pkg.consts[e.Name]; ok {
			return s.evalDepth(spec.file, spec.expr, depth+1)
		}
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		if !ok {
			return value{}, false
		}
		ip, ok := s.importName(f, x.Name)
		if !ok {
			return value{}, false
		}
		if ip == "time" {
			if d, ok := timeUnits[e.Sel.Name]; ok {
				return value{c: constant.MakeInt64(int64(d)), duration: true}, true
			}
			return value{}, false
		}
		if p := s.packages[ip]; p != nil {
			if spec, ok := p.consts[e.Sel.Name]; ok {
				return s.evalDepth(spec.file, spec.expr, depth+1)
			}
		}
	case *ast.UnaryExpr:
		x, ok := s.evalDepth(f, e.X, depth+1)
		if !ok {
			return value{}, false
		}
		return value{c: constant.UnaryOp(e.Op, x.c, 0), duration: x.duration}, true
	case *ast.BinaryExpr:
		x, ok1 := s.evalDepth(f, e.X, depth+1)
		y, ok2 := s.evalDepth(f, e.Y, depth+1)
		if !ok1 || !ok2 {
			return value{}, false
		}
		var c constant.Value
		switch e.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			c = constant.MakeBool(constant.Compare(x.c, e.Op, y.c))
		case token.SHL, token.SHR:
			n, ok := constant.Uint64Val(y.c)
			if !ok {
				return value{}, false
			}
			c = constant.Shift(x.c, e.Op, uint(n))
		default:
			if x.c.Kind() != y.c.Kind() && (x.c.Kind() == constant.String || y.c.Kind() == constant.String) {
				return value{}, false
			}
			c = constant.BinaryOp(x.c, e.Op, y.c)
		}
		return value{c: c, duration: x.duration || y.duration}, c.Kind() != constant.Unknown
	}
	return value{}, false
}

// stringValue evaluates e to a string constant.
func (s *source) stringValue(f *goFile, e ast.Expr) (string, bool) {
	v, ok := s.eval(f, e)
	if !ok || v.c.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(v.c), true
}

// display renders a default value the way the flag package prints it:
// durations as time.Duration, strings unquoted, the rest as Go literals;
// an expression that is not constant as its source.
func (s *source) display(f *goFile, e ast.Expr) string {
	v, ok := s.eval(f, e)
	if !ok {
		return s.text(e)
	}
	switch {
	case v.duration:
		if n, exact := constant.Int64Val(v.c); exact {
			return time.Duration(n).String()
		}
	case v.c.Kind() == constant.String:
		return constant.StringVal(v.c)
	}
	return v.c.ExactString()
}

// docText is a comment group as one line ("" for none), directives
// dropped.
func docText(groups ...*ast.CommentGroup) string {
	for _, g := range groups {
		if g == nil {
			continue
		}
		if t := strings.Join(strings.Fields(g.Text()), " "); t != "" {
			return t
		}
	}
	return ""
}
