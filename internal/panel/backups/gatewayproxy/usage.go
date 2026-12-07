package gatewayproxy

import (
	"errors"
	"math"

	"golang.org/x/sys/unix"
)

func (p *Proxy) freeBytes() (int64, error) {
	if p.cfg.FreeBytes != nil {
		return p.cfg.FreeBytes()
	}
	var st unix.Statfs_t
	if err := unix.Statfs(p.budgets.DiskRoot, &st); err != nil {
		return 0, err
	}
	if st.Bsize < 1 || uint64(st.Bsize) > math.MaxInt64 || st.Bavail > math.MaxInt64/uint64(st.Bsize) {
		return 0, errors.New("gatewayproxy: invalid filesystem capacity")
	}
	return int64(st.Bavail * uint64(st.Bsize)), nil //nolint:gosec // overflow checked above
}
