package envfile

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// aclXattr holds a file's extended POSIX access ACL; Linux stores none for
// an ACL the mode bits express.
const aclXattr = "system.posix_acl_access"

func noACL(err error) bool {
	return errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP)
}

// fileHasACL reports an access ACL on the opened file (no TOCTOU).
func fileHasACL(f *os.File) (bool, error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	var size int
	var xerr error
	if err = raw.Control(func(fd uintptr) { size, xerr = unix.Fgetxattr(int(fd), aclXattr, nil) }); err != nil { //nolint:gosec,nolintlint // fd fits int
		return false, err
	}
	if xerr != nil {
		if noACL(xerr) {
			return false, nil
		}
		return false, xerr
	}
	return size > 0, nil
}

// dirHasACL reports an access ACL on a directory (already resolved, so no
// symlink).
func dirHasACL(dir string) (bool, error) {
	size, err := unix.Lgetxattr(dir, aclXattr, nil)
	if err != nil {
		if noACL(err) {
			return false, nil
		}
		return false, err
	}
	return size > 0, nil
}
