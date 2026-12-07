package accounts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0014 D9: root, the container user as "container" with home
// /home/container, and nobody.
func TestWriteAccounts(t *testing.T) {
	state := t.TempDir()
	f, err := Write(state, 988, 989)
	if err != nil {
		t.Fatal(err)
	}
	passwd, err := os.ReadFile(f.Passwd)
	if err != nil {
		t.Fatal(err)
	}
	group, _ := os.ReadFile(f.Group)
	if string(passwd) != "root:x:0:0:root:/root:/sbin/nologin\ncontainer:x:988:989:container:/home/container:/bin/sh\nnobody:x:65534:65534:nobody:/nonexistent:/sbin/nologin\n" {
		t.Fatalf("passwd %q", passwd)
	}
	if string(group) != "root:x:0:\ncontainer:x:989:\nnobody:x:65534:\n" {
		t.Fatalf("group %q", group)
	}
	if p, g := f.Accounts(); p != filepath.Join(state, "etc", "passwd") || g != filepath.Join(state, "etc", "group") {
		t.Fatal(p, g)
	}
	for _, p := range []string{f.Passwd, f.Group} {
		info, _ := os.Stat(p)
		if info.Mode().Perm() != 0644 {
			t.Fatalf("%s mode %v", p, info.Mode())
		}
	}
	// Unchanged content keeps the inode a running container has mounted.
	before, _ := os.Stat(f.Passwd)
	if _, err = Write(state, 988, 989); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(f.Passwd)
	if !os.SameFile(before, after) {
		t.Fatal("unchanged passwd rewritten")
	}
	// A changed --container-uid rewrites it.
	if _, err = Write(state, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f.Passwd); !strings.Contains(string(b), "container:x:1000:1000:") {
		t.Fatalf("passwd %q", b)
	}
	if _, err = Write(state, 0, 1); err == nil {
		t.Fatal("root container user accepted")
	}
	// A container user that is nobody has no duplicate entry.
	p, g := Content(65534, 65534)
	if strings.Count(string(p), ":65534:") != 1 || strings.Count(string(g), ":65534:") != 1 {
		t.Fatalf("%q %q", p, g)
	}
}

// D9 (S-15): each server has its own stable random 128-bit machine ID.
func TestMachineID(t *testing.T) {
	f, err := Write(t.TempDir(), 988, 988)
	if err != nil {
		t.Fatal(err)
	}
	a, b := ids.New(ids.Server), ids.New(ids.Server)
	pa, err := f.MachineID(a)
	if err != nil {
		t.Fatal(err)
	}
	ida, _ := os.ReadFile(pa) //nolint:gosec // test: the package's own file
	if !ValidMachineID(ida) {
		t.Fatalf("machine ID %q", ida)
	}
	again, _ := f.MachineID(a)
	if b2, _ := os.ReadFile(again); again != pa || string(b2) != string(ida) { //nolint:gosec // test: the package's own file
		t.Fatal("machine ID not stable")
	}
	pb, _ := f.MachineID(b)
	if idb, _ := os.ReadFile(pb); string(idb) == string(ida) { //nolint:gosec // test: the package's own file
		t.Fatal("two servers share a machine ID")
	}
	if info, _ := os.Stat(pa); info.Mode().Perm() != 0444 {
		t.Fatalf("mode %v", info.Mode())
	}
	// A damaged file is replaced.
	if err = os.Chmod(pa, 0644); err != nil { //nolint:gosec // test: a damaged file
		t.Fatal(err)
	}
	if err = os.WriteFile(pa, []byte("garbage"), 0644); err != nil { //nolint:gosec // test: a damaged file
		t.Fatal(err)
	}
	if _, err = f.MachineID(a); err != nil {
		t.Fatal(err)
	}
	if fixed, _ := os.ReadFile(pa); !ValidMachineID(fixed) { //nolint:gosec // test: the package's own file
		t.Fatalf("not repaired: %q", fixed)
	}
	for _, bad := range []string{"", "../x", "srv_" + strings.Repeat("a", 40), "/etc/machine-id"} {
		if _, err = f.MachineID(bad); err == nil {
			t.Fatalf("server ID %q accepted", bad)
		}
		if err = f.RemoveMachineID(bad); err == nil {
			t.Fatalf("remove %q accepted", bad)
		}
	}
	if err = f.RemoveMachineID(a); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(pa); !os.IsNotExist(err) {
		t.Fatal("machine ID kept after removal")
	}
	if err = f.RemoveMachineID(a); err != nil {
		t.Fatal("second removal", err)
	}
}

func TestValidMachineID(t *testing.T) {
	for in, want := range map[string]bool{"0123456789abcdef0123456789abcdef\n": true, "0123456789ABCDEF0123456789abcdef\n": false, strings.Repeat("0", 32) + "\n": false, "0123456789abcdef0123456789abcdef": false, "": false} {
		if ValidMachineID([]byte(in)) != want {
			t.Errorf("%q", in)
		}
	}
}
