// Command licaudit implements the unsigned, local release gates of SPEC-0015.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "release gate:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: licaudit audit|sbom|vuln|repro [flags]")
	}
	switch args[0] {
	case "audit", "sbom":
		return audit(ctx, args[0], args[1:])
	case "vuln":
		return vuln(ctx, args[1:])
	case "repro":
		return repro(ctx, args[1:])
	default:
		return fmt.Errorf("unknown gate %q", args[0])
	}
}

func output(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	return outputEnv(ctx, dir, name, gateEnv(), args...)
}

func outputTarget(ctx context.Context, dir, arch string, args ...string) ([]byte, error) {
	env := gateEnv()
	for i, entry := range env {
		if strings.HasPrefix(entry, "GOOS=") {
			env[i] = "GOOS=linux"
		}
		if strings.HasPrefix(entry, "GOARCH=") {
			env[i] = "GOARCH=" + arch
		}
	}
	return outputEnv(ctx, dir, "go", env, args...)
}

func outputEnv(ctx context.Context, dir, name string, env []string, args ...string) ([]byte, error) {
	if !allowedCommand(name, args) {
		return nil, fmt.Errorf("unsupported gate command: %s %v", name, args)
	}
	var cmd *exec.Cmd
	switch name {
	case "go":
		cmd = exec.CommandContext(ctx, "go")
	case "pnpm":
		cmd = exec.CommandContext(ctx, "pnpm")
	case "git":
		cmd = exec.CommandContext(ctx, "git")
	default:
		return nil, fmt.Errorf("unsupported gate executable %q", name)
	}
	cmd.Args = append(cmd.Args, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		return b, fmt.Errorf("%s %v: %w", name, args, err)
	}
	return b, nil
}

func gateEnv() []string {
	drop := map[string]bool{"GOFLAGS": true, "GOENV": true, "GOWORK": true, "GOOS": true, "GOARCH": true, "CGO_ENABLED": true, "GOVULNDB": true, "GOMAXPROCS": true}
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !drop[key] {
			env = append(env, entry)
		}
	}
	return append(env, "GOFLAGS=-p=2", "GOENV=off", "GOWORK=off", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0", "GOVULNDB=https://vuln.go.dev", "GOMAXPROCS=2")
}

// Input paths are explicit local CLI arguments, anchored through os.Root so
// filesystem reads cannot escape via a last-component symlink.
func readFile(path string) ([]byte, error) {
	path = filepath.Clean(path)
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(filepath.Base(path))
}

var moduleVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9./_!~-]*@v[0-9][A-Za-z0-9.+-]*$`)

func allowedCommand(name string, args []string) bool {
	commands := map[string][][]string{
		"go": {
			{"list", "-mod=readonly", "-m", "-json", "all"},
			{"list", "-mod=readonly", "-m", "-json", "-modfile=toolchain.mod", "all"},
			{"list", "-mod=readonly", "-deps", "-f", "{{if .Module}}{{.Module.Path}}@{{.Module.Version}}{{end}}", "./cmd/halvo", "./cmd/halvod"},
			{"list", "-mod=readonly", "-deps", "-test", "-f", "{{if .Module}}{{.Module.Path}}@{{.Module.Version}}{{end}}", "./..."},
			{"list", "-mod=readonly", "-modfile=toolchain.mod", "-deps", "-f", "{{if .Module}}{{.Module.Path}}@{{.Module.Version}}{{end}}", "tool"},
			{"run", "golang.org/x/vuln/cmd/govulncheck@v1.10.0", "-json", "-db", "https://vuln.go.dev", "./..."},
		},
		"pnpm": {{"-r", "licenses", "list", "--json", "--prod"}, {"audit", "--prod", "--json"}},
		"git":  {{"status", "--porcelain", "--untracked-files=normal"}, {"rev-parse", "HEAD"}},
	}
	for _, command := range commands[name] {
		if slices.Equal(args, command) {
			return true
		}
	}
	if name != "go" || len(args) != 4 {
		return false
	}
	return slices.Equal(args[:3], []string{"mod", "download", "-json"}) && moduleVersion.MatchString(args[3])
}

func writeFile(path string, data []byte) error {
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return root.WriteFile(path, data, 0o600)
}
