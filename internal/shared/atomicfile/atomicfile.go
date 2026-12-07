// Package atomicfile is the one way to replace a file without exposing a
// partial write (GA-11): the data goes to a new temporary file in the same
// directory (O_EXCL, inside an os.Root, so never through a symlink), which
// is chmodded, optionally chowned, fsynced and closed, then renamed over the
// target, and finally the directory is fsynced so that the rename survives a
// power loss. On any error the temporary file is removed and the target is
// unchanged.
//
// Names must come from operator configuration or validated internal
// identifiers, never from tenant input (S-12); tenant files go through
// internal/daemon/fs.
package atomicfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
)

// Owner is the owner a written file gets.
type Owner struct{ UID, GID int }

// Options configure a write.
type Options struct {
	// Perm is the mode of the written file, set exactly (no umask).
	Perm os.FileMode
	// Owner, when not nil, is set on the file before the rename.
	Owner *Owner
	// MkdirPerm, when not 0, creates missing parent directories with this
	// mode (WriteFile only).
	MkdirPerm os.FileMode
	// BeforeRename runs once the data is durable, right before the rename
	// (a crash-injection seam for tests); an error aborts the write.
	BeforeRename func() error
	// Volatile skips both fsyncs: for a file that need not survive a
	// crash (a short-lived answer), where readers must only never see a
	// partial file.
	Volatile bool
	// SyncDir, when not nil, replaces the directory fsync after the rename
	// (a fault-injection seam for tests).
	SyncDir func(dir *os.File) error
}

// ErrNotDurable wraps a failure after the rename: the new file is in place
// but the directory was not synced, so the rename may not survive a power
// loss. A caller must not treat the write as committed.
var ErrNotDurable = errors.New("atomicfile: the rename is not durable")

// The file system steps; the tests inject faults and count directory syncs.
var (
	writeData = (*os.File).Write
	syncFile  = (*os.File).Sync
	syncDir   = (*os.File).Sync
)

// Write replaces name inside dir with data of mode perm.
func Write(dir *os.Root, name string, data []byte, perm os.FileMode) error {
	return WriteWith(dir, name, data, Options{Perm: perm})
}

// WriteWith replaces name inside dir with data as o says. name is a
// slash-separated path inside dir; its directory must exist.
func WriteWith(dir *os.Root, name string, data []byte, o Options) error {
	parent, base := path.Split(name)
	if base == "" || base == "." || base == ".." {
		return errors.New("atomicfile: invalid file name")
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmp := parent + "." + base + "." + hex.EncodeToString(rnd[:]) + ".tmp"
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = dir.Remove(tmp)
		}
	}()
	_, err = writeData(f, data)
	if err == nil {
		err = f.Chmod(o.Perm)
	}
	if err == nil && o.Owner != nil {
		err = f.Chown(o.Owner.UID, o.Owner.GID)
	}
	if err == nil && !o.Volatile {
		err = syncFile(f)
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if o.BeforeRename != nil {
		if err := o.BeforeRename(); err != nil {
			return err
		}
	}
	if err := dir.Rename(tmp, name); err != nil {
		return err
	}
	renamed = true
	if o.Volatile {
		return nil
	}
	if parent == "" {
		parent = "."
	}
	d, err := dir.Open(parent)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotDurable, err)
	}
	sync := syncDir
	if o.SyncDir != nil {
		sync = o.SyncDir
	}
	if err := errors.Join(sync(d), d.Close()); err != nil {
		return fmt.Errorf("%w: %w", ErrNotDurable, err)
	}
	return nil
}

// WriteFile replaces the file at p (operator configuration or an internal
// path) with data as o says.
func WriteFile(p string, data []byte, o Options) error {
	dir := filepath.Dir(p)
	if o.MkdirPerm != 0 {
		if err := os.MkdirAll(dir, o.MkdirPerm); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return WriteWith(root, filepath.Base(p), data, o)
}
