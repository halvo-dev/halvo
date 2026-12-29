package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/daemon/doctor"
)

// SPEC-0011 D38: halvod doctor checks that the doctor process and the
// running halvod (as recorded at its start) share PID 1's mount namespace;
// a private one fails with --mount-root and warns without.
func TestMountNamespaceCheck(t *testing.T) {
	dir := t.TempDir()
	host := func() (bool, error) { return true, nil }
	private := func() (bool, error) { return false, nil }
	broken := func() (bool, error) { return false, errors.New("no /proc") }
	roots := []string{"/srv/halvo/mounts"}
	if c := mountNamespaceCheck(dir, roots, host); c.ID != "mount_namespace" || c.Status != doctor.OK {
		t.Fatalf("host, no record: %+v", c)
	}
	for _, tc := range []struct {
		same   func() (bool, error)
		record string
		roots  []string
		want   string
	}{
		{host, namespaceHost, roots, doctor.OK},
		{private, namespaceHost, roots, doctor.Failed},
		{private, "", nil, doctor.Warning},
		{broken, "", roots, doctor.Failed},
		{broken, "", nil, doctor.OK},
		{host, namespacePrivate, roots, doctor.Failed},
		{host, namespacePrivate, nil, doctor.Warning},
	} {
		_ = os.Remove(filepath.Join(dir, mountNamespaceFile))
		if tc.record != "" {
			if err := persistStateFile(dir, mountNamespaceFile, tc.record); err != nil {
				t.Fatal(err)
			}
		}
		c := mountNamespaceCheck(dir, tc.roots, tc.same)
		if c.Status != tc.want || (c.Status != doctor.OK && (c.Detail == "" || c.Fix == "")) {
			t.Errorf("record %q roots %v: %+v", tc.record, tc.roots, c)
		}
	}
}
