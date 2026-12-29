package infra

import (
	"slices"
	"strings"
	"testing"
)

// SPEC-0011 D32, D47(5) (TASK-0106 AC-3): the path rules the panel
// enforces itself; the daemon re-validates (D16).
func TestMountPathRules(t *testing.T) {
	seg255 := strings.Repeat("a", 255)
	for _, c := range []struct {
		path           string
		source, target bool
	}{
		{"/mnt/data", true, true},
		{"/mnt/a/b/c", true, true},
		{"/mnt/.cache", true, true},
		{"/mnt/café", true, true},
		{"/mnt/shared data", true, true},
		{"/mnt/...", true, true},
		{"/mnt/..x", true, true},
		{"/mnt/" + seg255, true, true},
		{"/mnt/" + strings.Repeat("a", 128) + "/" + strings.Repeat("b", 128), true, true},
		{"/mnt/" + strings.Repeat("é", 127), true, true}, // 254 bytes
		{"/srv/halvo/mounts/maps", true, true},
		{"/etc", true, false},                // only stored; the daemon refuses forbidden roots (D16, D33)
		{"/home/container/data", true, true}, // the node decides (NodeConsent)
		{"/tmp/x", true, false},
		{"/mnt", true, true},
		{"/mnt/", false, false},
		{"/", false, false},
		{"", false, false},
		{"mnt/data", false, false},
		{"/mnt//data", false, false},
		{"/mnt/data/", false, false},
		{"/mnt/./data", false, false},
		{"/mnt/../etc", false, false},
		{"/mnt/data/..", false, false},
		{"/mnt/" + seg255 + "a", false, false},
		{"/mnt/" + strings.Repeat("é", 128), false, false}, // 256 bytes in one segment
		{"/mnt/a\x00b", false, false},
		{"/mnt/a\nb", false, false},
		{"/mnt/a\x7fb", false, false},
		{"/mnt/a\u0085b", false, false},
		{"/mnt/a\u009fb", false, false},
		{"/mnt/a\xffb", false, false},                                             // not UTF-8
		{"/mnt" + strings.Repeat("/"+strings.Repeat("a", 200), 21), false, false}, // > 4096 bytes
	} {
		if got := ValidMountSourcePath(c.path); got != c.source {
			t.Errorf("source %q: %v, want %v", c.path, got, c.source)
		}
		if got := ValidMountTargetPath(c.path); got != c.target {
			t.Errorf("target %q: %v, want %v", c.path, got, c.target)
		}
	}
	long := "/mnt" + strings.Repeat("/"+strings.Repeat("a", 254), 16) // 4084 bytes
	if !ValidMountTargetPath(long) {
		t.Errorf("a %d-byte target was refused", len(long))
	}
}

// Every forbidden target of SPEC-0017 D6, with what is below it and in every
// spelling that a kernel or a cleaner of paths would read as the same path. A
// path that only looks similar stays free.
//
// Task: TASK-0535 AC-02, negative case 1
func TestForbiddenMountTargets(t *testing.T) {
	trees := []string{"/proc", "/sys", "/dev", "/tmp", "/etc/passwd", "/etc/group", "/etc/machine-id", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf"}
	exact := []string{"/etc", "/home", "/home/container"}
	for _, p := range slices.Concat(trees, exact) {
		for _, path := range []string{p, p + "/", "/" + p, p + "//", p + "/.", "/." + p, "/mnt/.." + p, "/mnt/../" + p, p + "/x/..", strings.Replace(p, "/", "//", 1), p[1:], p + "\x00"} {
			if ValidMountTargetPath(path) {
				t.Errorf("%q is accepted", path)
			}
		}
	}
	for _, p := range trees {
		for _, below := range []string{"/x", "/self/root", "/x/y"} {
			if ValidMountTargetPath(p + below) {
				t.Errorf("%q is accepted", p+below)
			}
		}
	}
	for _, p := range []string{"/", "//", "/.", "/..", ""} {
		if ValidMountTargetPath(p) {
			t.Errorf("%q is accepted", p)
		}
	}
	for _, p := range []string{"/data", "/data/maps", "/mnt/x", "/opt/tools", "/process", "/system", "/device", "/tmpfs", "/etc/ssl", "/etc/passwd2",
		"/etcetera", "/home/other", "/home/container2", "/home/container/plugins", "/var/tmp", "/proc.d"} {
		if !ValidMountTargetPath(p) {
			t.Errorf("%q is refused", p)
		}
	}
}

// D17: no target equals, contains or lies inside another of the server.
func TestTargetsOverlap(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"/mnt/a", "/mnt/a", true},
		{"/mnt/a", "/mnt/a/b", true},
		{"/mnt/a/b", "/mnt/a", true},
		{"/mnt/a", "/mnt/ab", false},
		{"/mnt/ab", "/mnt/a", false},
		{"/mnt/a", "/mnt/b", false},
	} {
		if got := TargetsOverlap(c.a, c.b); got != c.want {
			t.Errorf("%s vs %s: %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// D15: an empty restriction allows every node or egg.
func TestMountFits(t *testing.T) {
	m := Mount{}
	if !m.Fits("node_a", "egg_a") {
		t.Fatal("an unrestricted mount does not fit")
	}
	m.NodeIDs, m.EggIDs = []string{"node_a"}, []string{"egg_a"}
	if !m.Fits("node_a", "egg_a") || m.Fits("node_b", "egg_a") || m.Fits("node_a", "egg_b") {
		t.Fatal("restrictions not applied")
	}
}
