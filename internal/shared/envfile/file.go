package envfile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/halvo/halvo/internal/shared/secret"
	"golang.org/x/sys/unix"
)

// ErrUnsafeFile matches every refusal of the D43 file checks: a config or
// secret file, or a directory above one, that someone besides root and the
// service user could change (or, for a secret, read).
var ErrUnsafeFile = errors.New("envfile: unsafe file")

// CredentialPrefix names a systemd credential (LoadCredential=) instead of
// a path in a secret option (D5).
const CredentialPrefix = "credential:" //nolint:gosec // a prefix, not a credential

var credentialName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// identity is the process view the checks apply to (D43): on a host the
// service user, in a container the UIDs the process sees.
type identity struct{ uid, gid uint32 }

func self() identity {
	return identity{uid: uint32(os.Geteuid()), gid: uint32(os.Getegid())} //nolint:gosec // IDs are 32-bit
}

type kind int

const (
	configFile kind = iota
	secretFile
)

// ReadFile reads and parses an env file after the D43 checks: a regular
// file (no symlink), owned by root or the service user and not writable by
// group or others, in directories only root or the service user can change.
func ReadFile(path string) ([]Entry, error) {
	data, err := readChecked(path, configFile, MaxBytes, self())
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// ResolveSecret maps a secret reference to a path: "credential:<name>" is
// <name> in credentialsDir ($CREDENTIALS_DIRECTORY of systemd
// LoadCredential=), anything else must be a clean absolute path.
func ResolveSecret(ref, credentialsDir string) (string, error) {
	if name, ok := strings.CutPrefix(ref, CredentialPrefix); ok {
		if !credentialName.MatchString(name) || name == "." || name == ".." {
			return "", fmt.Errorf("envfile: invalid credential name %q", name)
		}
		if credentialsDir == "" || !filepath.IsAbs(credentialsDir) {
			return "", fmt.Errorf("envfile: %s%s needs $CREDENTIALS_DIRECTORY (systemd LoadCredential=)", CredentialPrefix, name)
		}
		return filepath.Join(credentialsDir, name), nil
	}
	if !filepath.IsAbs(ref) || filepath.Clean(ref) != ref {
		return "", errors.New("envfile: a secret file must be a clean absolute path or credential:<name>")
	}
	return ref, nil
}

// ReadSecret reads a secret file named by ref (ResolveSecret) of at most
// maxBytes after the D43 checks for secrets: like a config file, and in
// addition readable by nobody but the owner and, when group-readable, the
// service user's own group. A "credential:<name>" ref is read under the
// rule for the systemd-managed credentials directory instead
// (readCredential).
func ReadSecret(ref, credentialsDir string, maxBytes int) (secret.Secret, error) {
	path, err := ResolveSecret(ref, credentialsDir)
	if err != nil {
		return secret.Secret{}, err
	}
	var data []byte
	if name, ok := strings.CutPrefix(ref, CredentialPrefix); ok {
		data, err = readCredential(credentialsDir, name, maxBytes, self())
	} else {
		data, err = readChecked(path, secretFile, maxBytes, self())
	}
	if err != nil {
		return secret.Secret{}, err
	}
	s := secret.FromBytes(data)
	clear(data)
	return s, nil
}

func readChecked(path string, k kind, maxBytes int, id identity) ([]byte, error) {
	if !filepath.IsAbs(path) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		path = abs
	}
	// The directories are resolved first, following only symlinks owned by
	// root or the service user, so the checks see the real ancestors; the
	// file itself is opened without following a symlink.
	dir, err := resolveDir(filepath.Dir(path), id)
	if err != nil {
		return nil, err
	}
	if err = checkDirs(dir, id); err != nil {
		return nil, err
	}
	target := filepath.Join(dir, filepath.Base(path))
	f, err := os.OpenFile(target, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // operator-configured path, checked below (D43)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: %s is a symlink", ErrUnsafeFile, path)
		}
		return nil, fmt.Errorf("envfile: %w", err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("envfile: %w", err)
	}
	if err = checkFile(path, fi, k, id); err != nil {
		return nil, err
	}
	// POSIX ACLs can grant access the mode bits do not show (review L5).
	if acl, err := fileHasACL(f); err != nil || acl {
		if err != nil {
			return nil, fmt.Errorf("envfile: %s: reading ACLs: %w", path, err)
		}
		return nil, fmt.Errorf("%w: %s has a POSIX ACL; remove it (setfacl -b)", ErrUnsafeFile, path)
	}
	return readLimited(f, path, maxBytes)
}

func readLimited(f *os.File, path string, maxBytes int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return nil, fmt.Errorf("envfile: %s: %w", path, err)
	}
	if len(data) > maxBytes {
		clear(data)
		return nil, fmt.Errorf("envfile: %s is larger than %d bytes", path, maxBytes)
	}
	return data, nil
}

// readCredential reads the systemd credential name (validated by
// ResolveSecret: one path component, no dots-only name) from
// credentialsDir. For a non-root unit, systemd's LoadCredential= creates
// the directory as root:root 0550 and each file as root:root 0440, both
// with a POSIX ACL that grants the unit user read access, so the D43 secret
// rule (no ACL, no group read by a foreign group) would refuse every
// credential. The directory is managed by systemd, so it is trusted under
// a narrower rule (checkCredentialDir, checkCredentialFile) that accepts
// the ACL and a root-group read; the directories above it keep the full
// D43 rule. The file is opened relative to the opened directory without
// following a symlink, so it is a direct child of the directory checked.
func readCredential(credentialsDir, name string, maxBytes int, id identity) ([]byte, error) {
	dir, err := resolveDir(credentialsDir, id)
	if err != nil {
		return nil, err
	}
	if parent := filepath.Dir(dir); parent != dir {
		if err = checkDirs(parent, id); err != nil {
			return nil, err
		}
	}
	d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0) //nolint:gosec // $CREDENTIALS_DIRECTORY, checked below
	if err != nil {
		return nil, fmt.Errorf("envfile: credentials directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	dfi, err := d.Stat()
	if err != nil {
		return nil, fmt.Errorf("envfile: %w", err)
	}
	if err = checkCredentialDir(dir, dfi, id); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	f, err := openAt(d, name)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: credential %s is a symlink", ErrUnsafeFile, path)
		}
		return nil, fmt.Errorf("envfile: credential %s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("envfile: %w", err)
	}
	if err = checkCredentialFile(path, fi, id); err != nil {
		return nil, err
	}
	return readLimited(f, path, maxBytes)
}

// openAt opens name in the directory d without following a symlink and
// without blocking on a FIFO.
func openAt(d *os.File, name string) (*os.File, error) {
	raw, err := d.SyscallConn()
	if err != nil {
		return nil, err
	}
	fd, oerr := -1, error(nil)
	if err = raw.Control(func(dfd uintptr) {
		fd, oerr = unix.Openat(int(dfd), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	}); err != nil {
		return nil, err
	}
	if oerr != nil {
		return nil, &fs.PathError{Op: "openat", Path: name, Err: oerr}
	}
	return os.NewFile(uintptr(fd), name), nil
}

// checkCredentialDir is the rule for $CREDENTIALS_DIRECTORY: a directory
// owned by root (as systemd creates it) or the service user, writable by
// nobody else. A sticky bit is no excuse here, and an ACL is accepted: it
// cannot grant write access unseen, because with an ACL the group bits
// show its mask.
func checkCredentialDir(dir string, fi fs.FileInfo, id identity) error {
	if !fi.IsDir() {
		return fmt.Errorf("%w: credentials directory %s is not a directory", ErrUnsafeFile, dir)
	}
	uid, _, ok := owner(fi)
	if !ok {
		return fmt.Errorf("%w: %s: no owner information", ErrUnsafeFile, dir)
	}
	if uid != 0 && uid != id.uid {
		return fmt.Errorf("%w: credentials directory %s is owned by UID %d, not by root or the service user", ErrUnsafeFile, dir, uid)
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("%w: credentials directory %s is writable by group or others (mode %04o)", ErrUnsafeFile, dir, perm)
	}
	return nil
}

// checkCredentialFile is the rule for one credential: a regular file owned
// by root or the service user, not writable by group or others, not
// readable by others, and group-readable only by root's group or the
// service user's. Its ACL is accepted (see checkCredentialDir).
func checkCredentialFile(path string, fi fs.FileInfo, id identity) error {
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: credential %s is not a regular file", ErrUnsafeFile, path)
	}
	uid, gid, ok := owner(fi)
	if !ok {
		return fmt.Errorf("%w: %s: no owner information", ErrUnsafeFile, path)
	}
	if uid != 0 && uid != id.uid {
		return fmt.Errorf("%w: credential %s is owned by UID %d, not by root or the service user", ErrUnsafeFile, path, uid)
	}
	perm := fi.Mode().Perm()
	switch {
	case perm&0o022 != 0:
		return fmt.Errorf("%w: credential %s is writable by group or others (mode %04o)", ErrUnsafeFile, path, perm)
	case perm&0o007 != 0:
		return fmt.Errorf("%w: credential %s is readable by others (mode %04o)", ErrUnsafeFile, path, perm)
	case perm&0o070 != 0 && gid != 0 && gid != id.gid:
		return fmt.Errorf("%w: credential %s is readable by group %d besides root and the service user (mode %04o)", ErrUnsafeFile, path, gid, perm)
	}
	return nil
}

// maxSymlinks bounds resolveDir like the kernel's MAXSYMLINKS.
const maxSymlinks = 40

// resolveDir resolves dir (absolute) component by component like the
// kernel, but follows a symlink only if root or the service user owns it:
// otherwise whoever owns a symlink in a sticky directory such as /tmp would
// pick the directory the checks then approve (review L4; the rule of
// fs.protected_symlinks).
func resolveDir(dir string, id identity) (string, error) {
	resolved := "/"
	rest := strings.Split(dir, "/")
	for hops := 0; len(rest) > 0; {
		c := rest[0]
		rest = rest[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, c)
		fi, err := os.Lstat(next)
		if err != nil {
			return "", fmt.Errorf("envfile: %w", err)
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if hops++; hops > maxSymlinks {
			return "", fmt.Errorf("%w: too many symlinks in %s", ErrUnsafeFile, dir)
		}
		uid, _, ok := owner(fi)
		if !ok || uid != 0 && uid != id.uid {
			return "", fmt.Errorf("%w: symlink %s is owned by UID %d, not by root or the service user", ErrUnsafeFile, next, uid)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", fmt.Errorf("envfile: %w", err)
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return resolved, nil
}

func owner(fi fs.FileInfo) (uid, gid uint32, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return st.Uid, st.Gid, true
}

// checkFile applies D43 to one opened file.
func checkFile(path string, fi fs.FileInfo, k kind, id identity) error {
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrUnsafeFile, path)
	}
	uid, gid, ok := owner(fi)
	if !ok {
		return fmt.Errorf("%w: %s: no owner information", ErrUnsafeFile, path)
	}
	if uid != 0 && uid != id.uid {
		return fmt.Errorf("%w: %s is owned by UID %d, not by root or the service user", ErrUnsafeFile, path, uid)
	}
	perm := fi.Mode().Perm()
	if perm&0o022 != 0 {
		return fmt.Errorf("%w: %s is writable by group or others (mode %04o)", ErrUnsafeFile, path, perm)
	}
	if k == secretFile {
		if perm&0o007 != 0 {
			return fmt.Errorf("%w: secret file %s is readable by others (mode %04o)", ErrUnsafeFile, path, perm)
		}
		if perm&0o070 != 0 && gid != id.gid {
			return fmt.Errorf("%w: secret file %s is readable by group %d besides the service user (mode %04o)", ErrUnsafeFile, path, gid, perm)
		}
	}
	return nil
}

// checkDirs applies D43 to dir and every directory above it: owned by root
// or the service user and not writable by group or others unless sticky
// (as /tmp).
func checkDirs(dir string, id identity) error {
	for {
		fi, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("envfile: %w", err)
		}
		if err = checkDir(dir, fi, id); err != nil {
			return err
		}
		if acl, err := dirHasACL(dir); err != nil || acl {
			if err != nil {
				return fmt.Errorf("envfile: %s: reading ACLs: %w", dir, err)
			}
			return fmt.Errorf("%w: directory %s has a POSIX ACL; remove it (setfacl -b)", ErrUnsafeFile, dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func checkDir(dir string, fi fs.FileInfo, id identity) error {
	if !fi.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrUnsafeFile, dir)
	}
	uid, _, ok := owner(fi)
	if !ok {
		return fmt.Errorf("%w: %s: no owner information", ErrUnsafeFile, dir)
	}
	if uid != 0 && uid != id.uid {
		return fmt.Errorf("%w: directory %s is owned by UID %d, not by root or the service user", ErrUnsafeFile, dir, uid)
	}
	if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&fs.ModeSticky == 0 {
		return fmt.Errorf("%w: directory %s is writable by group or others (mode %04o)", ErrUnsafeFile, dir, fi.Mode().Perm())
	}
	return nil
}
