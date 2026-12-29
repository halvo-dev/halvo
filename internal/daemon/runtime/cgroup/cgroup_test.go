package cgroup

import (
	"errors"
	"strings"
	"syscall"
	"testing"
)

const testID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// The directory comes from the kernel's path up to the component the runtime
// named after the container, for both cgroup drivers; what follows is not
// used.
// Task: TASK-0649 AC-01
func TestDir(t *testing.T) {
	other := strings.Repeat("f", 64)
	for name, tc := range map[string]struct{ file, want string }{
		"systemd":         {"0::/system.slice/docker-" + testID + ".scope\n", "/sys/fs/cgroup/system.slice/docker-" + testID + ".scope"},
		"cgroupfs":        {"0::/docker/" + testID + "\n", "/sys/fs/cgroup/docker/" + testID},
		"parent slice":    {"0::/halvo.slice/halvo-a.slice/docker-" + testID + ".scope\n", "/sys/fs/cgroup/halvo.slice/halvo-a.slice/docker-" + testID + ".scope"},
		"below":           {"0::/docker/" + testID + "/a/b\n", "/sys/fs/cgroup/docker/" + testID},
		"below, same ID":  {"0::/system.slice/docker-" + testID + ".scope/docker-" + testID + ".scope\n", "/sys/fs/cgroup/system.slice/docker-" + testID + ".scope"},
		"hybrid":          {"1:name=systemd:/docker/" + testID + "\n0::/docker/" + testID + "\n", "/sys/fs/cgroup/docker/" + testID},
		"other container": {"0::/system.slice/docker-" + other + ".scope\n", ""},
		"below another":   {"0::/docker/" + other + "/x" + testID + "\n", ""},
		"short ID":        {"0::/docker/" + testID[:12] + "\n", ""},
		"dots":            {"0::/docker/../" + testID + "\n", ""},
		"empty component": {"0::/docker//" + testID + "\n", ""},
		"root":            {"0::/\n", ""},
		"outside":         {"0::/../../etc/docker-" + testID + ".scope\n", ""},
		"dots below":      {"0::/docker-" + testID + ".scope/../x\n", "/sys/fs/cgroup/docker-" + testID + ".scope"},
		"relative":        {"0::system.slice/docker-" + testID + ".scope\n", ""},
		"v1 only":         {"4:memory:/docker/" + testID + "\n", ""},
		"empty":           {"", ""},
		"too long":        {"0::/" + strings.Repeat("a/", maxProcFile/2) + testID + "\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Dir([]byte(tc.file), testID)
			if got != tc.want || (err == nil) != (tc.want != "") || err != nil && !errors.Is(err, ErrPath) {
				t.Fatalf("Dir = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
	for _, id := range []string{"", "abc", testID[:63], testID + "0", strings.ToUpper(testID), testID[:62] + "/."} {
		if got, err := Dir([]byte("0::/docker/"+id+"\n"), id); !errors.Is(err, ErrPath) {
			t.Errorf("Dir with the container ID %q = %q, %v", id, got, err)
		}
	}
}

// A kernel that does not show a long path shows the mount of it, whose
// beginning is the same.
// Task: TASK-0649 AC-01
func TestDirOfALongPath(t *testing.T) {
	const (
		proc  = "22 20 0:21 / /proc rw,nosuid - proc proc rw\n"
		scope = "/system.slice/docker-" + testID + ".scope"
	)
	mount := func(root, at, fs string) string {
		return "35 20 0:35 " + root + " " + at + " ro,nosuid,nodev shared:9 - " + fs + " cgroup rw,nsdelegate\n"
	}
	for name, tc := range map[string]struct {
		cgroup    error
		mountinfo string
		want      string
		err       error
	}{
		"short":           {nil, "", Root + "/docker/" + testID, nil},
		"long":            {syscall.ENAMETOOLONG, proc + mount(scope, Root, "cgroup2"), Root + scope, nil},
		"long, below":     {syscall.ENAMETOOLONG, mount(scope+"/a/b", Root, "cgroup2"), Root + scope, nil},
		"other container": {syscall.ENAMETOOLONG, mount("/docker/"+strings.Repeat("f", 64), Root, "cgroup2"), "", ErrPath},
		"other place":     {syscall.ENAMETOOLONG, mount(scope, "/mnt", "cgroup2"), "", ErrPath},
		"other kind":      {syscall.ENAMETOOLONG, mount(scope, Root, "tmpfs"), "", ErrPath},
		"no mount":        {syscall.ENAMETOOLONG, "", "", ErrPath},
		"other error":     {syscall.ESRCH, mount(scope, Root, "cgroup2"), "", syscall.ESRCH},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := dirFrom(func(file string) ([]byte, error) {
				if file == "cgroup" {
					return []byte("0::/docker/" + testID + "\n"), tc.cgroup
				}
				return []byte(tc.mountinfo), nil
			}, testID)
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Errorf("%q, %v, want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
	unread := errors.New("unread")
	if _, err := dirFrom(func(file string) ([]byte, error) {
		return nil, map[string]error{"cgroup": syscall.ENAMETOOLONG, "mountinfo": unread}[file]
	}, testID); !errors.Is(err, unread) {
		t.Errorf("mountinfo without an answer: %v", err)
	}
}
