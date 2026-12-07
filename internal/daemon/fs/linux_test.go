//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLinuxOpenat2NoFallback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux openat2; macOS tests use the no-follow openat development backend")
	}
	r, _ := fixture(t, Config{})
	// An absolute path must be refused by the kernel resolver, independently
	// of the operation layer's lexical validation.
	f, err := openAt(int(r.dir.Fd()), "/etc/passwd", unix.O_RDONLY, 0)
	if f != nil {
		_ = f.Close()
		t.Fatal("kernel resolver accepted absolute path")
	}
	if !errors.Is(err, unix.EXDEV) {
		t.Fatal(err)
	}
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
