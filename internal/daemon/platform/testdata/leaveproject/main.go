//go:build linux

// Command leaveproject is what a server could try against its disk limit, see
// TestAttackRealRootlessQuota: it takes a file out of the project of its
// directory and then writes more than the limit. test/install/rootless.sh
// builds it, and it exits with 1 when one of the two works.
package main

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

const file = "/mnt/server/attack"

func main() {
	if err := attack(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Println("attack ran")
}

func attack() (err error) {
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close(), os.Remove(file)) }()
	// struct fsxattr and its two calls, see linux/fs.h.
	const fsGetXattr, fsSetXattr = 0x801c581f, 0x401c5820
	var attr struct {
		Xflags, Extsize, Nextents, Projid, Cowextsize uint32
		_                                             [8]byte
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fsGetXattr, uintptr(unsafe.Pointer(&attr))); errno != 0 {
		return errno
	}
	if attr.Projid == 0 {
		return errors.New("the file is in no project")
	}
	attr.Projid = 0
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fsSetXattr, uintptr(unsafe.Pointer(&attr))); errno == 0 {
		return errors.New("a container took its file out of the project")
	}
	block, written, werr := make([]byte, 1<<20), 0, error(nil)
	for ; written < 32 && werr == nil; written++ {
		_, werr = f.Write(block)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if !errors.Is(werr, unix.EDQUOT) && !errors.Is(werr, unix.ENOSPC) || written > 9 {
		return fmt.Errorf("%d MiB written past a limit of 8: %w", written, werr)
	}
	return nil
}
