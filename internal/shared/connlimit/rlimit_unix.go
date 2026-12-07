//go:build unix

package connlimit

import "golang.org/x/sys/unix"

// RaiseNoFile raises the RLIMIT_NOFILE soft limit to the hard limit and
// returns the soft limit in force afterwards (SPEC-0014 D3). A refused
// raise (macOS caps an unlimited hard limit at OPEN_MAX) keeps the current
// soft limit; the caps follow what is in force.
func RaiseNoFile() (uint64, error) {
	var r unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &r); err != nil {
		return 0, err
	}
	if r.Cur < r.Max {
		raised := unix.Rlimit{Cur: r.Max, Max: r.Max}
		_ = unix.Setrlimit(unix.RLIMIT_NOFILE, &raised)
		if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &r); err != nil {
			return 0, err
		}
	}
	return uint64(r.Cur), nil //nolint:unconvert // int64 on some platforms
}
