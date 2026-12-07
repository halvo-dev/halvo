//go:build linux

// Command handleprobe is the static T-C06 probe of TestRootFixupSeccomp. It
// runs inside a task container with the volume at /mnt/server.
//
//	handleprobe blocked        exit 0 iff name_to_handle_at, open_by_handle_at
//	                           and socket (AF_ALG, AF_UNIX) all fail with EPERM
//	handleprobe control [open] exit 0 iff name_to_handle_at works (and, with
//	                           open, open_by_handle_at opens the handle)
//
// A failing exit code is a bitmask: 1 name_to_handle_at, 2 open_by_handle_at,
// 4 socket, 8 setup, 16 usage.
package main

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

const target = "/mnt/server"

func main() {
	if len(os.Args) < 2 {
		os.Exit(16)
	}
	mountFD, err := unix.Open(target, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		fmt.Println("open", target, err)
		os.Exit(8)
	}
	code := 0
	handle, _, nameErr := unix.NameToHandleAt(unix.AT_FDCWD, target, 0)
	fmt.Println("name_to_handle_at:", errText(nameErr))
	switch os.Args[1] {
	case "blocked":
		if !errors.Is(nameErr, unix.EPERM) {
			code |= 1
		}
		// The shocker handle: FILEID_INO32_GEN of inode 2. Seccomp
		// refuses the call before the kernel reads it.
		fd, openErr := unix.OpenByHandleAt(mountFD, unix.NewFileHandle(1, []byte{2, 0, 0, 0, 0, 0, 0, 0}), unix.O_RDONLY)
		fmt.Println("open_by_handle_at:", errText(openErr))
		if openErr == nil {
			_ = unix.Close(fd)
		}
		if !errors.Is(openErr, unix.EPERM) {
			code |= 2
		}
		for _, family := range []int{unix.AF_ALG, unix.AF_UNIX} {
			fd, sockErr := unix.Socket(family, unix.SOCK_SEQPACKET, 0)
			fmt.Println("socket", family, errText(sockErr))
			if sockErr == nil {
				_ = unix.Close(fd)
			}
			if !errors.Is(sockErr, unix.EPERM) {
				code |= 4
			}
		}
	case "control":
		if nameErr != nil {
			code |= 1
		} else if len(os.Args) > 2 && os.Args[2] == "open" {
			fd, openErr := unix.OpenByHandleAt(mountFD, handle, unix.O_RDONLY)
			fmt.Println("open_by_handle_at:", errText(openErr))
			if openErr != nil {
				code |= 2
			} else {
				_ = unix.Close(fd)
			}
		}
	default:
		code = 16
	}
	os.Exit(code)
}

func errText(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}
