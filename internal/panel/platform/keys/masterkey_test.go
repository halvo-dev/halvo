package keys_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/platform/keys"
)

func writeKey(t *testing.T, dir string, n int, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, "master.key")
	if err := os.WriteFile(p, []byte(strings.Repeat("k", n)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// TASK-0135 review H1 (SPEC-0014 D5, D69; SPEC-0012 D42): the master key is
// read through envfile.ReadSecret. In $CREDENTIALS_DIRECTORY it is the
// credential master.key, which systemd hands a non-root unit as 0440 (with
// an ACL; TestSystemdPanelUpdate runs the real LoadCredential=): 0440 in a
// 0550 credentials directory loads. Elsewhere the secret-file rule holds:
// readable by others, a symlink or a wrong size is refused, a missing file
// matches fs.ErrNotExist.
func TestLoadMasterKeyCredential(t *testing.T) {
	creds := t.TempDir()
	p := writeKey(t, creds, keys.MasterKeySize, 0o440)
	if err := os.Chmod(creds, 0o550); err != nil { //nolint:gosec // systemd's credentials directory mode under test
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(creds, 0o700) }) //nolint:gosec // writable again for TempDir's cleanup
	t.Setenv(keys.EnvCredentialsDirectory, creds)
	k, err := keys.LoadMasterKey(p)
	if err != nil || k.Len() != keys.MasterKeySize {
		t.Fatalf("credential master.key 0440: %v", err)
	}

	t.Setenv(keys.EnvCredentialsDirectory, "")
	dir := t.TempDir()
	if _, err := keys.LoadMasterKey(writeKey(t, dir, keys.MasterKeySize, 0o600)); err != nil {
		t.Fatalf("0600 key file: %v", err)
	}
	for name, mode := range map[string]os.FileMode{"world-readable": 0o644, "world-writable": 0o606, "group-writable": 0o620} {
		if _, err := keys.LoadMasterKey(writeKey(t, t.TempDir(), keys.MasterKeySize, mode)); err == nil {
			t.Errorf("%s key file accepted", name)
		}
	}
	for _, n := range []int{keys.MasterKeySize - 1, keys.MasterKeySize + 1, 0} {
		if _, err := keys.LoadMasterKey(writeKey(t, t.TempDir(), n, 0o600)); err == nil {
			t.Errorf("%d-byte key accepted", n)
		}
	}
	link := filepath.Join(t.TempDir(), "master.key")
	if err := os.Symlink(filepath.Join(dir, "master.key"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.LoadMasterKey(link); err == nil {
		t.Error("a symlinked key file was accepted")
	}
	if _, err := keys.LoadMasterKey(filepath.Join(t.TempDir(), "missing", "master.key")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing key: %v", err)
	}
	if _, err := keys.LoadMasterKey(filepath.Join(t.TempDir(), "master.key")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing key file: %v", err)
	}
}
