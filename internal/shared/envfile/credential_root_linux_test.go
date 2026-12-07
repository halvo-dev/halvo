//go:build linux && halvo_root

package envfile

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

const credentialHelperEnv = "HALVO_CREDENTIAL_HELPER" //nolint:gosec // an environment variable name

// credentialDirName is the credentials directory systemdCredentials
// creates; the helper binary is copied next to it.
const credentialDirName = "halvo.service"

// The service user of the panel in these tests (no passwd entry needed).
const panelUID = 988

// TestRootCredentialHelper is the child of TestRootCredentialNonRootUnit:
// it reads credential:token as the UID it runs as, from the credentials
// directory next to its copied test binary. The directory is derived from
// the binary rather than passed in the environment, so no environment value
// flows into the path checks (gosec G703).
func TestRootCredentialHelper(t *testing.T) {
	if os.Getenv(credentialHelperEnv) != "1" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Printf("refused: %v\n", err)
		return
	}
	d := filepath.Join(filepath.Dir(exe), credentialDirName)
	s, err := ReadSecret("credential:token", d, 4096)
	if err != nil {
		fmt.Printf("refused: %v\n", err)
		return
	}
	fmt.Printf("read %q\n", s.Reveal())
}

// aclXattrValue is a system.posix_acl_access value (version 2) as systemd
// sets it for a non-root unit: user::<perm>, user:<uid>:<perm>,
// group::<perm>, mask::<perm>, other::---.
func aclXattrValue(uid uint32, perm uint16) []byte {
	const undefined = 0xffffffff
	b := []byte{2, 0, 0, 0}
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{{0x01, perm, undefined}, {0x02, perm, uid}, {0x04, perm, undefined}, {0x10, perm, undefined}, {0x20, 0, undefined}} {
		b = binary.LittleEndian.AppendUint16(b, e.tag)
		b = binary.LittleEndian.AppendUint16(b, e.perm)
		b = binary.LittleEndian.AppendUint32(b, e.id)
	}
	return b
}

// systemdCredentials lays out $CREDENTIALS_DIRECTORY like systemd 259's
// LoadCredential= for a unit that runs as panelUID: the directory
// root:root 0550, each file root:root 0440, both with an ACL granting
// panelUID read access.
func systemdCredentials(t *testing.T, files map[string]string) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	base, err := os.MkdirTemp("", "halvo-credentials-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err = os.Chmod(base, 0o755); err != nil { //nolint:gosec // the helper user must traverse it
		t.Fatal(err)
	}
	d := filepath.Join(base, credentialDirName)
	if err = os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		p := filepath.Join(d, name)
		if err = os.WriteFile(p, []byte(data), 0o400); err != nil {
			t.Fatal(err)
		}
		if err = unix.Setxattr(p, aclXattr, aclXattrValue(panelUID, 4), 0); err != nil {
			t.Fatal(err)
		}
	}
	if err = unix.Setxattr(d, aclXattr, aclXattrValue(panelUID, 5), 0); err != nil {
		t.Fatal(err)
	}
	return d
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// The TASK-0135 finding: with the real modes and ACLs of a non-root unit,
// the full D43 secret rule refuses the credential, the credentials rule
// lets the service user read it, as that user.
func TestRootCredentialNonRootUnit(t *testing.T) {
	d := systemdCredentials(t, map[string]string{"token": "s3cret\n"})
	tok := filepath.Join(d, "token")
	if got := mode(t, d); got != 0o550 {
		t.Fatalf("directory mode %04o, want 0550 from the ACL", got)
	}
	if got := mode(t, tok); got != 0o440 {
		t.Fatalf("file mode %04o, want 0440 from the ACL", got)
	}
	if acl, err := dirHasACL(tok); err != nil || !acl {
		t.Fatalf("no ACL on the credential: %v %v", acl, err)
	}
	panel := identity{uid: panelUID, gid: panelUID}
	if _, err := readChecked(tok, secretFile, 4096, panel); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "POSIX ACL") {
		t.Fatalf("the D43 rule for a *_FILE path: %v", err)
	}
	if data, err := readCredential(d, "token", 4096, panel); err != nil || string(data) != "s3cret\n" {
		t.Fatalf("credentials rule: %q %v", data, err)
	}

	// As the panel user for real: the kernel grants access through the ACL.
	bin := filepath.Join(filepath.Dir(d), "envfile.test")
	exe, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(bin, exe, 0o755); err != nil { //nolint:gosec // the test binary, run by the helper user
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), bin, "-test.run=^TestRootCredentialHelper$", "-test.count=1") //nolint:gosec // test binary
	cmd.Env = []string{credentialHelperEnv + "=1", "PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: panelUID, Gid: panelUID}}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), `read "s3cret\n"`) {
		t.Fatalf("as UID %d: %v\n%s", panelUID, err, out)
	}
}

// Refusals with real files in a systemd-style directory: a symlink, a
// nested path, an oversize file, a writable directory, a file of another
// owner.
func TestRootCredentialRefusals(t *testing.T) {
	d := systemdCredentials(t, map[string]string{"token": "s3cret\n", "big": strings.Repeat("x", 4097)})
	panel := identity{uid: panelUID, gid: panelUID}
	if err := os.Mkdir(filepath.Join(d, "sub"), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "sub", "token"), []byte("nested\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("token", filepath.Join(d, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := readCredential(d, "link", 4096, panel); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := ReadSecret("credential:sub/token", d, 4096); err == nil || !strings.Contains(err.Error(), "invalid credential name") {
		t.Fatalf("nested: %v", err)
	}
	if _, err := readCredential(d, "sub", 4096, panel); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory as credential: %v", err)
	}
	if _, err := readCredential(d, "big", 4096, panel); err == nil || !strings.Contains(err.Error(), "larger than 4096 bytes") {
		t.Fatalf("oversize: %v", err)
	}
	foreign := filepath.Join(d, "foreign")
	if err := os.WriteFile(foreign, []byte("x\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(foreign, 1234, 1234); err != nil {
		t.Fatal(err)
	}
	if _, err := readCredential(d, "foreign", 4096, panel); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "owned by UID 1234") {
		t.Fatalf("foreign file: %v", err)
	}
	for _, m := range []os.FileMode{0o570, 0o557} {
		if err := os.Chmod(d, m); err != nil {
			t.Fatal(err)
		}
		if _, err := readCredential(d, "token", 4096, panel); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "writable by group or others") {
			t.Fatalf("directory mode %04o: %v", m, err)
		}
	}
	if err := os.Chmod(d, 0o550); err != nil { //nolint:gosec // systemd's mode for a non-root unit
		t.Fatal(err)
	}
	if err := os.Chown(d, 1234, 1234); err != nil {
		t.Fatal(err)
	}
	if _, err := readCredential(d, "token", 4096, panel); !errors.Is(err, ErrUnsafeFile) || !strings.Contains(err.Error(), "owned by UID 1234") {
		t.Fatalf("foreign directory: %v", err)
	}
}
