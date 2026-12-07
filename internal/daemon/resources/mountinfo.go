package resources

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"
)

// Bounds of every proc, sysfs and cgroup read (§ Limits: each read ≤ 64 KiB;
// mountinfo is the exception with many mounts and gets 1 MiB, 10 000 lines).
const (
	MaxFileBytes      = 64 << 10
	MaxMountinfoBytes = 1 << 20
	MaxMountinfoLines = 10000
)

// ErrMalformed is returned for input that does not parse; callers report
// the value as unknown (S-07), never crash.
var ErrMalformed = errors.New("resources: malformed input")

// Mount is one /proc/<pid>/mountinfo entry.
type Mount struct {
	// Major and Minor are the device number of the filesystem (field 3,
	// "maj:min"); unlike Source, the kernel sets them, not the mounter.
	Major, Minor uint32
	// Root is the directory of the filesystem mounted at MountPoint (field
	// 4): "/" for a whole filesystem, a subdirectory for a bind mount.
	Root       string
	MountPoint string
	Options    string // per-mount options (field 6)
	FSType     string
	Source     string
	Super      string // super options
}

// ParseMountinfo parses mountinfo, bounded in bytes and lines. Octal escapes
// (\040 and friends) of paths are decoded.
func ParseMountinfo(r io.Reader) ([]Mount, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxMountinfoBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxMountinfoBytes {
		return nil, ErrMalformed
	}
	var out []Mount
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 0, 4096), MaxMountinfoBytes)
	lines := 0
	for s.Scan() {
		if lines++; lines > MaxMountinfoLines {
			return nil, ErrMalformed
		}
		fields := strings.Fields(s.Text())
		sep := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if len(fields) < 10 || sep < 0 || sep+2 >= len(fields) {
			return nil, ErrMalformed
		}
		major, minor, ok := parseDevice(fields[2])
		if !ok {
			return nil, ErrMalformed
		}
		m := Mount{Major: major, Minor: minor, Root: unescape(fields[3]), MountPoint: unescape(fields[4]), Options: fields[5], FSType: fields[sep+1], Source: unescape(fields[sep+2])}
		if sep+3 < len(fields) {
			m.Super = fields[sep+3]
		}
		if !strings.HasPrefix(m.MountPoint, "/") {
			return nil, ErrMalformed
		}
		out = append(out, m)
	}
	if s.Err() != nil {
		return nil, ErrMalformed
	}
	return out, nil
}

// parseDevice parses a "maj:min" device number.
func parseDevice(s string) (major, minor uint32, ok bool) {
	a, b, found := strings.Cut(s, ":")
	if !found {
		return 0, 0, false
	}
	ma, err := strconv.ParseUint(a, 10, 32)
	if err != nil {
		return 0, 0, false
	}
	mi, err := strconv.ParseUint(b, 10, 32)
	if err != nil {
		return 0, 0, false
	}
	return uint32(ma), uint32(mi), true
}

// unescape decodes the octal escapes the kernel writes in mountinfo paths.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// Top returns the topmost mount at path (the last one in mountinfo order).
func Top(mounts []Mount, path string) (Mount, bool) {
	var out Mount
	found := false
	for _, m := range mounts {
		if m.MountPoint == path {
			out, found = m, true
		}
	}
	return out, found
}

// HasOption reports whether a comma-separated option list holds opt.
func HasOption(options, opt string) bool {
	for _, o := range strings.Split(options, ",") {
		if o == opt {
			return true
		}
	}
	return false
}
