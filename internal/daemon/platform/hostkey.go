package platform

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
)

// HostKeyName is the SFTP host key file in the state directory (SPEC-0003
// § 5.1, S6).
const HostKeyName = "sftp_host_ed25519_key"

// ErrHostKey is a host key file that fails its checks (wider mode, wrong
// size, not a regular file); the daemon refuses to start SFTP with it.
var ErrHostKey = errors.New("halvod: SFTP host key file invalid")

// HostKey loads the node's Ed25519 SFTP host key from stateDir, creating it
// once, crash safe (review S4): the 32-byte seed is written to a temporary
// file (mode 0600) and fsynced, published under the final name with a
// no-replace link, and the directory is fsynced. A crash at any point leaves
// either no key (the next start creates one) or the complete key; the
// temporary file of an interrupted creation is removed at the next start.
// An existing key with a mode wider than 0600, a size other than 32 bytes or
// another type is refused, never repaired.
func HostKey(stateDir string) (ssh.Signer, error) {
	path := filepath.Join(stateDir, HostKeyName)
	seed, err := readHostKey(path)
	if errors.Is(err, os.ErrNotExist) {
		seed, err = createHostKey(stateDir, path)
		if errors.Is(err, os.ErrExist) { // a concurrent creator won
			seed, err = readHostKey(path)
		}
	}
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHostKey, err)
	}
	return signer, nil
}

// hostKeyHook injects crashes between the creation steps in tests.
var hostKeyHook = func(string) error { return nil }

func readHostKey(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&^0o600 != 0 || st.Size() != ed25519.SeedSize {
		return nil, ErrHostKey
	}
	f, err := os.OpenFile(path, os.O_RDONLY|nofollow, 0) //nolint:gosec // the daemon's own state file
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHostKey, err)
	}
	defer func() { _ = f.Close() }()
	seed := make([]byte, ed25519.SeedSize+1)
	n, err := io.ReadFull(f, seed)
	if n != ed25519.SeedSize || !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, ErrHostKey
	}
	return seed[:ed25519.SeedSize], nil
}

func createHostKey(dir, path string) ([]byte, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := io.ReadFull(randReader, seed); err != nil {
		return nil, err
	}
	tmp := path + ".tmp"
	// A temporary file is ours (the state directory is daemon-only): one
	// left by a crash is removed before the next attempt.
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|nofollow, 0o600) //nolint:gosec // the daemon's own state file
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp) }()
	_, err = f.Write(seed)
	if err == nil {
		err = f.Chmod(0o600) // umask-independent
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = hostKeyHook("written")
	}
	if err != nil {
		return nil, err
	}
	// No-replace publication: the final name appears only complete.
	if err = os.Link(tmp, path); err != nil {
		return nil, err
	}
	if err = hostKeyHook("published"); err != nil {
		return nil, err
	}
	if err = syncDir(dir); err != nil {
		return nil, err
	}
	return seed, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the state directory
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
