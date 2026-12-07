package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

type target struct{ Package, Name string }
type listTests func(context.Context, string, string) (map[string]bool, error)

func read(root, name string) ([]byte, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return r.ReadFile(name)
}

// declarations is only a package locator. The executable test listing below
// is authoritative, including platform constraints and invalid signatures.
func declarations(root string) (map[string][]target, error) {
	result := map[string][]target{}
	for _, base := range []string{"internal", "tools"} {
		err := filepath.WalkDir(filepath.Join(root, base), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "node_modules" || d.Name() == "vendor" {
					return filepath.SkipDir
				}
				if path != filepath.Join(root, base) {
					if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			for _, d := range file.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || (!strings.HasPrefix(fn.Name.Name, "Test") && !strings.HasPrefix(fn.Name.Name, "Fuzz")) {
					continue
				}
				t := target{"./" + filepath.ToSlash(rel), fn.Name.Name}
				duplicate := false
				for _, previous := range result[t.Name] {
					if previous == t {
						duplicate = true // platform-specific alternative declaration
						break
					}
				}
				if !duplicate {
					result[t.Name] = append(result[t.Name], t)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func loadTargets(root string) ([]target, error) {
	b, err := read(root, "Taskfile.yml")
	if err != nil {
		return nil, err
	}
	var tf struct {
		Tasks map[string]struct {
			Vars struct {
				Packaged []string `yaml:"FUZZ_PACKAGED"`
				Located  []string `yaml:"FUZZ_LOCATED"`
			} `yaml:"vars"`
			Cmds []string `yaml:"cmds"`
		} `yaml:"tasks"`
	}
	// Only decode the attack task: other tasks have mapping-valued commands.
	var doc struct {
		Tasks map[string]yaml.Node `yaml:"tasks"`
	}
	if err := yaml.Load(b, &doc); err != nil {
		return nil, err
	}
	n, ok := doc.Tasks["attack"]
	if !ok {
		return nil, fmt.Errorf("taskfile: missing attack task")
	}
	a := tf.Tasks["attack"]
	if err := n.Decode(&a); err != nil {
		return nil, err
	}
	if len(a.Cmds) != 1 || a.Cmds[0] != "go run ./tools/attackcheck short -jobs {{.ATTACK_JOBS}}" {
		return nil, fmt.Errorf("task attack must execute the strict shared attackcheck runner without guards or skipped targets")
	}
	decls, err := declarations(root)
	if err != nil {
		return nil, err
	}
	var ts []target
	for _, row := range a.Vars.Packaged {
		f := strings.Fields(row)
		if len(f) != 2 || !strings.HasPrefix(f[0], "./") || !strings.HasPrefix(f[1], "Fuzz") {
			return nil, fmt.Errorf("invalid FUZZ_PACKAGED entry %q", row)
		}
		ts = append(ts, target{f[0], f[1]})
	}
	for _, name := range a.Vars.Located {
		matches := decls[name]
		if len(matches) != 1 || !strings.HasPrefix(name, "Fuzz") {
			return nil, fmt.Errorf("%s: expected one defining package, found %d", name, len(matches))
		}
		ts = append(ts, matches[0])
	}
	sort.Slice(ts, func(i, j int) bool {
		if ts[i].Package == ts[j].Package {
			return ts[i].Name < ts[j].Name
		}
		return ts[i].Package < ts[j].Package
	})
	if len(ts) == 0 {
		return nil, fmt.Errorf("empty fuzz target manifest")
	}
	for i, t := range ts {
		if i > 0 && t == ts[i-1] {
			return nil, fmt.Errorf("duplicate fuzz target: %v", t)
		}
	}
	return ts, nil
}

func goListing(ctx context.Context, root, pkg string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	b, err := output(ctx, root, "go", "test", "-p", "2", "-list", "^(Test|Fuzz)", pkg)
	if err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, s := range strings.Split(string(b), "\n") {
		if testName.MatchString(s) {
			m[s] = true
		}
	}
	return m, nil
}

func validateTargets(ctx context.Context, root string, ts []target, list listTests) error {
	cache := map[string]map[string]bool{}
	for _, t := range ts {
		if cache[t.Package] == nil {
			m, err := list(ctx, root, t.Package)
			if err != nil {
				return err
			}
			cache[t.Package] = m
		}
		if !cache[t.Package][t.Name] {
			return fmt.Errorf("%s %s: go test -list does not list target", t.Package, t.Name)
		}
	}
	return nil
}
