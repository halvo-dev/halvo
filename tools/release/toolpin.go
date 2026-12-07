package main

import (
	"context"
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

// The signing context (TASK-0337 AC-01, S-16 group C review): `release
// sign` runs no build code of the tag, and every program it starts (gh,
// cosign, git, minisign) is pinned. pinTool resolves the program to an
// absolute path once, refuses a file or directory another user than root
// could replace, and records its SHA-256; runPinned re-hashes it right
// before every start and refuses a changed file. Children get a fixed
// system PATH, never the caller's.

// systemPathDirs are the system locations of PATH; every PATH entry ahead
// of the first of them must be root-owned and not group or world writable
// (checkSearchPath).
var systemPathDirs = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}

// childPATH is the PATH of every program release sign starts.
const childPATH = "/usr/bin:/bin:/usr/sbin:/sbin"

// pinnedTool is a resolved, hashed program.
type pinnedTool struct {
	Name   string // as given (flag value)
	Path   string // absolute path, symlinks resolved
	SHA256 string // when it was pinned
}

// toolPins holds the pinned programs of one release sign run.
type toolPins struct {
	tools map[string]*pinnedTool
	// trustAny skips the ownership checks (tests run fake tools from
	// their own temporary directories); hashing and re-checking stay.
	trustAny bool
}

// errUntrustedPath matches every refusal of a path a non-root user could
// change.
var errUntrustedPath = errors.New("not root-owned or writable by group or others")

// checkSigningContext refuses to sign as root (every check below would be
// meaningless) and refuses a PATH whose entries ahead of the system
// directories another user than root could write (TASK-0337 AC-01).
func checkSigningContext(path string) error {
	if os.Geteuid() == 0 {
		return errors.New("sign: refusing to run as root: sign as the dedicated signing user (docs/release.md)")
	}
	return checkSearchPath(path)
}

// checkSearchPath checks PATH up to its first system directory: every
// entry before it must be absolute and trusted (checkTrustedPath); a
// missing entry must have a trusted existing parent, so nobody else can
// create it later. A PATH without any system directory is refused.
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

// checkTrustedPath requires p (absolute) and every directory above it to
// be owned by root and not writable by group or others, both along the
// path as given (a symlink is checked for its owner only) and along the
// path with symlinks resolved.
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

// pinTool resolves name (a path, or a program looked up in PATH), checks
// it (unless trustAny) and records its SHA-256.
func (t *toolPins) pinTool(name string) (*pinnedTool, error) {
	if t.tools == nil {
		t.tools = map[string]*pinnedTool{}
	}
	if p := t.tools[name]; p != nil {
		return p, nil
	}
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
	if !t.trustAny {
		if err := checkTrustedPath(abs); err != nil {
			return nil, fmt.Errorf("sign: %s (%s) is %w: install it root-owned for the signing user (docs/release.md)", name, abs, err)
		}
		if runtime.GOOS == "darwin" && isXcrunShim(real) {
			return nil, fmt.Errorf("sign: %s (%s) is an xcrun shim that runs the tool of the selected developer directory: pass its real path, e.g. -git /Library/Developer/CommandLineTools/usr/bin/git", name, real)
		}
		if err := checkLinkedLibraries(real); err != nil {
			return nil, fmt.Errorf("sign: %s (%s): %w", name, real, err)
		}
	}
	sum, _, err := sha256File(real)
	if err != nil {
		return nil, err
	}
	pt := &pinnedTool{Name: name, Path: real, SHA256: sum}
	t.tools[name] = pt
	return pt, nil
}

// runPinned re-hashes the pinned program and runs it with fixed arguments
// and the fixed child PATH; a changed program is refused before it starts.
func (t *toolPins) runPinned(ctx context.Context, name string, args []string, stdin io.Reader, stdout io.Writer) error {
	pt := t.tools[name]
	if pt == nil {
		return fmt.Errorf("sign: %s was not pinned before use", name)
	}
	sum, _, err := sha256File(pt.Path)
	if err != nil {
		return fmt.Errorf("sign: %s: %w", pt.Path, err)
	}
	if sum != pt.SHA256 {
		return fmt.Errorf("sign: %s (%s) changed since it was checked (SHA-256 %s, now %s): refusing", pt.Name, pt.Path, pt.SHA256, sum)
	}
	return runToolEnv(ctx, pt.Path, args, childEnv(), stdin, stdout)
}

// pinnedOutput is runPinned that returns the trimmed standard output.
func (t *toolPins) pinnedOutput(ctx context.Context, name string, args ...string) (string, error) {
	var out strings.Builder
	if err := t.runPinned(ctx, name, args, nil, &out); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// childEnvKeys are the only variables a pinned program gets (besides
// childPATH, LC_* and gitConfigEnv): no DYLD_*/LD_*, no GIT_*, no SSH_*,
// no proxy or editor settings of the caller (TASK-0337 review round 2).
var childEnvKeys = []string{"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "TERM", "GH_TOKEN", "GH_HOST", "GH_CONFIG_DIR"}

// childEnv is the allowlisted environment of the pinned programs with PATH
// fixed to childPATH.
func childEnv() []string {
	return childEnvFrom(os.Environ())
}

func childEnvFrom(environ []string) []string {
	env := []string{"PATH=" + childPATH}
	for _, e := range environ {
		k, _, ok := strings.Cut(e, "=")
		if ok && (slices.Contains(childEnvKeys, k) || strings.HasPrefix(k, "LC_")) {
			env = append(env, e)
		}
	}
	return append(env, gitConfigEnv...)
}

// gitConfigEnv makes git read only the repository's own configuration:
// no ~/.gitconfig, no $XDG_CONFIG_HOME/git/config and no system
// /etc/gitconfig, any of which could set aliases, hooks, a pager, an
// fsmonitor or a signature program (TASK-0341).
var gitConfigEnv = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}

// gitSafeArgs come before every git subcommand release starts: no
// fsmonitor hook and no signature check (and so no gpg.program) on log
// output it parses (TASK-0341).
var gitSafeArgs = []string{"-c", "core.fsmonitor=false", "-c", "log.showSignature=false"}

// checkLoaderEnv refuses dynamic-loader variables in sign's own
// environment: they would already have changed how this process or its
// children load code.
func checkLoaderEnv(environ []string) error {
	for _, e := range environ {
		k, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(k, "DYLD_") || strings.HasPrefix(k, "LD_") {
			return fmt.Errorf("sign: the environment sets %s: refusing (unset every DYLD_* and LD_* variable)", k)
		}
	}
	return nil
}

// defaultGit is the git sign starts: on macOS the Command Line Tools' git
// itself, not the /usr/bin/git shim, which runs the git of whatever
// developer directory xcode-select or DEVELOPER_DIR names.
func defaultGit() string {
	const clt = "/Library/Developer/CommandLineTools/usr/bin/git"
	if runtime.GOOS == "darwin" {
		return clt
	}
	return "git"
}

// xcrunShims are /usr/bin programs on macOS that only start the same tool
// of the active developer directory.
var xcrunShims = []string{"/usr/bin/git", "/usr/bin/xcrun", "/usr/bin/clang", "/usr/bin/cc", "/usr/bin/make"}

func isXcrunShim(p string) bool { return slices.Contains(xcrunShims, p) }
