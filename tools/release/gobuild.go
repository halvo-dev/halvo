package main

import (
	"bufio"
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// Release binaries and where `go build` finds them in the source tree.
var commands = []string{"halvo", "halvod"}

// versionPkg receives the version, commit and date through -ldflags -X.
// Only strings are set this way; the release key slots are Go values that
// no linker flag can change (SPEC-0012 D4).
const versionPkg = "github.com/halvo/halvo/internal/shared/version"

// buildSpec is everything that determines a release binary. Two builds with
// the same spec and the same source produce the same bytes (AC-03): the
// toolchain is pinned by go.mod's toolchain line, cgo is off, paths are
// trimmed, VCS stamping is off (the commit arrives through -ldflags), no
// build tags are set and the user's go env file and GOFLAGS are ignored.
type buildSpec struct {
	Src     string    // source checkout (module root of github.com/halvo/halvo)
	Version string    // SemVer without a leading v
	Commit  string    // full commit hash of the tag
	Epoch   time.Time // SOURCE_DATE_EPOCH: the commit time
	// Env adds environment variables (tests: a separate GOCACHE).
	Env []string
}

// ldflags returns the linker flags of a release build.
func (s buildSpec) ldflags() string {
	return strings.Join([]string{
		"-s", "-w",
		"-X", versionPkg + ".Version=v" + s.Version,
		"-X", versionPkg + ".Commit=" + s.Commit,
		"-X", versionPkg + ".Date=" + s.Epoch.UTC().Format(time.RFC3339),
	}, " ")
}

// goBuild builds halvo and halvod for goos/goarch into outDir.
func goBuild(ctx context.Context, s buildSpec, goos, goarch, outDir string) error {
	toolchain, err := goToolchain(filepath.Join(s.Src, "go.mod"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil { //nolint:gosec // public release layout
		return err
	}
	abs, err := filepath.Abs(outDir)
	if err != nil {
		return err
	}
	args := []string{"build", "-trimpath", "-buildvcs=false", "-ldflags", s.ldflags(), "-o", abs + string(os.PathSeparator)}
	for _, c := range commands {
		args = append(args, "./cmd/"+c)
	}
	cmd := exec.CommandContext(ctx, "go", args...) //nolint:gosec // fixed program, generated arguments
	cmd.Dir = s.Src
	cmd.Env = buildEnv(os.Environ(), toolchain, goos, goarch, s.Env)
	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build %s/%s: %w\n%s", goos, goarch, err, stderr.String())
	}
	return nil
}

// buildEnv is the environment of a release build: the caller's environment
// without any Go setting that changes the output, plus the fixed settings.
func buildEnv(base []string, toolchain, goos, goarch string, extra []string) []string {
	drop := map[string]bool{
		"GOFLAGS": true, "GOOS": true, "GOARCH": true, "CGO_ENABLED": true, "GOAMD64": true, "GOARM64": true,
		"GOARM": true, "GO386": true, "GOEXPERIMENT": true, "GOTOOLCHAIN": true, "GOENV": true, "GODEBUG": true,
		"GOROOT": true, "CC": true, "CXX": true, "CGO_CFLAGS": true, "CGO_LDFLAGS": true, "GOWORK": true,
		"SOURCE_DATE_EPOCH": true, "GOFIPS140": true,
	}
	env := make([]string, 0, len(base)+12)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] {
			env = append(env, kv)
		}
	}
	env = append(env,
		"GOENV=off", // no `go env -w` settings of the caller
		"GOFLAGS=",
		"GOWORK=off",
		"GOTOOLCHAIN="+toolchain,
		"CGO_ENABLED=0",
		"GOOS="+goos,
		"GOARCH="+goarch,
		"GOAMD64=v1",
		"GOARM64=v8.0",
	)
	return append(env, extra...)
}

// goToolchain reads the toolchain line of go.mod ("go1.27.4"), falling back
// to "go" + the go line, so every build uses exactly that Go release.
func goToolchain(goMod string) (string, error) {
	f, err := os.Open(goMod) //nolint:gosec // the source checkout's go.mod
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	var goLine string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && fields[0] == "toolchain" {
			return fields[1], nil
		}
		if len(fields) == 2 && fields[0] == "go" {
			goLine = fields[1]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if goLine == "" {
		return "", fmt.Errorf("%s: no go or toolchain line", goMod)
	}
	return "go" + goLine, nil
}

// contractVersion reads the NodeLink contract version from the panel and the
// daemon sources (both must agree; TASK-0111 forward note).
func contractVersion(src string) (string, error) {
	var found string
	for _, f := range []string{"internal/panel/infra/service.go", "internal/daemon/enroll/enroll.go"} {
		v, err := stringConst(filepath.Join(src, f), "ContractVersion")
		if err != nil {
			return "", err
		}
		if found != "" && v != found {
			return "", fmt.Errorf("contract versions differ: %s and %s", found, v)
		}
		found = v
	}
	return found, nil
}

// stringConst returns the value of the top-level string constant name in
// the Go file path.
func stringConst(path, name string) (string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, sp := range g.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if n.Name != name || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return "", fmt.Errorf("%s: %s is not a string literal", path, name)
				}
				return strconv.Unquote(lit.Value)
			}
		}
	}
	return "", fmt.Errorf("%s: no constant %s", path, name)
}

// checkReleaseVersion accepts SemVer without a leading v and without build
// metadata (TASK-0111 forward note: ReleaseVersion).
func checkReleaseVersion(v string) error {
	if v == "" || strings.HasPrefix(v, "v") || strings.Contains(v, "+") {
		return fmt.Errorf("version %q must be SemVer without a leading v or build metadata", v)
	}
	if _, err := release.ParseVersion(v); err != nil {
		return fmt.Errorf("version %q: %w", v, err)
	}
	return nil
}

// channelOf is the channel of a version: a pre-release goes to beta.
func channelOf(v string) string {
	if strings.Contains(v, "-") {
		return release.ChannelBeta
	}
	return release.ChannelStable
}

// buildWebUI builds the SPA and copies it into the panel's embed directory,
// as `task build` does (SPEC-0001 § Setup). The build output is ignored by
// git; earlier copies are removed first.
func buildWebUI(ctx context.Context, src string, out io.Writer) error {
	if err := checkNodeToolchain(ctx, src); err != nil {
		return err
	}
	dist := filepath.Join(src, "internal", "panel", "webui", "dist")
	steps := [][]string{
		{"pnpm", "install", "--frozen-lockfile"},
		{"pnpm", "--dir", "web/app", "run", "build"},
		{"git", "clean", "-fdXq", "--", "internal/panel/webui/dist"},
	}
	for _, s := range steps {
		cmd := exec.CommandContext(ctx, s[0], s[1:]...) //nolint:gosec // fixed programs and arguments
		cmd.Dir = src
		cmd.Stdout = out
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(s, " "), err)
		}
	}
	return copyTree(filepath.Join(src, "web", "app", "dist"), dist)
}

// copyTree copies the regular files and directories below from into to.
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(dst, 0o755) //nolint:gosec // public release layout
		case d.Type().IsRegular():
			data, err := os.ReadFile(p) //nolint:gosec // build output
			if err != nil {
				return err
			}
			return os.WriteFile(dst, data, 0o644) //nolint:gosec // build output, world-readable like the source
		default:
			return fmt.Errorf("%s: not a regular file", p)
		}
	})
}

// binaryFacts is what a release check reads from a Go binary without
// running it (`go version -m`).
type binaryFacts struct {
	GoVersion string
	Path      string
	Settings  map[string]string
}

func readBinaryFacts(r io.ReaderAt) (binaryFacts, error) {
	bi, err := buildinfo.Read(r)
	if err != nil {
		return binaryFacts{}, err
	}
	f := binaryFacts{GoVersion: bi.GoVersion, Path: bi.Path, Settings: map[string]string{}}
	for _, s := range bi.Settings {
		f.Settings[s.Key] = s.Value
	}
	return f, nil
}

// errNotReleaseBuild marks a binary built with other settings than a
// release build (a test tag, cgo, untrimmed paths, another platform).
var errNotReleaseBuild = errors.New("not a release build")

// checkReleaseBuild checks the recorded build settings of a release binary
// (TASK-0161 forward note: no -tags at all, so neither halvo_testkeys nor
// halvo_e2e; no cgo; trimmed paths; the expected platform).
func checkReleaseBuild(f binaryFacts, goos, goarch, toolchain string) error {
	if tags, ok := f.Settings["-tags"]; ok {
		return fmt.Errorf("%w: built with -tags %q", errNotReleaseBuild, tags)
	}
	want := map[string]string{"CGO_ENABLED": "0", "-trimpath": "true", "GOOS": goos, "GOARCH": goarch}
	for k, v := range want {
		if f.Settings[k] != v {
			return fmt.Errorf("%w: %s=%q, want %q", errNotReleaseBuild, k, f.Settings[k], v)
		}
	}
	if toolchain != "" && f.GoVersion != toolchain {
		return fmt.Errorf("%w: built with %s, want %s", errNotReleaseBuild, f.GoVersion, toolchain)
	}
	return nil
}

// hostCanRun reports whether a linux/goarch binary runs on this machine.
func hostCanRun(goarch string) bool {
	return runtime.GOOS == "linux" && runtime.GOARCH == goarch
}

// checkNodeToolchain refuses an SPA build with another Node major than
// .nvmrc or another pnpm than package.json's packageManager (review F13):
// the SPA is embedded in halvo, so its bytes must match CI's.
func checkNodeToolchain(ctx context.Context, src string) error {
	nvmrc, err := os.ReadFile(filepath.Join(src, ".nvmrc")) //nolint:gosec // source file
	if err != nil {
		return err
	}
	pkg, err := os.ReadFile(filepath.Join(src, "package.json")) //nolint:gosec // source file
	if err != nil {
		return err
	}
	var pm struct {
		PackageManager string `json:"packageManager"`
	}
	if err := json.Unmarshal(pkg, &pm); err != nil {
		return fmt.Errorf("package.json: %w", err)
	}
	node, err := toolOutput(ctx, src, "node", "--version")
	if err != nil {
		return err
	}
	wantNode := "v" + strings.TrimPrefix(strings.TrimSpace(string(nvmrc)), "v")
	if node != wantNode && !strings.HasPrefix(node, wantNode+".") {
		return fmt.Errorf("node %s, .nvmrc wants %s: the SPA would not match CI's", node, wantNode)
	}
	pnpm, err := toolOutput(ctx, src, "pnpm", "--version")
	if err != nil {
		return err
	}
	if want := strings.TrimPrefix(pm.PackageManager, "pnpm@"); pnpm != want {
		return fmt.Errorf("pnpm %s, package.json wants %s: the SPA would not match CI's", pnpm, want)
	}
	return nil
}

func toolOutput(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // fixed tool names and arguments
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}
