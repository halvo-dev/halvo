package resources

import (
	"strconv"
	"strings"
)

// maxLoad bounds a load average: the kernel counts tasks, and a system has at
// most 4 194 304 of them (PID_MAX_LIMIT). In permille it still fits a uint32.
const maxLoad = 4 << 20

// ParseLoadavg returns the 1, 5 and 15 minute load averages of /proc/loadavg
// in permille (1000 = load 1.0).
func ParseLoadavg(b []byte) (load [3]uint32, err error) {
	if len(b) > MaxFileBytes {
		return load, ErrMalformed
	}
	fields := strings.Fields(string(b))
	if len(fields) < len(load) {
		return load, ErrMalformed
	}
	for i := range load {
		v, ok := permille(fields[i])
		if !ok {
			return [3]uint32{}, ErrMalformed
		}
		load[i] = v
	}
	return load, nil
}

// permille parses the kernel's "<n>.<two digits>"; one to three decimals pass.
func permille(s string) (uint32, bool) {
	whole, frac, ok := strings.Cut(s, ".")
	if !ok || len(frac) < 1 || len(frac) > 3 {
		return 0, false
	}
	n, err := strconv.ParseUint(whole, 10, 32)
	if err != nil || n > maxLoad {
		return 0, false
	}
	f, err := strconv.ParseUint((frac + "00")[:3], 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(n*1000 + f), true //nolint:gosec // at most maxLoad*1000 + 999
}

// ParseSwap returns the total and the used swap in bytes from /proc/meminfo;
// a total of 0 is a node without swap.
func ParseSwap(b []byte) (total, used uint64, err error) {
	if len(b) > MaxFileBytes {
		return 0, 0, ErrMalformed
	}
	var free uint64
	var seenT, seenF bool
	for line := range strings.SplitSeq(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || (k != "SwapTotal" && k != "SwapFree") {
			continue
		}
		f := strings.Fields(v)
		if len(f) != 2 || f[1] != "kB" {
			return 0, 0, ErrMalformed
		}
		n, e := strconv.ParseUint(f[0], 10, 64)
		if e != nil || n > 1<<44 {
			return 0, 0, ErrMalformed
		}
		if k == "SwapTotal" {
			total, seenT = n<<10, true
		} else {
			free, seenF = n<<10, true
		}
	}
	if !seenT || !seenF || free > total {
		return 0, 0, ErrMalformed
	}
	return total, total - free, nil
}

// MountOf returns the mount that holds the absolute, resolved path: the one
// with the longest mount point above it, and the topmost of several there.
func MountOf(mounts []Mount, path string) (Mount, bool) {
	var best Mount
	found := false
	for _, m := range mounts {
		if path != m.MountPoint && !strings.HasPrefix(path, strings.TrimSuffix(m.MountPoint, "/")+"/") {
			continue
		}
		if !found || len(m.MountPoint) >= len(best.MountPoint) {
			best, found = m, true
		}
	}
	return best, found
}
