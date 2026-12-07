package resources

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// IO weight probe of SPEC-0014 D23, D49: io_weight is applied only when the
// data device's block queue uses BFQ (weight through io.bfq.weight) or when
// iocost is enabled for it (io.cost.qos has enable=1 for its MAJ:MIN;
// weight through io.weight). Otherwise the node reports
// io_weight_supported = false and every server's io_weight is ignored.
const (
	IOWeightBFQ    = "bfq"
	IOWeightIOCost = "iocost"
)

// IOWeight bounds of ServerSpec.io_weight (0 reads as the default).
const (
	MinIOWeight     = 10
	MaxIOWeight     = 1000
	DefaultIOWeight = 500
)

// EffectiveIOWeight is the io_weight a spec asks for: 0 reads as 500.
func EffectiveIOWeight(w uint32) uint32 {
	if w == 0 {
		return DefaultIOWeight
	}
	return w
}

// IOWeightProbe is the probe result for one data device.
type IOWeightProbe struct {
	Supported bool
	// Mode is IOWeightBFQ or IOWeightIOCost when supported.
	Mode string
	// Device is the whole disk's MAJ:MIN ("" when no block device).
	Device string
	// Detail says why it is not supported (doctor, log).
	Detail string
}

// ProbeIOWeight probes the block device major:minor (the st_dev of the data
// directory) with the sysfs root sys ("/sys") and the cgroup v2 root cgroup
// ("/sys/fs/cgroup"). A partition is probed on its disk (the queue and the
// iocost configuration belong to the disk). It only reads.
func ProbeIOWeight(sys, cgroup string, major, minor uint32) IOWeightProbe {
	if major == 0 {
		return IOWeightProbe{Detail: "the data directory is not on a block device"}
	}
	dev := strconv.FormatUint(uint64(major), 10) + ":" + strconv.FormatUint(uint64(minor), 10)
	dir, err := filepath.EvalSymlinks(filepath.Join(sys, "dev", "block", dev))
	if err != nil {
		return IOWeightProbe{Detail: "block device " + dev + " not found in sysfs"}
	}
	if _, err = os.Stat(filepath.Join(dir, "partition")); err == nil {
		dir = filepath.Dir(dir)
		if b, err := readSmall(filepath.Join(dir, "dev")); err == nil {
			dev = strings.TrimSpace(string(b))
		}
	}
	probe := IOWeightProbe{Device: dev}
	scheduler := "unknown"
	if b, err := readSmall(filepath.Join(dir, "queue", "scheduler")); err == nil {
		scheduler = activeScheduler(string(b))
	}
	if scheduler == IOWeightBFQ {
		probe.Supported, probe.Mode = true, IOWeightBFQ
		return probe
	}
	if b, err := readSmall(filepath.Join(cgroup, "io.cost.qos")); err == nil && iocostEnabled(b, dev) {
		probe.Supported, probe.Mode = true, IOWeightIOCost
		return probe
	}
	probe.Detail = "device " + dev + " uses the " + scheduler + " scheduler and iocost is not enabled for it"
	return probe
}

// activeScheduler is the bracketed entry of queue/scheduler ("none" when
// the queue has no choice).
func activeScheduler(s string) string {
	for _, f := range strings.Fields(s) {
		if strings.HasPrefix(f, "[") && strings.HasSuffix(f, "]") {
			return strings.Trim(f, "[]")
		}
	}
	if f := strings.Fields(s); len(f) == 1 {
		return f[0]
	}
	return "unknown"
}

// iocostEnabled reports whether io.cost.qos enables iocost for dev.
func iocostEnabled(b []byte, dev string) bool {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || f[0] != dev {
			continue
		}
		for _, kv := range f[1:] {
			if kv == "enable=1" {
				return true
			}
		}
	}
	return false
}

// readSmall reads a sysfs or cgroup file of at most 64 KiB.
func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // fixed sysfs and cgroup paths built from a device number
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b := make([]byte, 64<<10+1)
	n, err := f.Read(b)
	if err != nil && n == 0 {
		return nil, err
	}
	if n > 64<<10 {
		return nil, errors.New("resources: oversized sysfs file")
	}
	return b[:n], nil
}
