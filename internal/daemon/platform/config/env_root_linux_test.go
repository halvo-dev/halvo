//go:build linux && halvo_root

package config

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/halvo/halvo/internal/shared/envfile"
	"golang.org/x/sys/unix"
)

const helperEnv = "HALVO_ENVFILE_HELPER"

// TestRootEnvFileHelper is the child of TestRootEnvFileOwners: it reads
// every file named in its arguments as the UID it runs as and prints one
// line per file.
func TestRootEnvFileHelper(t *testing.T) {
	if os.Getenv(helperEnv) == "" {
		return
	}
	for _, spec := range strings.Split(os.Getenv(helperEnv), ",") {
		kind, path, _ := strings.Cut(spec, "=")
		var err error
		if kind == "secret" {
			_, err = envfile.ReadSecret(path, "", 4096)
		} else {
			_, err = envfile.ReadFile(path)
		}
		fmt.Printf("%s %v\n", filepath.Base(path), err == nil)
	}
}

// AC-04 (I root), D43 and negative case 2: the owner rule with real
// owners. As root (the host view) only root-owned files pass; as the
// service user 988 (the in-container view: the UIDs the process sees) its
// own files and root's files readable by its group pass, files of any other
// UID fail.
// AC: SPEC-0014 AC-04
func TestRootEnvFileOwners(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("needs root")
	}
	d, err := os.MkdirTemp("", "halvo-envfile-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if err = os.Chmod(d, 0o755); err != nil { //nolint:gosec // the helper user must traverse it
		t.Fatal(err)
	}
	files := map[string]struct {
		uid, gid int
		mode     os.FileMode
	}{
		"root.env":            {0, 0, 0o644},
		"own.env":             {988, 988, 0o600},
		"rootgroup.env":       {0, 988, 0o640},
		"foreign.env":         {1234, 1234, 0o644},
		"secret-root":         {0, 0, 0o600},
		"secret-own":          {988, 988, 0o400},
		"secret-rootgroup":    {0, 988, 0o440},
		"secret-foreigngroup": {0, 1234, 0o440},
		"secret-foreign":      {1234, 988, 0o440},
	}
	for name, f := range files {
		p := filepath.Join(d, name)
		if err = os.WriteFile(p, []byte("HALVOD_LISTEN=:9443\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err = os.Chown(p, f.uid, f.gid); err != nil {
			t.Fatal(err)
		}
		if err = os.Chmod(p, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) error {
		p := filepath.Join(d, name)
		if strings.HasPrefix(name, "secret") {
			_, err := envfile.ReadSecret(p, "", 4096)
			return err
		}
		_, err := envfile.ReadFile(p)
		return err
	}
	// Host view (root).
	for name, ok := range map[string]bool{"root.env": true, "own.env": false, "rootgroup.env": true, "foreign.env": false, "secret-root": true, "secret-own": false, "secret-rootgroup": false, "secret-foreign": false} {
		if err := read(name); (err == nil) != ok {
			t.Errorf("root reads %s: %v", name, err)
		}
	}
	// A directory owned by another UID fails the start.
	sub := filepath.Join(d, "foreign-dir")
	if err = os.Mkdir(sub, 0o755); err != nil { //nolint:gosec // test directory
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(sub, "halvod.env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chown(sub, 1234, 1234); err != nil {
		t.Fatal(err)
	}
	if _, err = ParseEnv([]string{"doctor", "--env-file", filepath.Join(sub, "halvod.env")}, Env{}); err == nil || !strings.Contains(err.Error(), "owned by UID 1234") {
		t.Fatalf("foreign directory: %v", err)
	}

	// In-container view: the test binary as UID/GID 988.
	bin := filepath.Join(d, "config.test")
	exe, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(bin, exe, 0o755); err != nil { //nolint:gosec // the test binary, run by the helper user
		t.Fatal(err)
	}
	var specs []string
	for name := range files {
		kind := "config"
		if strings.HasPrefix(name, "secret") {
			kind = "secret"
		}
		specs = append(specs, kind+"="+filepath.Join(d, name))
	}
	cmd := exec.CommandContext(t.Context(), bin, "-test.run=^TestRootEnvFileHelper$", "-test.count=1") //nolint:gosec // test binary
	cmd.Env = []string{helperEnv + "=" + strings.Join(specs, ","), "PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 988, Gid: 988}}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	want := map[string]bool{"root.env": true, "own.env": true, "rootgroup.env": true, "foreign.env": false, "secret-root": false, "secret-own": true, "secret-rootgroup": true, "secret-foreigngroup": false, "secret-foreign": false}
	for name, ok := range want {
		if !strings.Contains(string(out), fmt.Sprintf("%s %v\n", name, ok)) {
			t.Errorf("as 988, %s: want %v\n%s", name, ok, out)
		}
	}
}

// aclBlob is a system.posix_acl_access value (version 2) that grants user
// 1234 read beside the owner: user::rw-, user:1234:r--, group::---,
// mask::r--, other::---.
func aclBlob() []byte {
	b := []byte{2, 0, 0, 0}
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{{0x01, 6, 0xffffffff}, {0x02, 4, 1234}, {0x04, 0, 0xffffffff}, {0x10, 4, 0xffffffff}, {0x20, 0, 0xffffffff}} {
		b = binary.LittleEndian.AppendUint16(b, e.tag)
		b = binary.LittleEndian.AppendUint16(b, e.perm)
		b = binary.LittleEndian.AppendUint32(b, e.id)
	}
	return b
}

// Review L4 and L5 (I root): a symlink owned by another user in a sticky
// directory is not followed, root's is; a file or directory with a POSIX
// ACL fails although its mode bits pass.
func TestRootEnvFileSymlinkAndACL(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("needs root")
	}
	d, err := os.MkdirTemp("", "halvo-envfile-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	sticky, realDir := filepath.Join(d, "sticky"), filepath.Join(d, "real")
	for _, dir := range []string{sticky, realDir} {
		if err = os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Chmod(sticky, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(realDir, "halvod.env")
	if err = os.WriteFile(file, []byte("HALVOD_LISTEN=:9443\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(sticky, "link")
	if err = os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	if err = os.Lchown(link, 1234, 1234); err != nil {
		t.Fatal(err)
	}
	if _, err = envfile.ReadFile(filepath.Join(link, "halvod.env")); err == nil || !strings.Contains(err.Error(), "symlink "+link+" is owned by UID 1234") {
		t.Fatalf("foreign symlink: %v", err)
	}
	if err = os.Lchown(link, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = envfile.ReadFile(filepath.Join(link, "halvod.env")); err != nil {
		t.Fatalf("root's symlink: %v", err)
	}

	// ACL on the file: the mode bits then read 0640 (the mask), which the
	// config and secret mode checks accept.
	if err = unix.Setxattr(file, "system.posix_acl_access", aclBlob(), 0); err != nil {
		t.Fatalf("setting a POSIX ACL (the test filesystem must support ACLs): %v", err)
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("ACL mask: %v %v", fi.Mode(), err)
	}
	if _, err = envfile.ReadFile(file); err == nil || !strings.Contains(err.Error(), "has a POSIX ACL") {
		t.Fatalf("file ACL: %v", err)
	}
	if _, err = envfile.ReadSecret(file, "", 4096); err == nil || !strings.Contains(err.Error(), "has a POSIX ACL") {
		t.Fatalf("secret ACL: %v", err)
	}
	if err = unix.Removexattr(file, "system.posix_acl_access"); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = envfile.ReadFile(file); err != nil {
		t.Fatalf("without the ACL: %v", err)
	}
	// ACL on a directory above the file.
	if err = unix.Setxattr(realDir, "system.posix_acl_access", aclBlob(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err = envfile.ReadFile(file); err == nil || !strings.Contains(err.Error(), "directory "+realDir+" has a POSIX ACL") {
		t.Fatalf("directory ACL: %v", err)
	}
}
