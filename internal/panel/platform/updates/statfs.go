package updates

import "golang.org/x/sys/unix"

// statfsFree returns the bytes available to unprivileged users at path.
func statfsFree(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil //nolint:gosec,unconvert,nolintlint // block counts and sizes are non-negative; types differ per OS
}
