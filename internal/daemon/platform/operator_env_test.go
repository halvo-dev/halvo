package platform_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// operatorFileName is the base name of the operator env file
// (config.DefaultEnvFile, SPEC-0014 D52).
const operatorFileName = "halvod.env"

// Parity D2-10 (FT-R1b, SPEC-0014 D52): the config halvod hands to
// platform.Run, parsed as under systemd (the default file) and as from a
// shell (--env-file), holds the file's settings but no string that names
// the file. The only other route to the path, argv, is pinned by
// TestOnlyKnownDaemonSourcesReadOsArgs.
func TestRunConfigCarriesNoOperatorFilePath(t *testing.T) {
	etc := t.TempDir()
	envFile := filepath.Join(etc, operatorFileName)
	state := filepath.Join(t.TempDir(), "state")
	operator := "# operator comment\nHALVOD_STATE_DIR=" + state + "\nHALVOD_LOG_MAX_FILE=7\nHALVOD_DEV=true\nHALVOD_LISTEN=127.0.0.1:8443\n"
	if err := os.WriteFile(envFile, []byte(operator), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		env  config.Env
	}{
		{"systemd default file", []string{"run"}, config.Env{DefaultFile: envFile}},
		{"explicit --env-file", []string{"run", "--env-file", envFile}, config.Env{}},
	} {
		c, err := config.ParseEnv(tc.args, tc.env)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if c.StateDir != state || c.LogMaxFile != 7 {
			t.Fatalf("%s: env file not applied: state %q log-max-file %d", tc.name, c.StateDir, c.LogMaxFile)
		}
		sawState := false
		walkStrings(reflect.ValueOf(c), "Config", map[uintptr]bool{}, func(path, s string) {
			sawState = sawState || s == state
			if strings.Contains(s, envFile) || strings.Contains(s, operatorFileName) {
				t.Errorf("%s: %s = %q names the operator env file; the run loop must not know its path", tc.name, path, s)
			}
		})
		// The walk must reach the strings of the config, or it proves nothing.
		if !sawState {
			t.Fatalf("%s: the walk did not reach Config.StateDir", tc.name)
		}
	}
}

// walkStrings calls visit for every string reachable from v, unexported
// fields included.
func walkStrings(v reflect.Value, path string, seen map[uintptr]bool, visit func(path, s string)) {
	switch v.Kind() {
	case reflect.String:
		visit(path, v.String())
	case reflect.Pointer:
		if v.IsNil() || seen[v.Pointer()] {
			return
		}
		seen[v.Pointer()] = true
		walkStrings(v.Elem(), path, seen, visit)
	case reflect.Interface:
		if !v.IsNil() {
			walkStrings(v.Elem(), path, seen, visit)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			walkStrings(v.Field(i), path+"."+v.Type().Field(i).Name, seen, visit)
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			walkStrings(v.Index(i), path+"[]", seen, visit)
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			walkStrings(iter.Key(), path+"{key}", seen, visit)
			walkStrings(iter.Value(), path+"{}", seen, visit)
		}
	default:
		// Numbers, bools, funcs and channels hold no path.
	}
}

// Parity D2-10 (FT-R1b): outside the config package, which only reads the
// file, the daemon names the operator env file in exactly one place: the
// host uninstall, which removes it on an explicit purge. No other daemon
// source (the run loop, enrollment, self-update, doctor, maintenance) holds
// its path, so none can rewrite it on a boot.
func TestOnlyConfigAndUninstallNameTheOperatorFile(t *testing.T) {
	roots := []string{"..", filepath.Join("..", "..", "..", "cmd", "halvod")}
	configDir := filepath.Join("..", "platform", "config")
	allowed := filepath.Join("..", "platform", "uninstall.go")
	fset := token.NewFileSet()
	var named []string
	checked := 0
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			checked++
			ast.Inspect(f, func(n ast.Node) bool {
				hit := false
				switch n := n.(type) {
				case *ast.BasicLit:
					hit = n.Kind == token.STRING && strings.Contains(n.Value, operatorFileName)
				case *ast.Ident:
					hit = n.Name == "DefaultEnvFile" || n.Name == "DaemonEnvFile"
				}
				if hit {
					named = append(named, path)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 100 {
		t.Fatalf("only %d daemon sources checked; the walk is broken", checked)
	}
	slices.Sort(named)
	named = slices.Compact(named)
	sawConfig, sawUninstall := false, false
	for _, path := range named {
		switch {
		case filepath.Dir(path) == configDir:
			sawConfig = true
		case path == allowed:
			sawUninstall = true
		default:
			t.Errorf("%s names the operator env file (%s); only the config reader and the uninstall purge may (SPEC-0014 D52)", path, operatorFileName)
		}
	}
	// The scan must still find the two known references, or it proves
	// nothing.
	if !sawConfig || !sawUninstall {
		t.Fatalf("scan lost the known references: config %v, uninstall %v (found %v)", sawConfig, sawUninstall, named)
	}
}

// Parity D2-10 (FT-R1b): the only other way to the operator file's path is
// halvod's argv (`--env-file`). Outside cmd/halvod, the daemon reads os.Args
// in exactly two places: the self-update, which passes the run flags on to
// `halvod doctor --quick` (it reads the file too), and the quota probe
// subprocess, which reads only its own argv. A new reader fails here, so a
// later write of the --env-file path cannot hide behind os.Args.
func TestOnlyKnownDaemonSourcesReadOsArgs(t *testing.T) {
	allowed := map[string]bool{
		filepath.Join("..", "platform", "update.go"):    true, // DaemonArgs for doctor --quick
		filepath.Join("..", "quota", "kernel_linux.go"): true, // the probe subprocess's own argv
	}
	fset := token.NewFileSet()
	var readers []string
	checked := 0
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		checked++
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Args" {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" {
					readers = append(readers, path)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 100 {
		t.Fatalf("only %d daemon sources checked; the walk is broken", checked)
	}
	slices.Sort(readers)
	readers = slices.Compact(readers)
	for _, path := range readers {
		if !allowed[path] {
			t.Errorf("%s reads os.Args; only the self-update and the quota probe may (the --env-file path must not reach a writer, SPEC-0014 D52)", path)
		}
	}
	if !slices.Contains(readers, filepath.Join("..", "platform", "update.go")) {
		t.Fatalf("scan lost the known os.Args reader in platform/update.go (found %v)", readers)
	}
}
