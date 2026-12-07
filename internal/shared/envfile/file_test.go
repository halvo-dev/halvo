package envfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// dir returns a fresh directory that passes the D43 directory checks.
func dir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "halvo")
	if err := os.Mkdir(d, 0o750); err != nil {
		t.Fatal(err)
	}
	return d
}

func write(t *testing.T, path, data string, mode fs.FileMode) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadFile(t *testing.T) {
	d := dir(t)
	for _, mode := range []fs.FileMode{0o600, 0o640, 0o644, 0o400} {
		p := write(t, filepath.Join(d, "halvod.env"), "HALVOD_LISTEN=:9443\n", mode)
		got, err := ReadFile(p)
		if err != nil || len(got) != 1 || got[0].Value != ":9443" {
			t.Fatalf("mode %04o: %v %v", mode, got, err)
		}
	}
	if _, err := ReadFile(write(t, filepath.Join(d, "bad.env"), "A=1\nA=2\n", 0o600)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("parse errors pass through: %v", err)
	}
	big := write(t, filepath.Join(d, "big.env"), strings.Repeat("#", MaxBytes+1), 0o600)
	if _, err := ReadFile(big); err == nil {
		t.Fatal("oversize file accepted")
	}
}

func TestReadFileRefusesUnsafeFiles(t *testing.T) {
	d := dir(t)
	for _, mode := range []fs.FileMode{0o666, 0o646, 0o620, 0o602} {
		p := write(t, filepath.Join(d, "halvod.env"), "A=1\n", mode)
		if _, err := ReadFile(p); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "writable by group or others") {
			t.Fatalf("mode %04o: %v", mode, err)
		}
	}
	target := write(t, filepath.Join(d, "target.env"), "A=1\n", 0o600)
	link := filepath.Join(d, "link.env")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(link); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink: %v", err)
	}
	fifo := filepath.Join(d, "fifo.env")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(fifo); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("fifo: %v", err)
	}
	if _, err := ReadFile(d); !errors.Is(err, ErrUnsafeFile) {
		t.Fatalf("directory: %v", err)
	}
	if _, err := ReadFile(filepath.Join(d, "missing.env")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
}

// TestReadFileRefusesWritableDirectory: a group- or world-writable
// directory anywhere above the file fails, a sticky one (/tmp) passes.
func TestReadFileRefusesWritableDirectory(t *testing.T) {
	d := dir(t)
	sub := filepath.Join(d, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	p := write(t, filepath.Join(sub, "halvod.env"), "A=1\n", 0o600)
	resolved, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []fs.FileMode{0o777, 0o770} {
		if err := os.Chmod(d, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(p); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "directory "+resolved+" ") {
			t.Fatalf("mode %04o: %v", mode, err)
		}
	}
	if err := os.Chmod(d, 0o777|fs.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(p); err != nil {
		t.Fatalf("sticky directory: %v", err)
	}
	if err := os.Chmod(d, 0o750); err != nil { //nolint:gosec // test directory
		t.Fatal(err)
	}
}

func TestReadSecret(t *testing.T) {
	d := dir(t)
	p := write(t, filepath.Join(d, "token"), "s3cret\n", 0o600)
	s, err := ReadSecret(p, "", 64)
	if err != nil || s.Reveal() != "s3cret\n" {
		t.Fatalf("%v", err)
	}
	if _, err = ReadSecret(p, "", 3); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("oversize secret: %v", err)
	}
	s, err = ReadSecret("credential:token", d, 64)
	if err != nil || s.Reveal() != "s3cret\n" {
		t.Fatalf("credential: %v", err)
	}
	for _, mode := range []fs.FileMode{0o644, 0o604, 0o660, 0o666} {
		if err = os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		if _, err = ReadSecret(p, "", 64); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("mode %04o: %v", mode, err)
		}
	}
	// Group-readable by the service user's own group passes (D43: readable
	// by the service user).
	if err = os.Chmod(p, 0o640); err != nil { //nolint:gosec // the group-readable mode under test
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	_, gid, _ := owner(fi)
	_, err = ReadSecret(p, "", 64)
	if own := gid == uint32(os.Getegid()); (err == nil) != own { //nolint:gosec // test
		t.Fatalf("group-readable, own group %v: %v", own, err)
	}
}

func TestResolveSecret(t *testing.T) {
	if p, err := ResolveSecret("credential:registry-auth", "/run/credentials/halvod.service"); err != nil || p != "/run/credentials/halvod.service/registry-auth" {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := ResolveSecret("credential:registry-auth", ""); err == nil || !strings.Contains(err.Error(), "CREDENTIALS_DIRECTORY") {
		t.Fatalf("missing directory: %v", err)
	}
	for _, ref := range []string{"credential:", "credential:..", "credential:a/b", "credential:../x", "credential:.x", "relative/file", "/etc/../etc/x", ""} {
		if _, err := ResolveSecret(ref, "/run/credentials/x"); err == nil {
			t.Fatalf("%q accepted", ref)
		}
	}
}

type fakeInfo struct {
	mode     fs.FileMode
	uid, gid uint32
}

func (f fakeInfo) Name() string       { return "f" }
func (f fakeInfo) Size() int64        { return 0 }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return &syscall.Stat_t{Uid: f.uid, Gid: f.gid} }

// TestOwnerRuleInContainer: D43 applies to the UIDs the process sees. On a
// host the daemon runs as root; in a container as its service user (988
// here). A file owned by anyone else fails, root-owned files always pass.
func TestOwnerRuleInContainer(t *testing.T) {
	host, container := identity{uid: 0, gid: 0}, identity{uid: 988, gid: 988}
	for _, tc := range []struct {
		name string
		info fakeInfo
		k    kind
		id   identity
		ok   bool
	}{
		{"host root file", fakeInfo{0o640, 0, 988}, configFile, host, true},
		{"host foreign owner", fakeInfo{0o600, 988, 988}, configFile, host, false},
		{"container own file", fakeInfo{0o600, 988, 988}, configFile, container, true},
		{"container root file", fakeInfo{0o640, 0, 988}, configFile, container, true},
		{"container foreign owner", fakeInfo{0o600, 1000, 1000}, configFile, container, false},
		{"container group-writable", fakeInfo{0o660, 0, 988}, configFile, container, false},
		{"container secret own", fakeInfo{0o400, 988, 988}, secretFile, container, true},
		{"container secret root, own group", fakeInfo{0o440, 0, 988}, secretFile, container, true},
		{"container secret root, foreign group", fakeInfo{0o440, 0, 1000}, secretFile, container, false},
		{"container secret others", fakeInfo{0o404, 988, 988}, secretFile, container, false},
		{"host secret root 0600", fakeInfo{0o600, 0, 0}, secretFile, host, true},
		{"host secret group halvo", fakeInfo{0o640, 0, 988}, secretFile, host, false},
		{"device", fakeInfo{fs.ModeDevice | 0o600, 0, 0}, configFile, host, false},
	} {
		err := checkFile("/x", tc.info, tc.k, tc.id)
		if (err == nil) != tc.ok || err != nil && !errors.Is(err, ErrUnsafeFile) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	for _, tc := range []struct {
		name string
		info fakeInfo
		id   identity
		ok   bool
	}{
		{"root dir", fakeInfo{fs.ModeDir | 0o755, 0, 0}, container, true},
		{"own dir", fakeInfo{fs.ModeDir | 0o700, 988, 988}, container, true},
		{"foreign dir", fakeInfo{fs.ModeDir | 0o755, 1000, 1000}, container, false},
		{"host foreign dir", fakeInfo{fs.ModeDir | 0o755, 988, 988}, host, false},
		{"world-writable", fakeInfo{fs.ModeDir | 0o777, 0, 0}, host, false},
		{"sticky", fakeInfo{fs.ModeDir | fs.ModeSticky | 0o777, 0, 0}, host, true},
	} {
		if err := checkDir("/d", tc.info, tc.id); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// Review L4: symlinks in the directory part are followed like the kernel
// (relative, absolute, ..), but only when root or the service user owns
// them; loops end.
func TestResolveDirSymlinks(t *testing.T) {
	d := dir(t)
	realDir := filepath.Join(d, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(realDir, "halvod.env"), "A=1\n", 0o600)
	for name, target := range map[string]string{"abs": realDir, "rel": "real", "dotdot": "real/../real"} {
		if err := os.Symlink(target, filepath.Join(d, name)); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadFile(filepath.Join(d, name, "halvod.env")); err != nil || len(got) != 1 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if got, err := ReadFile(filepath.Join(d, "real", "..", "rel", "halvod.env")); err != nil || len(got) != 1 {
		t.Fatalf("..: %v", err)
	}
	// A symlink of another user (here: the test's own link, judged for
	// service user 4242) is not followed.
	_, err := readChecked(filepath.Join(d, "abs", "halvod.env"), configFile, MaxBytes, identity{uid: 4242, gid: 4242})
	if os.Geteuid() != 0 && (!errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "symlink "+filepath.Join(mustReal(t, d), "abs")+" is owned by UID")) {
		t.Fatalf("foreign symlink: %v", err)
	}
	if err := os.Symlink("loop2", filepath.Join(d, "loop1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loop1", filepath.Join(d, "loop2")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(filepath.Join(d, "loop1", "halvod.env")); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "too many symlinks") {
		t.Fatalf("loop: %v", err)
	}
}

func mustReal(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
