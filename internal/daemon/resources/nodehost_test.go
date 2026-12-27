package resources

import (
	"errors"
	"strings"
	"testing"
)

// Task: TASK-0580 AC-01
func TestParseLoadavg(t *testing.T) {
	for in, want := range map[string][3]uint32{
		"0.20 0.18 0.12 1/80 11206\n":     {200, 180, 120},
		"12.05 3.50 0.00 4/1024 99\n":     {12050, 3500, 0},
		"1.5 2.125 4194304.99 1/1 1":      {1500, 2125, 4194304990},
		"0.00 0.01 0.05 2/3 4 trailing\n": {0, 10, 50},
	} {
		got, err := ParseLoadavg([]byte(in))
		if err != nil || got != want {
			t.Errorf("%q = %v, %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "0.20 0.18", "a.20 0.18 0.12", "0.2x 0.18 0.12", "-1.00 0.18 0.12", "1 2 3", "0. 0.1 0.1", "0.1234 0.1 0.1",
		"0.10 0.10 4194305.00", "0.10 99999999999.00 0.10", strings.Repeat(" ", MaxFileBytes) + "0.1 0.1 0.1",
	} {
		if got, err := ParseLoadavg([]byte(in)); !errors.Is(err, ErrMalformed) || got != [3]uint32{} {
			t.Errorf("%.40q = %v, %v, want malformed", in, got, err)
		}
	}
}

// Task: TASK-0580 AC-01
func TestParseSwap(t *testing.T) {
	for in, want := range map[string][2]uint64{
		"MemTotal: 5 kB\nSwapCached: 9 kB\nSwapTotal:       2097148 kB\nSwapFree:        1048572 kB\n": {2097148 << 10, 1048576 << 10},
		"SwapTotal: 0 kB\nSwapFree: 0 kB\n": {0, 0},
	} {
		total, used, err := ParseSwap([]byte(in))
		if err != nil || total != want[0] || used != want[1] {
			t.Errorf("%q = %d, %d, %v, want %v", in, total, used, err, want)
		}
	}
	for _, in := range []string{
		"", "SwapTotal: 5 kB\n", "SwapFree: 5 kB\n", "SwapTotal: 5\nSwapFree: 1\n", "SwapTotal: 5 MB\nSwapFree: 1 MB\n",
		"SwapTotal: 5 kB\nSwapFree: 6 kB\n", "SwapTotal: x kB\nSwapFree: 0 kB\n", "SwapTotal: 99999999999999999 kB\nSwapFree: 0 kB\n",
		strings.Repeat("\n", MaxFileBytes) + "SwapTotal: 5 kB\nSwapFree: 1 kB\n",
	} {
		if total, used, err := ParseSwap([]byte(in)); !errors.Is(err, ErrMalformed) || total != 0 || used != 0 {
			t.Errorf("%.40q = %d, %d, %v, want malformed", in, total, used, err)
		}
	}
}

// Task: TASK-0580 AC-01
func TestMountOf(t *testing.T) {
	mounts := []Mount{{MountPoint: "/", Source: "root"}, {MountPoint: "/srv", Source: "old"}, {MountPoint: "/srv/halvo", Source: "data"}, {MountPoint: "/srv", Source: "new"}}
	for path, want := range map[string]string{"/": "root", "/var/lib": "root", "/srvx": "root", "/srv": "new", "/srv/other": "new", "/srv/halvo": "data", "/srv/halvo/servers": "data"} {
		if got, ok := MountOf(mounts, path); !ok || got.Source != want {
			t.Errorf("%s is on %q (%t), want %q", path, got.Source, ok, want)
		}
	}
	if m, ok := MountOf([]Mount{{MountPoint: "/srv"}}, "/var"); ok {
		t.Errorf("a path outside every mount is on %v", m)
	}
}
