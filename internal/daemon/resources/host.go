package resources

import (
	"encoding/json"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/internal/shared/strictjson"
)

// ReadBounded reads a proc, sysfs or cgroup file of at most MaxFileBytes; a
// longer file is malformed (S-07).
func ReadBounded(fsys iofs.FS, name string) ([]byte, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFileBytes {
		return nil, ErrMalformed
	}
	return b, nil
}

// --- Transparent huge pages (§ 13, D21).

// THP is the node's transparent huge page mode.
type THP int

// THP modes; THPUnknown for an unreadable or malformed value.
const (
	THPUnknown THP = iota
	THPAlways
	THPMadvise
	THPNever
)

// ParseTHP parses /sys/kernel/mm/transparent_hugepage/enabled
// ("always [madvise] never").
func ParseTHP(b []byte) THP {
	if len(b) > MaxFileBytes {
		return THPUnknown
	}
	selected := ""
	for _, f := range strings.Fields(string(b)) {
		if strings.HasPrefix(f, "[") && strings.HasSuffix(f, "]") {
			if selected != "" {
				return THPUnknown
			}
			selected = f[1 : len(f)-1]
		}
	}
	switch selected {
	case "always":
		return THPAlways
	case "madvise":
		return THPMadvise
	case "never":
		return THPNever
	}
	return THPUnknown
}

// --- CPU topology (§ 8).

// Core is one physical core: its index (0…n−1) and logical CPUs.
type Core struct {
	Index   uint32
	Logical []uint32
}

// Topology limits (§ Limits): ≤ 256 cores, ≤ 8 logical CPUs per core.
const (
	MaxCores       = 256
	MaxThreads     = 8
	maxLogicalCPUs = 4096
)

// ParseCPUList parses a kernel CPU list ("0-3,8,10-11"), bounded.
func ParseCPUList(s string) ([]uint32, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if len(s) > MaxFileBytes {
		return nil, ErrMalformed
	}
	var out []uint32
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.ParseUint(lo, 10, 32)
		if err != nil || a >= maxLogicalCPUs {
			return nil, ErrMalformed
		}
		b := a
		if isRange {
			b, err = strconv.ParseUint(hi, 10, 32)
			if err != nil || b < a || b >= maxLogicalCPUs {
				return nil, ErrMalformed
			}
		}
		for c := a; c <= b; c++ {
			if len(out) >= maxLogicalCPUs {
				return nil, ErrMalformed
			}
			out = append(out, uint32(c))
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// FormatCPUList renders a sorted CPU list in the kernel's range form.
func FormatCPUList(cpus []uint32) string {
	sorted := slices.Clone(cpus)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	var b strings.Builder
	for i := 0; i < len(sorted); {
		j := i
		for j+1 < len(sorted) && sorted[j+1] == sorted[j]+1 {
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatUint(uint64(sorted[i]), 10))
		if j > i {
			b.WriteByte('-')
			b.WriteString(strconv.FormatUint(uint64(sorted[j]), 10))
		}
		i = j + 1
	}
	return b.String()
}

// ReadTopology reads the online mask and every online CPU's
// physical_package_id and core_id below sysfs (devices/system/cpu), groups
// logical CPUs into physical cores ordered by (package, core ID) and numbers
// them 0…n−1. Any defect returns ErrMalformed (topology unknown).
func ReadTopology(sysfs iofs.FS) ([]Core, error) {
	online, err := ReadBounded(sysfs, "devices/system/cpu/online")
	if err != nil {
		return nil, ErrMalformed
	}
	cpus, err := ParseCPUList(string(online))
	if err != nil || len(cpus) == 0 {
		return nil, ErrMalformed
	}
	type key struct{ pkg, core uint64 }
	groups := map[key][]uint32{}
	for _, cpu := range cpus {
		dir := "devices/system/cpu/cpu" + strconv.FormatUint(uint64(cpu), 10) + "/topology/"
		pkg, err1 := readUint(sysfs, dir+"physical_package_id")
		core, err2 := readUint(sysfs, dir+"core_id")
		if err1 != nil || err2 != nil {
			return nil, ErrMalformed
		}
		k := key{pkg, core}
		groups[k] = append(groups[k], cpu)
	}
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		if a.pkg != b.pkg {
			return cmpUint(a.pkg, b.pkg)
		}
		return cmpUint(a.core, b.core)
	})
	if len(keys) > MaxCores {
		return nil, ErrMalformed
	}
	out := make([]Core, 0, len(keys))
	for i, k := range keys {
		logical := groups[k]
		if len(logical) > MaxThreads {
			return nil, ErrMalformed
		}
		slices.Sort(logical)
		out = append(out, Core{Index: uint32(i), Logical: logical})
	}
	return out, nil
}

func cmpUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func readUint(fsys iofs.FS, name string) (uint64, error) {
	b, err := ReadBounded(fsys, name)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 32)
	if err != nil {
		return 0, ErrMalformed
	}
	return v, nil
}

// --- cgroup v2 statistics (§ 12, D15, D19).

// CPUStat is cgroup v2 cpu.stat.
type CPUStat struct {
	UsageUsec, NrPeriods, NrThrottled, ThrottledUsec, NrBursts, BurstUsec uint64
}

// ParseCPUStat parses cpu.stat ("key value" lines); unknown keys are
// ignored, a malformed line or a missing usage_usec is malformed.
func ParseCPUStat(b []byte) (CPUStat, error) {
	var s CPUStat
	seen := false
	err := keyValues(b, func(k string, v uint64) {
		switch k {
		case "usage_usec":
			s.UsageUsec, seen = v, true
		case "nr_periods":
			s.NrPeriods = v
		case "nr_throttled":
			s.NrThrottled = v
		case "throttled_usec":
			s.ThrottledUsec = v
		case "nr_bursts":
			s.NrBursts = v
		case "burst_usec":
			s.BurstUsec = v
		}
	})
	if err != nil || !seen {
		return CPUStat{}, ErrMalformed
	}
	return s, nil
}

// MemoryEvents is cgroup v2 memory.events (the counters this daemon uses).
type MemoryEvents struct{ OOM, OOMKill uint64 }

// ParseMemoryEvents parses memory.events.
func ParseMemoryEvents(b []byte) (MemoryEvents, error) {
	var e MemoryEvents
	seen := false
	err := keyValues(b, func(k string, v uint64) {
		switch k {
		case "oom":
			e.OOM = v
		case "oom_kill":
			e.OOMKill, seen = v, true
		}
	})
	if err != nil || !seen {
		return MemoryEvents{}, ErrMalformed
	}
	return e, nil
}

// ParseMemoryStat returns inactive_file of memory.stat: the page cache of a
// cgroup that was not used for a while and that the kernel drops first when
// the memory runs short.
func ParseMemoryStat(b []byte) (inactiveFile uint64, err error) {
	seen := false
	err = keyValues(b, func(k string, v uint64) {
		if k == "inactive_file" {
			inactiveFile, seen = v, true
		}
	})
	if err != nil || !seen {
		return 0, ErrMalformed
	}
	return inactiveFile, nil
}

func keyValues(b []byte, fn func(string, uint64)) error {
	if len(b) > MaxFileBytes {
		return ErrMalformed
	}
	lines := 0
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" {
			continue
		}
		if lines++; lines > 256 {
			return ErrMalformed
		}
		k, v, ok := strings.Cut(line, " ")
		if !ok || k == "" {
			return ErrMalformed
		}
		n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return ErrMalformed
		}
		fn(k, n)
	}
	return nil
}

// ParseUintValue parses a single-number cgroup file (memory.current,
// cpu.weight, cpu.max.burst); "max" returns ok=false with no error.
func ParseUintValue(b []byte) (uint64, bool, error) {
	s := strings.TrimSpace(string(b))
	if len(b) > MaxFileBytes || s == "" {
		return 0, false, ErrMalformed
	}
	if s == "max" {
		return 0, false, nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, false, ErrMalformed
	}
	return v, true, nil
}

// CPUMax is cgroup v2 cpu.max ("<quota|max> <period>").
type CPUMax struct {
	Quota  int64 // −1 = max
	Period int64
}

// ParseCPUMax parses cpu.max.
func ParseCPUMax(b []byte) (CPUMax, error) {
	f := strings.Fields(string(b))
	if len(b) > MaxFileBytes || len(f) != 2 {
		return CPUMax{}, ErrMalformed
	}
	period, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil || period <= 0 || period > 1000000 {
		return CPUMax{}, ErrMalformed
	}
	if f[0] == "max" {
		return CPUMax{Quota: -1, Period: period}, nil
	}
	q, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil || q <= 0 {
		return CPUMax{}, ErrMalformed
	}
	return CPUMax{Quota: q, Period: period}, nil
}

// Pressure is the "some" line of a PSI file in permille of avg10/avg60.
type Pressure struct{ Avg10, Avg60 uint32 }

// ParsePSI parses /proc/pressure/cpu ("some avg10=1.23 avg60=… avg300=…
// total=…"); values are percentages 0–100 with two decimals.
func ParsePSI(b []byte) (Pressure, error) {
	if len(b) > MaxFileBytes {
		return Pressure{}, ErrMalformed
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "some" {
			continue
		}
		var p Pressure
		found := 0
		for _, f := range fields[1:] {
			k, v, ok := strings.Cut(f, "=")
			if !ok {
				return Pressure{}, ErrMalformed
			}
			if k != "avg10" && k != "avg60" {
				continue
			}
			x, err := strconv.ParseFloat(v, 64)
			if err != nil || x < 0 || x > 100 || x != x {
				return Pressure{}, ErrMalformed
			}
			permille := uint32(x*10 + 0.5)
			if k == "avg10" {
				p.Avg10 = permille
			} else {
				p.Avg60 = permille
			}
			found++
		}
		if found != 2 {
			return Pressure{}, ErrMalformed
		}
		return p, nil
	}
	return Pressure{}, ErrMalformed
}

// ParseMeminfo returns MemTotal and MemAvailable in bytes from
// /proc/meminfo.
func ParseMeminfo(b []byte) (total, available uint64, err error) {
	if len(b) > MaxFileBytes {
		return 0, 0, ErrMalformed
	}
	var seenT, seenA bool
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || (k != "MemTotal" && k != "MemAvailable") {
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
		if k == "MemTotal" {
			total, seenT = n<<10, true
		} else {
			available, seenA = n<<10, true
		}
	}
	if !seenT || !seenA {
		return 0, 0, ErrMalformed
	}
	return total, available, nil
}

// --- Container cgroup path (§ 7.2, S-12).

// CgroupRoot is the cgroup v2 mount every container cgroup must stay under.
const CgroupRoot = "/sys/fs/cgroup"

// ErrCgroupPath is a cgroup path outside CgroupRoot or not naming the
// container.
var ErrCgroupPath = errors.New("resources: container cgroup path refused")

// ContainerCgroup resolves the cgroup directory of a container's init
// process from /proc/<pid>/cgroup (the "0::<path>" line of cgroup v2). The
// path must stay under CgroupRoot after cleaning and its last component
// must name the full container ID; nothing panel- or tenant-controlled
// becomes a path (S-12).
func ContainerCgroup(procCgroup []byte, containerID string) (string, error) {
	if len(procCgroup) > MaxFileBytes || len(containerID) != 64 || strings.Trim(containerID, "0123456789abcdef") != "" {
		return "", ErrCgroupPath
	}
	for _, line := range strings.Split(string(procCgroup), "\n") {
		rel, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		if !strings.HasPrefix(rel, "/") || strings.Contains(rel, "\x00") {
			return "", ErrCgroupPath
		}
		full := filepath.Clean(filepath.Join(CgroupRoot, rel))
		if !strings.HasPrefix(full, CgroupRoot+"/") || !strings.Contains(filepath.Base(full), containerID) {
			return "", ErrCgroupPath
		}
		return full, nil
	}
	return "", ErrCgroupPath
}

// --- Docker host configuration (§ 5, D11).

// Userland is the effective userland-proxy setting.
type Userland int

// Userland proxy values.
const (
	UserlandUnknown Userland = iota
	UserlandEnabled
	UserlandDisabled
)

// MaxDaemonJSON bounds /etc/docker/daemon.json (§ Limits).
const MaxDaemonJSON = 1 << 20

// MaxDaemonJSONDepth bounds the nesting of daemon.json (§ Limits; Docker's
// own keys nest at most three levels).
const MaxDaemonJSONDepth = 32

// ParseDaemonJSON parses daemon.json strictly (strictjson: no duplicate key
// at any level, UTF-8, at most MaxDaemonJSON bytes and MaxDaemonJSONDepth
// levels); the raw top-level values are returned by key.
func ParseDaemonJSON(b []byte) (map[string]json.RawMessage, error) {
	dec, err := strictjson.NewDecoder(b, strictjson.Limits{MaxBytes: MaxDaemonJSON, MaxDepth: MaxDaemonJSONDepth})
	if err != nil {
		return nil, ErrMalformed
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, ErrMalformed
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, ErrMalformed
		}
		key, _ := tok.(string)
		if out[key], err = dec.Value(); err != nil {
			return nil, ErrMalformed
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, ErrMalformed
	}
	if dec.End() != nil {
		return nil, ErrMalformed
	}
	return out, nil
}

// MaxCmdline bounds a dockerd command line (§ 5).
const MaxCmdline = 4 << 10

// EffectiveUserlandProxy is § 5: the --userland-proxy option on dockerd's
// command line (NUL-separated /proc/<pid>/cmdline) wins over daemon.json;
// absent in both → enabled; an unreadable or malformed source → unknown.
// cmdline nil means no dockerd process was found (unknown); daemonJSON nil
// means the file does not exist.
func EffectiveUserlandProxy(cmdline []byte, daemonJSON []byte, daemonJSONErr error) Userland {
	if cmdline == nil || len(cmdline) > MaxCmdline {
		return UserlandUnknown
	}
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	for i, a := range args {
		v, ok := strings.CutPrefix(a, "--userland-proxy")
		if !ok {
			continue
		}
		switch v {
		case "":
			if i+1 < len(args) && (args[i+1] == "true" || args[i+1] == "false") {
				return boolProxy(args[i+1] == "true")
			}
			return UserlandEnabled // a bare boolean flag
		case "=true":
			return UserlandEnabled
		case "=false":
			return UserlandDisabled
		}
		return UserlandUnknown
	}
	if daemonJSONErr != nil {
		if errors.Is(daemonJSONErr, os.ErrNotExist) {
			return UserlandEnabled
		}
		return UserlandUnknown
	}
	if daemonJSON == nil {
		return UserlandEnabled
	}
	keys, err := ParseDaemonJSON(daemonJSON)
	if err != nil {
		return UserlandUnknown
	}
	raw, ok := keys["userland-proxy"]
	if !ok {
		return UserlandEnabled
	}
	var v bool
	if json.Unmarshal(raw, &v) != nil {
		return UserlandUnknown
	}
	return boolProxy(v)
}

func boolProxy(enabled bool) Userland {
	if enabled {
		return UserlandEnabled
	}
	return UserlandDisabled
}
