package platform

import "golang.org/x/sys/unix"

// blockDevice is the major:minor of the filesystem that holds dir.
func blockDevice(dir string) (major, minor uint32, ok bool) {
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		return 0, 0, false
	}
	return unix.Major(st.Dev), unix.Minor(st.Dev), true
}
