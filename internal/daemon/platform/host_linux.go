//go:build linux

package platform

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// CheckHost runs the host checks that do not stop the daemon: root and nft
// (SPEC-0002 D14). SPEC-0004 D10 removed the loop-device, discard, mkfs and
// --volume-dir checks with the loop volumes; the storage facts are the
// doctor checks (§ 13). Each failure is logged with its fix.
func CheckHost(_ context.Context, logger *slog.Logger) HostReport {
	_, nftErr := exec.LookPath("nft")
	checks := []hostCheck{
		{os.Geteuid() == 0, "halvod runs as root", "run halvod as root (the one-command installer sets up the service)"},
		{nftErr == nil, "nftables (nft)", "install nftables"},
	}
	logChecks(logger, checks)
	return HostReport{NFT: nftErr == nil}
}

// useOf asks the file system below dir. It blocks as long as the file system
// does (NFS), so the caller runs it in its own goroutine.
func useOf(dir string) (directoryUse, error) {
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return directoryUse{}, err
	}
	use, err := usedBlocks(path)
	use.path = path
	return use, err
}

// useOnHost is useOf in the Docker image, where root is the root directory of the
// host. A directory that the container does not have from the host is none of the
// node's: its file system is the one of the container.
func useOnHost(root string) func(dir string) (directoryUse, error) {
	return func(dir string) (directoryUse, error) {
		path, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return directoryUse{}, err
		}
		if path != "/" {
			here, err := os.Stat(path)
			if err != nil {
				return directoryUse{}, err
			}
			there, err := os.Stat(root + path)
			if err != nil {
				return directoryUse{}, err
			}
			if !os.SameFile(here, there) {
				return directoryUse{}, errors.New("disk: not a directory of the host")
			}
		}
		use, err := usedBlocks(root + path)
		use.path = path
		return use, err
	}
}

// usedBlocks is the size and the use of the file system below path.
func usedBlocks(path string) (directoryUse, error) {
	var st unix.Statfs_t
	var err error
	for {
		if err = unix.Statfs(path, &st); !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		return directoryUse{}, err
	}
	// The counts are in fragments; an old file system reports no size for them.
	size := st.Frsize
	if size == 0 {
		size = st.Bsize
	}
	total, used, ok := blockUse(st.Blocks, st.Bfree, uint64(max(size, 0)))
	if !ok {
		return directoryUse{}, errors.New("disk: file system without usable block counts")
	}
	return directoryUse{total: total, used: used}, nil
}
