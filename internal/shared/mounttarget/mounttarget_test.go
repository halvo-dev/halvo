package mounttarget

import (
	"slices"
	"strings"
	"testing"
)

// The path rule of a source and of a target (SPEC-0011 D47(5)), and what a
// target may be beyond it.
//
// Task: TASK-0558 AC-02
func TestPathRules(t *testing.T) {
	segment := strings.Repeat("a", MaxSegmentBytes)
	full := strings.Repeat("/"+segment, 16) // 4096 bytes
	for _, c := range []struct {
		path           string
		normal, target bool
	}{
		{"/mnt/data", true, true},
		{"/mnt/a/b/c", true, true},
		{"/mnt", true, true},
		{"/mnt/.cache", true, true},
		{"/mnt/café", true, true},
		{"/mnt/shared data", true, true},
		{"/mnt/...", true, true},
		{"/mnt/..x", true, true},
		{"/x", true, true},
		{"/mnt/" + segment, true, true},
		{"/mnt/" + strings.Repeat("é", 127), true, true}, // 254 bytes
		{full, true, true},
		{"/etc", true, false}, // a source rule of its own refuses it (ValidateRoots)
		{"/tmp/x", true, false},
		{"", false, false},
		{"/", false, false},
		{"mnt/data", false, false},
		{"/mnt/", false, false},
		{"/mnt//data", false, false},
		{"/mnt/./data", false, false},
		{"/mnt/../etc", false, false},
		{"/mnt/data/..", false, false},
		{"/mnt/" + segment + "a", false, false},
		{"/mnt/" + strings.Repeat("é", 128), false, false}, // 256 bytes in one segment
		{full + "/a", false, false},
		{"/mnt/a\x00b", false, false},
		{"/mnt/a\nb", false, false},
		{"/mnt/a\x1bb", false, false},
		{"/mnt/a\x7fb", false, false},
		{"/mnt/a\u0080b", false, false},
		{"/mnt/a\u0085b", false, false},
		{"/mnt/a\u009fb", false, false},
		{"/mnt/a\xffb", false, false}, // not UTF-8
	} {
		if got := ValidPath(c.path); got != c.normal {
			t.Errorf("ValidPath(%.60q) = %v", c.path, got)
		}
		if got := Valid(c.path); got != c.target {
			t.Errorf("Valid(%.60q) = %v", c.path, got)
		}
	}
	if len(full) != MaxPathBytes {
		t.Fatalf("the longest path has %d bytes", len(full))
	}
}

// Every refused target of SPEC-0017 D6 with what is below it, in every
// spelling that a kernel or a cleaner of paths would read as the same path. A
// path that only looks similar stays free.
//
// Task: TASK-0558 AC-02, negative case 1
func TestAttackRefusedTargets(t *testing.T) {
	trees := []string{"/proc", "/sys", "/dev", "/tmp", "/etc/passwd", "/etc/group", "/etc/machine-id", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf"}
	exact := []string{"/etc", "/home", "/home/container"}
	for _, p := range slices.Concat(trees, exact) {
		for _, spelling := range []string{p, p + "/", "/" + p, p + "//", p + "/.", "/." + p, "/mnt/.." + p, "/mnt/../" + p, p + "/x/..", strings.Replace(p, "/", "//", 1), p[1:], p + "\x00"} {
			if Valid(spelling) {
				t.Errorf("%q is accepted", spelling)
			}
		}
	}
	for _, p := range trees {
		for _, below := range []string{"/x", "/self/root", "/x/y"} {
			if Valid(p + below) {
				t.Errorf("%q is accepted", p+below)
			}
		}
	}
	for _, p := range []string{"/data", "/data/maps", "/opt/tools", "/process", "/system", "/device", "/tmpfs", "/etc/ssl", "/etc/passwd2", "/etc/hosts.d",
		"/etcetera", "/home/other", "/home/container2", "/home/container/plugins", "/var/tmp", "/proc.d", "/PROC"} {
		if !Valid(p) {
			t.Errorf("%q is refused", p)
		}
	}
}

// Task: TASK-0558 AC-02
func TestInDataDir(t *testing.T) {
	for p, want := range map[string]bool{
		"/home/container/plugins": true, "/home/container/a/b": true, "/home/container/...": true,
		"/home/container": false, "/home/container2/a": false, "/home/other": false, "/mnt/home/container/a": false,
	} {
		if InDataDir(p) != want {
			t.Errorf("InDataDir(%q) = %v", p, !want)
		}
	}
}

// Task: TASK-0558 AC-02
func TestOverlap(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"/mnt/a", "/mnt/a", true},
		{"/mnt/a", "/mnt/a/b", true},
		{"/data", "/data/x/y", true},
		{"/mnt/a", "/mnt/ab", false},
		{"/mnt/a", "/mnt/b", false},
		{"/home/container/a", "/data/a", false},
	} {
		if Overlap(c.a, c.b) != c.want || Overlap(c.b, c.a) != c.want {
			t.Errorf("Overlap(%s, %s) is not %v both ways", c.a, c.b, c.want)
		}
	}
}
