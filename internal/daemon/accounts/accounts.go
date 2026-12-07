// Package accounts writes the account files and per-server machine IDs
// that server containers see (SPEC-0014 D9, D-SYS-05): <state>/etc/passwd
// and <state>/etc/group with root, the container user as "container" (home
// /home/container) and nobody, bind-mounted read-only at /etc/passwd and
// /etc/group, so tools that look up the user work; and a stable random
// 128-bit machine ID per server, mounted read-only at /etc/machine-id. The
// host's /etc/machine-id is never read or exposed (privacy, S-15/T-C08).
package accounts

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Container paths of the mounts.
const (
	PasswdTarget    = "/etc/passwd"
	GroupTarget     = "/etc/group"
	MachineIDTarget = "/etc/machine-id"
)

// nobodyID is the conventional overflow ID.
const nobodyID = 65534

// Files are the written account files and the machine-ID directory.
type Files struct {
	Passwd, Group string
	machineIDs    string
	mu            sync.Mutex // one machine ID per server, even when two creates race
}

// Write writes <stateDir>/etc/passwd and group for the container user
// uid:gid (rewritten only when the content changes, so the inode a running
// container has mounted stays the one it reads) and prepares
// <stateDir>/machine-id.
func Write(stateDir string, uid, gid uint32) (*Files, error) {
	if uid == 0 || gid == 0 {
		return nil, errors.New("accounts: the container user must not be root")
	}
	etc := filepath.Join(stateDir, "etc")
	f := &Files{Passwd: filepath.Join(etc, "passwd"), Group: filepath.Join(etc, "group"), machineIDs: filepath.Join(stateDir, "machine-id")}
	for _, dir := range []string{etc, f.machineIDs} {
		if err := os.MkdirAll(dir, 0755); err != nil { //nolint:gosec // world-readable on purpose: the files are mounted read-only into containers
			return nil, err
		}
		if err := os.Chmod(dir, 0755); err != nil { //nolint:gosec // as above
			return nil, err
		}
	}
	passwd, group := Content(uid, gid)
	if err := writeIfChanged(f.Passwd, passwd, 0644); err != nil {
		return nil, err
	}
	if err := writeIfChanged(f.Group, group, 0644); err != nil {
		return nil, err
	}
	return f, nil
}

// Content is the passwd and group text of D9.
func Content(uid, gid uint32) (passwd, group []byte) {
	u, g := strconv.FormatUint(uint64(uid), 10), strconv.FormatUint(uint64(gid), 10)
	p := "root:x:0:0:root:/root:/sbin/nologin\ncontainer:x:" + u + ":" + g + ":container:/home/container:/bin/sh\n"
	if uid != nobodyID {
		p += "nobody:x:65534:65534:nobody:/nonexistent:/sbin/nologin\n"
	}
	gr := "root:x:0:\ncontainer:x:" + g + ":\n"
	if gid != nobodyID {
		gr += "nobody:x:65534:\n"
	}
	return []byte(p), []byte(gr)
}

// Accounts are the host paths of the passwd and group files.
func (f *Files) Accounts() (passwd, group string) { return f.Passwd, f.Group }

// MachineID returns the path of the server's machine-ID file, creating it
// with 128 random bits on first use; an existing valid file is kept, so the
// ID is stable across container recreation and daemon restarts.
func (f *Files) MachineID(serverID string) (string, error) {
	if !ids.Valid(ids.Server, serverID) {
		return "", errors.New("accounts: invalid server ID")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	path := filepath.Join(f.machineIDs, serverID)
	if b, err := os.ReadFile(path); err == nil && ValidMachineID(b) { //nolint:gosec // daemon state, validated ID
		return path, nil
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	// systemd's format: 32 lower-case hex digits and a newline.
	if err := writeIfChanged(path, []byte(hex.EncodeToString(id[:])+"\n"), 0444); err != nil {
		return "", err
	}
	return path, nil
}

// RemoveMachineID deletes a deleted server's machine ID.
func (f *Files) RemoveMachineID(serverID string) error {
	if !ids.Valid(ids.Server, serverID) {
		return errors.New("accounts: invalid server ID")
	}
	err := os.Remove(filepath.Join(f.machineIDs, serverID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ValidMachineID accepts 32 lower-case hex digits and a newline, not all zero.
func ValidMachineID(b []byte) bool {
	if len(b) != 33 || b[32] != '\n' || bytes.Equal(b[:32], bytes.Repeat([]byte("0"), 32)) {
		return false
	}
	for _, c := range b[:32] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// writeIfChanged writes content atomically (internal/shared/atomicfile:
// temporary file, fsync, rename, directory fsync) unless path already holds
// it with mode. Before TASK-0231 the directory was not synced (GA-11), so a
// power loss after the rename could bring back the old file.
func writeIfChanged(path string, content []byte, mode os.FileMode) error {
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == mode {
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, content) { //nolint:gosec // daemon state
			return nil
		}
	}
	if err := atomicfile.WriteFile(path, content, atomicfile.Options{Perm: mode}); err != nil {
		return fmt.Errorf("accounts: %w", err)
	}
	return nil
}
