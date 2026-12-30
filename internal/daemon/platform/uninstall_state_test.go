//go:build !halvo_e2e

package platform

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/advisory"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/atomicfile"
)

const modulePath = "github.com/halvo/halvo/"

// dirScan finds the names that the source of halvod uses in one of its
// directories. It follows the setting (a field of config.Config) through
// variables, parameters, fields and os.Root, and takes the constant beside it as
// the name: filepath.Join(dir, "x"), root.OpenFile("x"), write(dir, "x").
type dirScan struct {
	fset     *token.FileSet
	info     types.Info
	packages map[string]*types.Package
	files    map[string][]*ast.File
	dirs     map[types.Object]bool // hold the directory
	names    map[string]string     // name in the directory: first position
	named    map[types.Object]bool // hold a name in it
	unknown  map[string]bool       // a name that is no constant
}

// Import loads a package of this module for Linux. Other packages stay empty:
// the scan only needs what our own names mean.
func (s *dirScan) Import(p string) (*types.Package, error) {
	if pkg := s.packages[p]; pkg != nil {
		return pkg, nil
	}
	rel, own := strings.CutPrefix(p, modulePath)
	if !own || strings.HasPrefix(rel, "gen/") {
		pkg := types.NewPackage(p, path.Base(p))
		pkg.MarkComplete()
		s.packages[p] = pkg
		return pkg, nil
	}
	b := build.Default
	b.GOOS, b.GOARCH, b.CgoEnabled = "linux", "amd64", false
	dir := filepath.Join("..", "..", "..", filepath.FromSlash(rel))
	found, err := b.ImportDir(dir, 0)
	if err != nil {
		return nil, err
	}
	var files []*ast.File
	for _, name := range found.GoFiles {
		f, err := parser.ParseFile(s.fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	c := types.Config{Importer: s, Error: func(error) {}} // the empty packages make errors
	pkg, _ := c.Check(p, s.fset, files, &s.info)
	s.packages[p], s.files[p] = pkg, files
	return pkg, nil
}

func (s *dirScan) object(e ast.Expr) types.Object {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		return s.info.ObjectOf(e)
	case *ast.SelectorExpr:
		return s.info.ObjectOf(e.Sel)
	case *ast.StarExpr:
		return s.object(e.X)
	case *ast.UnaryExpr:
		return s.object(e.X)
	}
	return nil
}

// external is the package and name of a call into another module or the standard
// library, whose packages are empty here.
func (s *dirScan) external(call *ast.CallExpr) string {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if x, ok := sel.X.(*ast.Ident); ok {
			if p, ok := s.info.ObjectOf(x).(*types.PkgName); ok {
				return p.Imported().Path() + "." + sel.Sel.Name
			}
		}
	}
	return ""
}

func (s *dirScan) callee(call *ast.CallExpr) *types.Func {
	f, _ := s.object(call.Fun).(*types.Func)
	return f
}

// holds reports whether e is the directory: its path or an os.Root of it.
func (s *dirScan) holds(e ast.Expr) bool {
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		if f := s.callee(call); f != nil {
			return s.dirs[f]
		}
		switch s.external(call) {
		case "path/filepath.Clean", "path/filepath.Abs", "path/filepath.EvalSymlinks", "os.OpenRoot":
			return s.holds(call.Args[0])
		}
		return false
	}
	o := s.object(e)
	return o != nil && s.dirs[o]
}

// flow is an assignment of any kind: to a variable, field, parameter or result.
func (s *dirScan) flow(to types.Object, from ast.Expr) {
	if to == nil {
		return
	}
	if s.holds(from) {
		s.dirs[to] = true
	}
	if s.named[to] {
		s.name(from)
	}
}

// name takes e as a name in the directory. The values of a variable come with
// the next round.
func (s *dirScan) name(e ast.Expr) {
	at := s.fset.Position(e.Pos()).String()
	if v := s.info.Types[e].Value; v != nil && v.Kind() == constant.String {
		first, _, _ := strings.Cut(strings.TrimPrefix(constant.StringVal(v), "/"), "/")
		if first != "" && first != "." && first != ".." && s.names[first] == "" {
			s.names[first] = at
		}
		return
	}
	if o, ok := s.object(e).(*types.Var); ok {
		s.named[o] = true
		return
	}
	if sum, ok := ast.Unparen(e).(*ast.BinaryExpr); ok { // cacheName + "/" + version + ".deb"
		for {
			left, ok := sum.X.(*ast.BinaryExpr)
			if !ok || s.info.Types[left].Value != nil {
				break
			}
			sum = left
		}
		if v := s.info.Types[sum.X].Value; v != nil && strings.Contains(constant.StringVal(v), "/") {
			s.name(sum.X)
			return
		}
	}
	// The purge knows the temporary names of atomicfile (TestPurgeLeavesNothingOfTheDaemon).
	if !strings.HasSuffix(filepath.Dir(s.fset.Position(e.Pos()).Filename), "atomicfile") {
		s.unknown[at] = true
	}
}

func (s *dirScan) visit(n ast.Node, results *types.Func) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Body != nil {
				f, _ := s.info.Defs[n.Name].(*types.Func)
				s.visit(n.Body, f)
			}
			return false
		case *ast.FuncLit:
			s.visit(n.Body, nil)
			return false
		case *ast.ReturnStmt:
			if results != nil && len(n.Results) > 0 {
				s.flow(results, n.Results[0])
			}
		case *ast.AssignStmt:
			for i, to := range n.Lhs {
				if len(n.Lhs) == len(n.Rhs) {
					s.flow(s.object(to), n.Rhs[i])
				} else if i == 0 {
					s.flow(s.object(to), n.Rhs[0])
				}
			}
		case *ast.ValueSpec:
			for i, to := range n.Names {
				if i < len(n.Values) {
					s.flow(s.info.Defs[to], n.Values[i])
				}
			}
		case *ast.CompositeLit:
			t, _ := s.info.TypeOf(n).Underlying().(*types.Struct)
			for i, e := range n.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if t != nil {
						s.flow(s.object(kv.Key), kv.Value)
					}
				} else if t != nil && i < t.NumFields() {
					s.flow(t.Field(i), e)
				}
			}
		case *ast.CallExpr:
			s.call(n)
		}
		return true
	})
}

func (s *dirScan) call(n *ast.CallExpr) {
	receiver := false
	if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
		receiver = s.holds(sel.X)
	}
	if f := s.callee(n); f != nil {
		params := f.Signature().Params()
		uses := receiver || slices.ContainsFunc(n.Args, s.holds)
		for i := range min(len(n.Args), params.Len()) {
			if p := params.At(i); s.holds(n.Args[i]) {
				s.dirs[p] = true
			} else if uses && s.named[p] {
				s.name(n.Args[i])
			}
		}
		return
	}
	switch name := s.external(n); {
	case name == "path/filepath.Join":
		if s.holds(n.Args[0]) && len(n.Args) > 1 {
			s.name(n.Args[1])
		}
	case receiver && len(n.Args) > 0: // a method of os.Root
		s.name(n.Args[0])
		if m := n.Fun.(*ast.SelectorExpr).Sel.Name; m == "Rename" || m == "Link" || m == "Symlink" {
			s.name(n.Args[1])
		}
	}
}

// scanDir are the names that halvod uses in the directory of this setting.
func scanDir(t *testing.T, setting string) *dirScan {
	t.Helper()
	s := &dirScan{fset: token.NewFileSet(), packages: map[string]*types.Package{}, files: map[string][]*ast.File{},
		dirs: map[types.Object]bool{}, named: map[types.Object]bool{}, names: map[string]string{}, unknown: map[string]bool{},
		info: types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}}
	if _, err := s.Import(modulePath + "cmd/halvod"); err != nil {
		t.Fatal(err)
	}
	settings := s.packages[modulePath+"internal/daemon/platform/config"].Scope().Lookup("Config").Type().Underlying().(*types.Struct)
	for f := range settings.Fields() {
		if f.Name() == setting {
			s.dirs[f] = true
		}
	}
	if len(s.dirs) != 1 {
		t.Fatalf("config.Config has no %s", setting)
	}
	for known := 0; known != len(s.dirs)+len(s.named); {
		known = len(s.dirs) + len(s.named)
		for _, files := range s.files {
			for _, f := range files {
				if filepath.Base(s.fset.Position(f.Pos()).Filename) != "uninstall.go" { // the list itself
					s.visit(f, nil)
				}
			}
		}
	}
	return s
}

// The purge deletes the state directory only when nothing is left in it, and it
// deletes by name, because the directory may be a shared one. So the list has to
// know every name: a file that halvod gets without an entry there fails here.
//
// Task: TASK-0718 AC-02
func TestPurgeKnowsEveryNameInTheStateDirectory(t *testing.T) {
	t.Parallel()
	for setting, tc := range map[string]struct{ list, elsewhere []string }{
		"StateDir": {daemonStateEntries, []string{
			"daemon.db-wal", "daemon.db-shm", // SQLite
			HostKeyName + ".tmp",         // HostKey, until the key is complete
			".docker-installed-by-halvo", // node.sh
			dockerRootlessMarker,         // node.sh
			"acme"}},                     // config.DefaultACMEDir
		"UpdateDir": {updateDirEntries, nil},
	} {
		s := scanDir(t, setting)
		for _, name := range slices.Sorted(maps.Keys(s.names)) {
			if !slices.Contains(tc.list, name) {
				t.Errorf("%s: halvod has %s in its %s; add it to the list in uninstall.go", s.names[name], name, setting)
			}
		}
		for _, at := range slices.Sorted(maps.Keys(s.unknown)) {
			t.Errorf("%s: a name in %s that this test cannot read; make it a constant", at, setting)
		}
		// The other way round, so that the scan does not go blind.
		for _, name := range tc.list {
			if s.names[name] == "" && !slices.Contains(tc.elsewhere, name) {
				t.Errorf("%s is in the list, but nothing in halvod has it in its %s", name, setting)
			}
		}
	}
}

// purgedNames are what the purge deletes in the state directory if every other
// directory has its default.
func purgedNames() []string {
	return slices.Concat(daemonStateEntries, updateDirEntries, []string{"servers", "backups", "volumes", "install-logs"})
}

// The other directories of halvod are below the state directory by default. The
// purge deletes each with its setting; one more needs a setting there as well.
//
// Task: TASK-0718 AC-02
func TestPurgeKnowsEveryDefaultDirectory(t *testing.T) {
	t.Parallel()
	known := purgedNames()
	s := scanDir(t, "StateDir")
	for e, v := range s.info.Types {
		if v.Value == nil || v.Value.Kind() != constant.String {
			continue
		}
		if below, ok := strings.CutPrefix(constant.StringVal(v.Value), config.DefaultStateDir+"/"); ok {
			if first, _, _ := strings.Cut(below, "/"); !slices.Contains(known, first) {
				t.Errorf("%s: the purge does not know %s/%s", s.fset.Position(e.Pos()), config.DefaultStateDir, first)
			}
		}
	}
}

// The purge check for a real node has a list of its own, so that it does not
// believe what the purge says. Both name the same.
//
// Task: TASK-0718 AC-04
func TestThePurgeCheckOfANodeHasTheSameNames(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "test", "install", "vps-purge.py"))
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(script), `NODE_PATHS = tuple("/var/lib/halvod/" + name for name in (`)
	list, _, ok := strings.Cut(list, "))")
	if !ok {
		t.Fatal("NODE_PATHS not found")
	}
	var checked []string
	for _, name := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(list, -1) {
		checked = append(checked, name[1])
	}
	purged := purgedNames()
	slices.Sort(checked)
	slices.Sort(purged)
	if !slices.Equal(checked, purged) {
		t.Errorf("vps-purge.py expects\n%q\nto go, the purge deletes\n%q", checked, purged)
	}
}

// deletingSystem deletes what the purge deletes.
type deletingSystem struct{ scriptSystem }

func (s *deletingSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	switch path := args[len(args)-1]; name {
	case "rm":
		if err := os.RemoveAll(path); err != nil {
			return nil, err
		}
	case "rmdir":
		_ = os.Remove(path) // --ignore-fail-on-non-empty
	}
	return s.scriptSystem.Run(ctx, name, args...)
}

// Nothing of halvod is left, also not of a write that a crash interrupted. What
// somebody else has in the directory stays, and the directory with it.
//
// Task: TASK-0718 AC-01, AC-03
func TestPurgeLeavesNothingOfTheDaemon(t *testing.T) {
	for name, foreign := range map[string][]string{
		"its own directory":  nil,
		"a shared directory": {".notes.txt.0123456789abcdef.tmp", ".runtime-advisories.cache.tmp", "daemon.db.old", "notes.txt", "runtime-advisories.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			c, base := purgeHost(t)
			c.UpdateDir = c.StateDir // the default
			if err := os.Remove(filepath.Join(c.StateDir, "foreign.txt")); err != nil {
				t.Fatal(err)
			}
			var interrupted string // the name of atomicfile
			err := atomicfile.WriteFile(filepath.Join(c.StateDir, advisory.CacheFile), nil, atomicfile.Options{Perm: 0o600, BeforeRename: func() error {
				found, err := filepath.Glob(filepath.Join(c.StateDir, ".*.tmp"))
				if len(found) == 1 {
					interrupted = filepath.Base(found[0])
				}
				return errors.Join(err, context.Canceled)
			}})
			if interrupted == "" || !errors.Is(err, context.Canceled) {
				t.Fatal(interrupted, err)
			}
			for _, name := range append([]string{"daemon-settings.json", "store-enrollment.json", "update-state.json", HostKeyName + ".tmp", interrupted,
				"runtime-advisories.cache", "runtime-advisories.status", "runtime-advisories.initialized", "runtime-advisories.json", "runtime-advisories.json.sigs"}, foreign...) {
				if err := os.WriteFile(filepath.Join(c.StateDir, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: &deletingSystem{},
				Containers: &noContainers{}, PanelInstalled: noPanel, DpkgLock: freeLock,
				EnvFile: filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "tls"), InstallLog: filepath.Join(base, "install.log")}
			(&fakeMounts{}).attach(&o)
			if code := Uninstall(t.Context(), o); code != 0 {
				t.Fatalf("exit %d: %s", code, &out)
			}
			left, err := os.ReadDir(c.StateDir)
			if foreign == nil && !errors.Is(err, os.ErrNotExist) || foreign != nil && err != nil {
				t.Errorf("the state directory: %v", err)
			}
			var names []string
			for _, e := range left {
				names = append(names, e.Name())
			}
			if !slices.Equal(names, foreign) {
				t.Errorf("left are %q, want %q", names, foreign)
			}
		})
	}
}
