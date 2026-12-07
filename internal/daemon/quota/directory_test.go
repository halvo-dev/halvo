//go:build linux || darwin

package quota

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TASK-0421 AC-01: no root privileges are needed to exercise owner checks.
func TestDirectoryModeOwner(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     uint64
		uid, gid uint32
		valid    bool
	}{
		{"private root", 0o700, 0, 0, true},
		{"readable", 0o755, 0, 0, false},
		{"group writable", 0o770, 0, 0, false},
		{"setgid", 0o2700, 0, 0, false},
		{"wrong uid", 0o700, 1000, 0, false},
		{"private root with another group", 0o700, 0, 1000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkDirectoryStat("/srv/halvo's data", tc.mode, tc.uid, tc.gid)
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("got %v", err)
			}
			for _, want := range []string{fmt.Sprintf("found mode %04o owner %d:%d", tc.mode, tc.uid, tc.gid), "/srv/halvo's data", "required mode 0700 owner UID 0 (root; any GID)", "sudo chown 0 -- '/srv/halvo'\"'\"'s data'", "sudo chmod 0700 -- '/srv/halvo'\"'\"'s data'"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q missing from %v", want, err)
				}
			}
		})
	}
}

// TASK-0421 AC-01/AC-04: inspect only, including symlinks and missing paths.
func TestCheckDirectoryReadOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // regression fixture: reproduce the refused 0755 directory
		t.Fatal(err)
	}
	err := CheckDirectory(dir)
	if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "found mode 0755 owner") {
		t.Fatalf("%v", err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("directory changed: %v %v", info, err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckDirectory(link); err == nil {
		t.Fatal("accepted symlink")
	}
	missing := filepath.Join(dir, "missing")
	if err := CheckDirectory(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created missing directory")
	}
}
