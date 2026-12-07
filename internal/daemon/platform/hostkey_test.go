package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
)

// AC-32 (S6): the host key is created once (0600, a 32-byte seed), the same
// key and fingerprint come back after a restart, and a wider mode, a wrong
// size or a symlink is refused, never repaired.
// AC: SPEC-0003 AC-32
func TestHostKeyCreatedOnceAndChecked(t *testing.T) {
	dir := t.TempDir()
	first, err := HostKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first.PublicKey().Type() != ssh.KeyAlgoED25519 {
		t.Fatal(first.PublicKey().Type())
	}
	path := filepath.Join(dir, HostKeyName)
	st, err := os.Lstat(path)
	if err != nil || st.Mode().Perm() != 0o600 || st.Size() != 32 {
		t.Fatal(st.Mode(), st.Size(), err)
	}
	again, err := HostKey(dir)
	if err != nil || ssh.FingerprintSHA256(again.PublicKey()) != ssh.FingerprintSHA256(first.PublicKey()) {
		t.Fatal("key changed after a restart", err)
	}
	if err = os.Chmod(path, 0o644); err != nil { //nolint:gosec // a deliberately wider mode is the case under test
		t.Fatal(err)
	}
	if _, err = HostKey(dir); !errors.Is(err, ErrHostKey) {
		t.Fatal("wider mode accepted", err)
	}
	if st, _ = os.Lstat(path); st.Mode().Perm() != 0o644 {
		t.Fatal("mode repaired")
	}
	if err = os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, make([]byte, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = HostKey(dir); !errors.Is(err, ErrHostKey) {
		t.Fatal("wrong size accepted", err)
	}
	link := t.TempDir()
	if err = os.Symlink(path, filepath.Join(link, HostKeyName)); err != nil {
		t.Fatal(err)
	}
	if _, err = HostKey(link); !errors.Is(err, ErrHostKey) {
		t.Fatal("symlink accepted", err)
	}
}

// Review S4: a crash at any creation step leaves either no key or the whole
// key, never a partial one; the next start succeeds.
func TestHostKeyCreationIsCrashSafe(t *testing.T) {
	defer func() { hostKeyHook = func(string) error { return nil } }()
	for _, step := range []string{"written", "published"} {
		dir := t.TempDir()
		crash := errors.New("crash")
		hostKeyHook = func(s string) error {
			if s == step {
				return crash
			}
			return nil
		}
		if _, err := HostKey(dir); !errors.Is(err, crash) {
			t.Fatal(step, err)
		}
		hostKeyHook = func(string) error { return nil }
		if st, err := os.Lstat(filepath.Join(dir, HostKeyName)); err == nil && st.Size() != 32 {
			t.Fatal(step, "partial key under the final name", st.Size())
		}
		if _, err := HostKey(dir); err != nil {
			t.Fatal(step, "restart after the crash failed", err)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 {
			t.Fatal(step, "temporary file left", entries)
		}
	}
	// A process crash leaves the partial temporary file: the next start
	// removes it and creates the key.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, HostKeyName+".tmp"), []byte("par"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := HostKey(dir); err != nil {
		t.Fatal("leftover temporary file blocked the start", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatal("temporary file left", entries)
	}
	// A partial key (e.g. written by an older daemon) is refused at start.
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, HostKeyName), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := HostKey(dir); !errors.Is(err, ErrHostKey) {
		t.Fatal("partial key accepted", err)
	}
}
