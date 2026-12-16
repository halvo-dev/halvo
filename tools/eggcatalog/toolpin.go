package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// The signing context of `eggcatalog sign`, the same safeguards as `release
// sign` (tools/release/toolpin.go, TASK-0337 AC-01): it refuses to run as
// root, with dynamic-loader variables or with a PATH another user could
// change ahead of the system directories; minisign is resolved once,
// must be root-owned along its whole path (and so must every library it
// loads, dylib.go) and is re-hashed right before it starts; it gets a
// fixed environment. toolpin_unix.go, toolpin_other.go and dylib.go are
// byte-identical copies of tools/release (TestSigningSafeguardsInStep);
// the functions below mirror tools/release/toolpin.go for the one program
// sign starts.

// systemPathDirs are the system locations of PATH.
var systemPathDirs = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}

// childPATH is the PATH of minisign.
const childPATH = "/usr/bin:/bin:/usr/sbin:/sbin"

// childEnvKeys are the only variables minisign gets besides PATH and LC_*.
var childEnvKeys = []string{"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "TERM"}

// errUntrustedPath matches every refusal of a path a non-root user could
// change.
var errUntrustedPath = errors.New("not root-owned or writable by group or others")

// pinnedTool is a resolved, hashed program.
type pinnedTool struct {
	Name   string
	Path   string
	SHA256 string
}

// checkSigningContext refuses to sign as root and refuses an unsafe PATH.
func checkSigningContext(path string) error {
	if os.Geteuid() == 0 {
		return errors.New("sign: refusing to run as root: sign as the dedicated signing user (docs/release/egg-catalog.md)")
	}
	return checkSearchPath(path)
}

// checkSearchPath checks PATH up to its first system directory (as
// tools/release).
func checkSearchPath(path string) error {
	for _, dir := range filepath.SplitList(path) {
		if slices.Contains(systemPathDirs, filepath.Clean(dir)) {
			return nil
		}
		if dir == "" || !filepath.IsAbs(dir) {
			return fmt.Errorf("sign: PATH has the relative entry %q ahead of the system directories: refusing", dir)
		}
		check := dir
		for {
			if _, err := os.Lstat(check); err == nil || !errors.Is(err, os.ErrNotExist) { //nolint:gosec // inspects a PATH entry, opens nothing
				break
			}
			parent := filepath.Dir(check)
			if parent == check {
				break
			}
			check = parent
		}
		if err := checkTrustedPath(check); err != nil {
			return fmt.Errorf("sign: PATH entry %s comes before %s and is %w: remove it from the signing user's PATH or move it after the system directories", dir, strings.Join(systemPathDirs, ", "), err)
		}
	}
	return fmt.Errorf("sign: PATH holds none of %s: refusing", strings.Join(systemPathDirs, ", "))
}

// checkTrustedPath requires p and every directory above it to be root-owned
// and not writable by group or others, along the path as given and with
// symlinks resolved.
func checkTrustedPath(p string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%s: not an absolute path", p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	for _, q := range []string{filepath.Clean(p), real} {
		for c := q; ; c = filepath.Dir(c) {
			if err := checkTrustedEntry(c); err != nil {
				return err
			}
			if filepath.Dir(c) == c {
				break
			}
		}
	}
	return nil
}

// pinTool resolves name, checks it (unless trustAny, for tests with fake
// tools) and records its SHA-256.
func pinTool(name string, trustAny bool) (*pinnedTool, error) {
	p := name
	if !strings.ContainsRune(name, '/') {
		lp, err := exec.LookPath(name)
		if err != nil {
			return nil, fmt.Errorf("sign: %s: %w", name, err)
		}
		p = lp
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("sign: %s: %w", name, err)
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
		return nil, fmt.Errorf("sign: %s (%s) is not an executable file", name, real)
	}
	if !trustAny {
		if err := checkTrustedPath(abs); err != nil {
			return nil, fmt.Errorf("sign: %s (%s) is %w: install it root-owned for the signing user (docs/release.md)", name, abs, err)
		}
		if runtime.GOOS == "darwin" && isXcrunShim(real) {
			return nil, fmt.Errorf("sign: %s (%s) is an xcrun shim: pass the real program path", name, real)
		}
		if err := checkLinkedLibraries(real); err != nil {
			return nil, fmt.Errorf("sign: %s (%s): %w", name, real, err)
		}
	}
	sum, err := sha256File(real)
	if err != nil {
		return nil, err
	}
	return &pinnedTool{Name: name, Path: real, SHA256: sum}, nil
}

// run re-hashes the pinned program and runs it with the fixed environment;
// a changed program is refused before it starts.
func (pt *pinnedTool) run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	sum, err := sha256File(pt.Path)
	if err != nil {
		return fmt.Errorf("sign: %s: %w", pt.Path, err)
	}
	if sum != pt.SHA256 {
		return fmt.Errorf("sign: %s (%s) changed since it was checked (SHA-256 %s, now %s): refusing", pt.Name, pt.Path, pt.SHA256, sum)
	}
	cmd := exec.CommandContext(ctx, pt.Path, args...) //nolint:gosec // pinned program, generated arguments
	cmd.Env = childEnvFrom(os.Environ())
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(pt.Path), err)
	}
	return nil
}

func childEnvFrom(environ []string) []string {
	env := []string{"PATH=" + childPATH}
	for _, e := range environ {
		k, _, ok := strings.Cut(e, "=")
		if ok && (slices.Contains(childEnvKeys, k) || strings.HasPrefix(k, "LC_")) {
			env = append(env, e)
		}
	}
	return env
}

// checkLoaderEnv refuses dynamic-loader variables in sign's environment.
func checkLoaderEnv(environ []string) error {
	for _, e := range environ {
		k, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(k, "DYLD_") || strings.HasPrefix(k, "LD_") {
			return fmt.Errorf("sign: the environment sets %s: refusing (unset every DYLD_* and LD_* variable)", k)
		}
	}
	return nil
}

// xcrunShims are /usr/bin programs on macOS that only start the same tool
// of the active developer directory.
var xcrunShims = []string{"/usr/bin/git", "/usr/bin/xcrun", "/usr/bin/clang", "/usr/bin/cc", "/usr/bin/make"}

func isXcrunShim(p string) bool { return slices.Contains(xcrunShims, p) }

func sha256File(p string) (string, error) {
	f, err := os.Open(p) //nolint:gosec // pinned program
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
