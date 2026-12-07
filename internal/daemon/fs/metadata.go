//go:build linux || darwin

package fs

import (
	iofs "io/fs"
	"time"

	"golang.org/x/sys/unix"
)

func checkNode(st unix.Stat_t, directoryOK bool) error {
	typeBits := st.Mode & unix.S_IFMT
	if typeBits == unix.S_IFLNK {
		return ErrSymlinkRefused
	}
	if typeBits != unix.S_IFREG && (!directoryOK || typeBits != unix.S_IFDIR) {
		return ErrNotRegular
	}
	if typeBits == unix.S_IFREG && st.Nlink != 1 {
		return ErrHardlinkRefused
	}
	return nil
}

// Stat metadata comes from a no-follow metadata operation, without opening a
// FIFO, socket or device for I/O. The snapshot owns no live file descriptor.
type nodeInfo struct {
	name string
	st   unix.Stat_t
}

func (i nodeInfo) Name() string       { return i.name }
func (i nodeInfo) Size() int64        { return i.st.Size }
func (i nodeInfo) IsDir() bool        { return i.st.Mode&unix.S_IFMT == unix.S_IFDIR }
func (i nodeInfo) ModTime() time.Time { return modificationTime(i.st) }
func (i nodeInfo) Sys() any           { return i.st }
func (i nodeInfo) Mode() iofs.FileMode {
	mode := iofs.FileMode(i.st.Mode & 0777)
	if i.st.Mode&04000 != 0 {
		mode |= iofs.ModeSetuid
	}
	if i.st.Mode&02000 != 0 {
		mode |= iofs.ModeSetgid
	}
	if i.st.Mode&01000 != 0 {
		mode |= iofs.ModeSticky
	}
	if i.IsDir() {
		mode |= iofs.ModeDir
	}
	return mode
}
