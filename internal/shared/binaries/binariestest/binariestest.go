// Package binariestest gives tests the pinned backup executables that
// `go run ./tools/binaries fetch` installs, in a form the production
// verifier accepts.
package binariestest

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/shared/binaries"
)

// Pinned returns the absolute path of a verified copy of the fetched
// executable name at path.
//
// binaries.Open trusts only an executable (and its directory) owned by root
// or the effective user. Root suites run with sudo from a checkout owned by
// the calling user (CI's runner account), so the fetched copy belongs to
// that user and root correctly refuses it. As the E2E harness does for
// halvod (TASK-0110), root then installs its own copy in a private
// directory and the same pin verification applies to that copy.
func Pinned(t testing.TB, name, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = binaries.Verify(name, abs); err == nil {
		return abs
	}
	if os.Geteuid() != 0 {
		t.Fatal("run go run ./tools/binaries fetch first:", err)
	}
	// t.TempDir is root's own 0700 directory, as the verifier requires.
	dst, err := copyExecutable(abs, t.TempDir(), name)
	if err != nil {
		t.Fatal("run go run ./tools/binaries fetch first:", err)
	}
	if err = binaries.Verify(name, dst); err != nil {
		t.Fatal("run go run ./tools/binaries fetch first:", err)
	}
	return dst
}

func copyExecutable(src, dir, name string) (path string, err error) {
	root, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	in, err := root.Open(filepath.Base(src))
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	out, err := os.CreateTemp(dir, ".copy-")
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()
	// The pinned executables are far below the verifier's 256 MiB hash bound.
	if _, err = io.Copy(out, io.LimitReader(in, 256<<20+1)); err != nil {
		return "", err
	}
	if err = out.Chmod(0o700); err != nil {
		return "", err
	}
	path = filepath.Join(dir, name)
	return path, os.Rename(out.Name(), path)
}
