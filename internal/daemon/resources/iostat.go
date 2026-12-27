package resources

import (
	"strconv"
	"strings"
)

// IOCounters are cumulative bytes a cgroup read from and wrote to block
// devices.
type IOCounters struct {
	ReadBytes, WriteBytes uint64
}

// ParseIOStat sums rbytes and wbytes of every device in an io.stat file
// (SPEC-0017 D7): "8:0 rbytes=1 wbytes=2 rios=3 …" per device. Some kernels
// print an idle device as its bare number without a line break, so the file is
// read word by word. An empty file is a cgroup without any I/O.
func ParseIOStat(b []byte) (IOCounters, error) {
	if len(b) > MaxFileBytes {
		return IOCounters{}, ErrMalformed
	}
	var out IOCounters
	for word := range strings.FieldsSeq(string(b)) {
		var sum *uint64
		key, value, _ := strings.Cut(word, "=")
		switch key {
		case "rbytes":
			sum = &out.ReadBytes
		case "wbytes":
			sum = &out.WriteBytes
		default:
			continue
		}
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil || *sum+n < n {
			return IOCounters{}, ErrMalformed
		}
		*sum += n
	}
	return out, nil
}
