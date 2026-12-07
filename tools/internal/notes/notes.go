// Package notes resolves the repository's internal notes for the repo tools
// (TASK-0324).
//
// The public repository does not carry the private files (task files, specs,
// release evidence, the Jonas release checklist and the other entries of
// scripts/split/private-paths.txt). They live in a separate repository that
// is cloned into ./internal-notes (or $HALVO_INTERNAL_DIR) with the same
// paths. A tool that reads a private path resolves it at the repository root
// first, then under the internal-notes directory.
//
// When neither exists the checks fail closed (TASK-0335): a scratch tree or a
// pull request that deletes the task directory must not turn the scope check green. Only
// the public export runs in public mode, and it says so explicitly: the
// committed marker file PublicMarker at the repository root, which
// scripts/split/export.sh creates in the public tree and nothing else does.
// There Missing prints Skipped's line and the check exits 0.
package notes

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// EnvDir names the internal-notes directory; relative values are relative
// to the repository root.
const EnvDir = "HALVO_INTERNAL_DIR"

// DefaultDir is the internal-notes directory when EnvDir is unset.
const DefaultDir = "internal-notes"

// Dir returns the internal-notes directory for a repository root: EnvDir
// when set (relative values joined to root), else root/DefaultDir.
func Dir(root string) string {
	d := os.Getenv(EnvDir)
	if d == "" {
		d = DefaultDir
	}
	if filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	return filepath.Join(root, d)
}

// Resolve finds the private path rel (slash-separated, relative to the
// repository root). It returns a path relative to root, so callers keep
// joining it with root: rel itself when root/rel exists, else the path of
// rel inside the internal-notes directory when that exists. ok is false
// when neither exists (public mode).
func Resolve(root, rel string) (path string, ok bool) {
	rel = filepath.FromSlash(rel)
	if exists(filepath.Join(root, rel)) {
		return rel, true
	}
	dir := Dir(root)
	if !exists(filepath.Join(dir, rel)) {
		return "", false
	}
	p, err := relTo(root, filepath.Join(dir, rel))
	if err != nil {
		return "", false
	}
	return p, true
}

// WriteDir returns where a tool writes the private directory rel (release
// evidence), relative to root: rel when root/rel exists, else rel inside the
// internal-notes directory when that directory exists (rel is created
// there). ok is false in public mode.
func WriteDir(root, rel string) (path string, ok bool) {
	rel = filepath.FromSlash(rel)
	if exists(filepath.Join(root, rel)) {
		return rel, true
	}
	if !Present(root) {
		return "", false
	}
	p, err := relTo(root, filepath.Join(Dir(root), rel))
	if err != nil {
		return "", false
	}
	return p, true
}

// Present reports whether the internal-notes directory exists.
func Present(root string) bool {
	info, err := os.Stat(Dir(root))
	return err == nil && info.IsDir()
}

// PublicMarker is the file at the repository root that marks the public
// export (scripts/split/export.sh). The private repository never carries it.
const PublicMarker = ".halvo-public"

// Public reports whether root is the public export: PublicMarker exists as a
// regular file (not a directory or a symbolic link).
func Public(root string) bool {
	info, err := os.Lstat(filepath.Join(root, PublicMarker))
	return err == nil && info.Mode().IsRegular()
}

// Missing handles a check whose internal notes are absent and returns its
// exit status: in the public export (Public) it prints Skipped's line and
// returns 0; anywhere else it prints why the check cannot run to stderr and
// returns 1, so a tree without the notes never passes silently.
func Missing(stdout, stderr io.Writer, root, check string) int {
	if Public(root) {
		Skipped(stdout, check)
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "internal notes not present and %s is not the public export (no %s): %s cannot run; "+
		"clone halvo-internal into ./%s or set %s\n", displayRoot(root), PublicMarker, check, DefaultDir, EnvDir)
	return 1
}

func displayRoot(root string) string {
	if root == "." || root == "" {
		return "this tree"
	}
	return root
}

// Skipped prints the one public-mode line for check.
func Skipped(w io.Writer, check string) {
	_, _ = fmt.Fprintf(w, "internal notes not present: %s skipped\n", check)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

// relTo returns target relative to root, for both relative and absolute
// arguments, so filepath.Join(root, result) names target again.
func relTo(root, target string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	return filepath.Rel(absRoot, absTarget)
}
