//go:build linux || darwin

package sftp

import "sync"

// readOnlyGate is the node's SFTP read-only mode (SPEC-0010 D29, D46;
// NodeSettings.sftp_read_only). Every namespace change and every
// publication holds the read lock while it checks the mode and runs, so
// SetReadOnly(true) returns only after each of them that saw the old mode
// has completed; nothing that starts later passes. Each switch to read-only
// starts a new epoch: a write handle remembers the epoch it was opened in
// and stays refused after a later switch, even when the mode is turned off
// again before its next WriteAt or Close.
type readOnlyGate struct {
	mu    sync.RWMutex
	on    bool
	epoch uint64
}

// SetReadOnly switches the node's SFTP read-only mode. It applies to every
// session, open ones included: later Filewrite, WriteAt, Close of a write
// handle, Setstat, Rename, PosixRename, Remove, Rmdir, Mkdir, Symlink and
// Link are refused with permission denied, and a write handle opened before
// the switch is discarded at Close without publishing. Reads keep working.
func (s *Server) SetReadOnly(on bool) {
	s.ro.mu.Lock()
	defer s.ro.mu.Unlock()
	if on && !s.ro.on {
		s.ro.epoch++
	}
	s.ro.on = on
}

// writeEpoch returns the epoch a new write handle is opened in, or
// errPermission in read-only mode.
func (s *Server) writeEpoch() (uint64, error) {
	s.ro.mu.RLock()
	defer s.ro.mu.RUnlock()
	if s.ro.on {
		return 0, errPermission
	}
	return s.ro.epoch, nil
}

// admitWrite admits one mutation. A handle passes the epoch it was opened
// in; a one-shot operation passes nil. On success the caller runs the
// mutation and then calls release; it must not call admitWrite again before
// (sync.RWMutex read locks do not nest under a waiting writer).
func (s *Server) admitWrite(opened *uint64) (release func(), err error) {
	s.ro.mu.RLock()
	if s.ro.on || (opened != nil && *opened != s.ro.epoch) {
		s.ro.mu.RUnlock()
		return nil, errPermission
	}
	return s.ro.mu.RUnlock, nil
}

// writable reports whether a handle opened in epoch may still write. It
// holds nothing afterwards: WriteAt only fills the handle's temporary file;
// its publication at Close is admitted by admitWrite.
func (s *Server) writable(opened uint64) bool {
	s.ro.mu.RLock()
	defer s.ro.mu.RUnlock()
	return !s.ro.on && opened == s.ro.epoch
}
