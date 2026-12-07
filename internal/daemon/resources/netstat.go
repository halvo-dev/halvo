package resources

import (
	"strconv"
	"strings"
)

// NetCounters are cumulative bytes of a network namespace.
type NetCounters struct {
	RxBytes, TxBytes uint64
}

// MaxNetInterfaces bounds the interfaces summed from one net/dev file.
const MaxNetInterfaces = 256

// ParseNetDev sums the receive and transmit bytes of every interface but lo
// in a /proc/<pid>/net/dev file (SPEC-0014 D22, D57): two header lines,
// then "<iface>: rx_bytes … (8 receive fields) tx_bytes …".
func ParseNetDev(b []byte) (NetCounters, error) {
	if len(b) > MaxFileBytes {
		return NetCounters{}, ErrMalformed
	}
	var out NetCounters
	lines := strings.Split(string(b), "\n")
	if len(lines) < 2 || !strings.Contains(lines[0], "|") || !strings.Contains(lines[1], "|") {
		return NetCounters{}, ErrMalformed
	}
	n := 0
	for _, line := range lines[2:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			return NetCounters{}, ErrMalformed
		}
		f := strings.Fields(rest)
		if len(f) < 16 {
			return NetCounters{}, ErrMalformed
		}
		if n++; n > MaxNetInterfaces {
			return NetCounters{}, ErrMalformed
		}
		rx, e1 := strconv.ParseUint(f[0], 10, 64)
		tx, e2 := strconv.ParseUint(f[8], 10, 64)
		if e1 != nil || e2 != nil {
			return NetCounters{}, ErrMalformed
		}
		if strings.TrimSpace(name) == "lo" {
			continue
		}
		out.RxBytes += rx
		out.TxBytes += tx
	}
	return out, nil
}

// NodeCPU is one /proc/stat reading of the whole node.
type NodeCPU struct {
	Busy, Total uint64
	CPUs        uint32
}

// ParseProcStat reads the aggregate "cpu" line (busy = all but idle and
// iowait) and counts the cpuN lines of /proc/stat.
func ParseProcStat(b []byte) (NodeCPU, error) {
	if len(b) > MaxFileBytes {
		return NodeCPU{}, ErrMalformed
	}
	var out NodeCPU
	seen := false
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		if f[0] != "cpu" {
			if _, err := strconv.ParseUint(f[0][3:], 10, 16); err == nil {
				out.CPUs++
			}
			continue
		}
		if len(f) < 5 || seen {
			return NodeCPU{}, ErrMalformed
		}
		seen = true
		// guest and guest_nice are already part of user and nice.
		for i, v := range f[1:min(len(f), 9)] {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return NodeCPU{}, ErrMalformed
			}
			out.Total += n
			if i != 3 && i != 4 { // idle, iowait
				out.Busy += n
			}
		}
	}
	if !seen || out.CPUs == 0 {
		return NodeCPU{}, ErrMalformed
	}
	return out, nil
}

// NodeCPUPermille is the node's CPU usage between two readings, 1000 = one
// core (busy share of all CPU time × the number of CPUs); 0 when no time
// passed or a counter went backwards.
func NodeCPUPermille(first, last NodeCPU) uint32 {
	if last.Total <= first.Total || last.Busy < first.Busy {
		return 0
	}
	busy, total := last.Busy-first.Busy, last.Total-first.Total
	return uint32(min(busy*1000*uint64(last.CPUs)/total, 1<<31))
}
