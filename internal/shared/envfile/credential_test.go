package envfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// credentialsDir returns a directory laid out like systemd's
// $CREDENTIALS_DIRECTORY of a non-root unit (0550, the credential 0440),
// owned by the test user, who stands for the service user here.
func credentialsDir(t *testing.T, files map[string]string) string {
	t.Helper()
	d := filepath.Join(dir(t), "credentials")
	if err := os.Mkdir(d, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		write(t, filepath.Join(d, name), data, 0o440)
	}
	if err := os.Chmod(d, 0o550); err != nil { //nolint:gosec // systemd's mode for a non-root unit
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(d, 0o750) }) //nolint:gosec // let t.TempDir remove it
	return d
}

func TestReadCredential(t *testing.T) {
	d := credentialsDir(t, map[string]string{"token": "s3cret\n", "big": strings.Repeat("x", 4097)})
	s, err := ReadSecret("credential:token", d, 4096)
	if err != nil || s.Reveal() != "s3cret\n" {
		t.Fatalf("systemd layout: %v", err)
	}
	// Nested and dots-only names never reach the file system.
	for _, ref := range []string{"credential:sub/token", "credential:../credentials/token", "credential:..", "credential:.", "credential:.token"} {
		if _, err = ReadSecret(ref, d, 4096); err == nil || !strings.Contains(err.Error(), "invalid credential name") {
			t.Errorf("%s: %v", ref, err)
		}
	}
	if _, err = ReadSecret("credential:big", d, 4096); err == nil || !strings.Contains(err.Error(), "larger than 4096 bytes") || strings.Contains(err.Error(), "xxx") {
		t.Fatalf("oversize: %v", err)
	}
	if _, err = ReadSecret("credential:missing", d, 4096); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
}

func TestReadCredentialRefusesUnsafe(t *testing.T) {
	d := credentialsDir(t, nil)
	if err := os.Chmod(d, 0o750); err != nil { //nolint:gosec // test directory
		t.Fatal(err)
	}
	target := write(t, filepath.Join(filepath.Dir(d), "target"), "s3cret\n", 0o400)
	if err := os.Symlink(target, filepath.Join(d, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecret("credential:link", d, 4096); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(d, "fifo"), 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecret("credential:fifo", d, 4096); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("fifo: %v", err)
	}
	write(t, filepath.Join(d, "token"), "s3cret\n", 0o440)
	for _, mode := range []fs.FileMode{0o444, 0o460, 0o442} {
		if err := os.Chmod(filepath.Join(d, "token"), mode); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSecret("credential:token", d, 4096); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("file mode %04o: %v", mode, err)
		}
	}
	if err := os.Chmod(filepath.Join(d, "token"), 0o440); err != nil { //nolint:gosec // systemd's mode for a non-root unit
		t.Fatal(err)
	}
	// A writable credentials directory fails, a sticky bit does not help.
	for _, mode := range []fs.FileMode{0o770, 0o757, 0o777 | fs.ModeSticky} {
		if err := os.Chmod(d, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSecret("credential:token", d, 4096); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "credentials directory") {
			t.Fatalf("directory mode %04o: %v", mode, err)
		}
	}
	// $CREDENTIALS_DIRECTORY must be a directory; the ones above it keep D43.
	if err := os.Chmod(d, 0o550); err != nil { //nolint:gosec // systemd's mode for a non-root unit
		t.Fatal(err)
	}
	if _, err := ReadSecret("credential:token", target, 4096); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("file as directory: %v", err)
	}
	parent := filepath.Dir(d)
	if err := os.Chmod(parent, 0o770); err != nil { //nolint:gosec // the unsafe mode under test
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o750) }) //nolint:gosec // test directory
	if _, err := ReadSecret("credential:token", d, 4096); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "directory "+mustReal(t, parent)+" is writable") {
		t.Fatalf("writable parent: %v", err)
	}
}

// TestCredentialRule is the decision of checkCredentialDir and
// checkCredentialFile: systemd's layout for a root and a non-root unit
// passes (the ACL that grants the unit user access shows only as the group
// read bit), whatever someone besides root and the service user could
// change or read fails.
func TestCredentialRule(t *testing.T) {
	host, panel := identity{uid: 0, gid: 0}, identity{uid: 988, gid: 988}
	for _, tc := range []struct {
		name string
		info fakeInfo
		id   identity
		ok   bool
	}{
		{"systemd non-root unit", fakeInfo{fs.ModeDir | 0o550, 0, 0}, panel, true},
		{"systemd root unit", fakeInfo{fs.ModeDir | 0o500, 0, 0}, host, true},
		{"service user's own", fakeInfo{fs.ModeDir | 0o700, 988, 988}, panel, true},
		{"foreign owner", fakeInfo{fs.ModeDir | 0o550, 1000, 1000}, panel, false},
		{"service user's on the host", fakeInfo{fs.ModeDir | 0o500, 988, 988}, host, false},
		{"group-writable", fakeInfo{fs.ModeDir | 0o570, 0, 0}, panel, false},
		{"world-writable", fakeInfo{fs.ModeDir | 0o552, 0, 0}, panel, false},
		{"sticky", fakeInfo{fs.ModeDir | fs.ModeSticky | 0o777, 0, 0}, panel, false},
		{"not a directory", fakeInfo{0o550, 0, 0}, panel, false},
	} {
		if err := checkCredentialDir("/run/credentials/x", tc.info, tc.id); (err == nil) != tc.ok || err != nil && !errors.Is(err, ErrUnsafeFile) {
			t.Errorf("dir %s: %v", tc.name, err)
		}
	}
	for _, tc := range []struct {
		name string
		info fakeInfo
		id   identity
		ok   bool
	}{
		{"systemd non-root unit (ACL mask r)", fakeInfo{0o440, 0, 0}, panel, true},
		{"systemd root unit", fakeInfo{0o400, 0, 0}, host, true},
		{"root, service group", fakeInfo{0o440, 0, 988}, panel, true},
		{"service user's own", fakeInfo{0o400, 988, 988}, panel, true},
		{"root, foreign group", fakeInfo{0o440, 0, 1000}, panel, false},
		{"foreign owner", fakeInfo{0o400, 1000, 1000}, panel, false},
		{"readable by others", fakeInfo{0o444, 0, 0}, panel, false},
		{"group-writable (ACL mask rw)", fakeInfo{0o460, 0, 0}, panel, false},
		{"world-writable", fakeInfo{0o402, 0, 0}, panel, false},
		{"device", fakeInfo{fs.ModeDevice | 0o400, 0, 0}, panel, false},
		{"directory", fakeInfo{fs.ModeDir | 0o500, 0, 0}, panel, false},
	} {
		if err := checkCredentialFile("/run/credentials/x/token", tc.info, tc.id); (err == nil) != tc.ok || err != nil && !errors.Is(err, ErrUnsafeFile) {
			t.Errorf("file %s: %v", tc.name, err)
		}
	}
}
