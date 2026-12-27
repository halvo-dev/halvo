package doctor

import (
	"strings"
	"testing"
)

// D69: the doctor says how a writable installer is bounded, and what to change
// on a node where only the daemon does it.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestInstallerScratch(t *testing.T) {
	measured := ScratchState{LimitBytes: 4 << 30, Reason: "the storage driver overlayfs has no size limit for containers", Paths: []string{"/var/lib/docker", "/var/lib/containerd"}}
	kernel := ScratchState{Kernel: true, LimitBytes: 512 << 20, Paths: []string{"/var/lib/docker"}}
	for name, tc := range map[string]struct {
		record string
		status string
		detail []string
		fix    []string
	}{
		"before the first start": {"", OK, []string{"not known"}, nil},
		"kernel":                 {kernel.Record(), OK, []string{"512 MiB", "kernel"}, nil},
		"measured":               {measured.Record(), Warning, []string{"4 GiB", "measurement", "overlayfs", "/var/lib/docker, /var/lib/containerd"}, []string{"pquota", "overlay2", "containerd image store", "/etc/containerd/config.toml"}},
		"not a record":           {"{", Warning, []string{"unreadable"}, []string{"restart"}},
		"without a limit":        {"{}", Warning, []string{"unreadable"}, []string{"restart"}},
		"impossible limit":       {`{"limit_bytes":18446744073709551615}`, Warning, []string{"unreadable"}, []string{"restart"}},
	} {
		c := InstallerScratch([]byte(tc.record))
		if c.ID != "installer_scratch" || c.Status != tc.status || (c.Fix != "") != (tc.status != OK) {
			t.Errorf("%s: %+v", name, c)
		}
		for _, want := range tc.detail {
			if !strings.Contains(c.Detail, want) {
				t.Errorf("%s: detail %q lacks %q", name, c.Detail, want)
			}
		}
		for _, want := range tc.fix {
			if !strings.Contains(c.Fix, want) {
				t.Errorf("%s: fix %q lacks %q", name, c.Fix, want)
			}
		}
	}
}
