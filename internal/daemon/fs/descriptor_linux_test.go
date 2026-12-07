//go:build linux

package fs

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDupDataDirIsPathOnly(t *testing.T) {
	r, _ := fixture(t, Config{})
	f, err := r.DupDataDir(t.Context())
	must(t, err)
	defer func() { _ = f.Close() }()
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	must(t, err)
	if flags&unix.O_PATH == 0 || flags&unix.O_DIRECTORY == 0 {
		t.Fatal("not a path-only directory", flags)
	}
	_, err = unix.Read(int(f.Fd()), make([]byte, 1))
	if !errors.Is(err, unix.EBADF) {
		t.Fatal("O_PATH read", err)
	}
}
