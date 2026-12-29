//go:build linux || darwin

package sftp

import (
	"context"
	"errors"
	iofs "io/fs"
	"math"
	"time"

	"github.com/pkg/sftp"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// Attribute flags of SFTP v3 (draft-ietf-secsh-filexfer-02 § 5). Every other
// bit, extended attributes included, is refused.
const (
	attrSize  = 0x1
	attrOwner = 0x2
	attrMode  = 0x4
	attrTimes = 0x8
	attrKnown = attrSize | attrOwner | attrMode | attrTimes
)

// attrChange is one validated setstat or fsetstat (SPEC-0003 D57).
type attrChange struct {
	size     int64
	hasSize  bool
	mode     iofs.FileMode
	hasMode  bool
	atime    time.Time
	mtime    time.Time
	hasTimes bool
}

// parseSetstat validates the attributes of r as a whole: a request with
// anything that cannot be applied changes nothing. Owner and group are
// accepted only as 0/0: stat reports no owner (no host data), which clients
// read as 0/0, so those are the values a client may hand back unchanged.
func parseSetstat(r *sftp.Request) (attrChange, error) {
	var c attrChange
	if r.Flags == 0 || r.Flags&^uint32(attrKnown) != 0 {
		return c, errUnsupported
	}
	want := 0
	for bit, n := range map[uint32]int{attrSize: 8, attrOwner: 8, attrMode: 4, attrTimes: 8} {
		if r.Flags&bit != 0 {
			want += n
		}
	}
	if len(r.Attrs) != want {
		return c, failure("malformed attributes")
	}
	a := r.Attributes()
	if a == nil {
		return c, failure("malformed attributes") // found by FuzzSFTPRequests
	}
	flags := r.AttrFlags()
	if flags.UidGid && (a.UID != 0 || a.GID != 0) {
		return c, errUnsupported
	}
	if flags.Permissions {
		mode := a.Mode &^ 0o170000
		if mode&^0o777 != 0 {
			return c, errUnsupported // setuid, setgid and sticky cannot be set
		}
		c.mode, c.hasMode = iofs.FileMode(mode), true
	}
	if flags.Acmodtime {
		c.atime, c.mtime, c.hasTimes = time.Unix(int64(a.Atime), 0), time.Unix(int64(a.Mtime), 0), true
	}
	if flags.Size {
		if a.Size > math.MaxInt64 {
			return c, errQuota
		}
		c.size, c.hasSize = int64(a.Size), true
	}
	return c, nil
}

// setstat applies size, mode and times (D57). The resize copies the file, so
// it runs outside the read-only gate like every other write; its publication
// is admitted on its own and brings mode and times with it, so a request that
// changes the size is applied as a whole or not at all.
func (h *handlers) setstat(r *sftp.Request) error {
	p := rel(r.Filepath)
	var c attrChange
	var root *fs.Root
	resize := false
	err := h.gated(r.Method, func(rt *fs.Root) (err error) {
		root = rt
		if err = h.need(h.ss.currentPerms().Update); err != nil {
			return err
		}
		if c, err = parseSetstat(r); err != nil {
			return err
		}
		release, err := h.holdPath(p)
		if err != nil {
			return err
		}
		defer release()
		for {
			w := h.ss.srv.writerFor(h.ss.info.ServerID, p)
			if w == nil {
				break
			}
			if done, err := h.setOnWriter(root, w, c); done || err != nil {
				return err
			}
		}
		if resize, err = h.checkEntry(root, p, c); err != nil || resize {
			return err
		}
		h.ss.srv.testHook("Setstat.free")
		return h.ss.applyAttrs(root, p, c)
	})
	if err != nil || !resize {
		return err
	}
	return h.resize(root, p, c)
}

// setOnWriter hands c to the open write handle of the path, whose publication
// brings it along (D46). It reports false when the handle took its values
// already or ended: then its path is free on return, and c is still to be
// applied. No later handle takes the path meanwhile (holdPath).
func (h *handlers) setOnWriter(root *fs.Root, w *writeStream, c attrChange) (done bool, err error) {
	if c.hasSize && !w.size.cut(c.size) {
		return false, errBeingWriten
	}
	// The handle of another session may fail and leave the old file, which
	// then has to have what was answered with success. In the own session the
	// change belongs to the upload (sftp put -p) and ends with it.
	if w.ss != h.ss {
		if err := h.ss.applyAttrs(root, w.path, c); err != nil && !errors.Is(err, errNoSuchFile) {
			return false, err
		}
	}
	h.ss.srv.testHook("Setstat.pending")
	if w.setPending(c) {
		return true, nil
	}
	// The handle publishes inside the read-only gate, or it was aborted: it
	// needs nothing that this request, also inside the gate, holds.
	h.ss.srv.testHook("Setstat.wait")
	select {
	case <-w.gone:
		return false, nil
	case <-h.ss.ctx.Done():
		return false, failure("session closed")
	}
}

// checkEntry refuses a request on an entry setstat never changes, before the
// first step, and reports whether the size really changes.
func (h *handlers) checkEntry(root *fs.Root, p string, c attrChange) (resize bool, err error) {
	e, err := root.Lstat(h.ss.ctx, p)
	if err != nil {
		return false, fsStatus(err)
	}
	if err := root.CheckDenied(h.ss.ctx, p, e.IsDir()); err != nil {
		return false, fsStatus(err)
	}
	switch {
	case e.Mode&0o170000 == 0o120000:
		return false, fsStatus(fs.ErrSymlinkRefused)
	case !e.IsRegular() && !e.IsDir():
		return false, fsStatus(fs.ErrNotRegular)
	case e.IsRegular() && e.Links != 1:
		return false, fsStatus(fs.ErrHardlinkRefused)
	}
	if !c.hasSize || c.size == e.Size {
		return false, nil
	}
	if !e.IsRegular() {
		return false, failure("not a regular file")
	}
	return true, nil
}

// applyAttrs sets the mode, then the times.
func (ss *session) applyAttrs(root *fs.Root, p string, c attrChange) error {
	var done []string
	if c.hasMode {
		if err := root.Chmod(ss.ctx, p, c.mode); err != nil {
			return ss.partly(p, done, "mode", err)
		}
		done = append(done, "mode")
	}
	ss.srv.testHook("Setstat.times")
	if c.hasTimes {
		if err := root.Chtimes(ss.ctx, p, c.atime, c.mtime); err != nil {
			return ss.partly(p, done, "times", err)
		}
	}
	return nil
}

// partly is the answer to a step that failed: the status of err when nothing
// was applied before it, else a failure, with the applied steps in the log.
func (ss *session) partly(p string, done []string, failed string, err error) error {
	if len(done) == 0 {
		return fsStatus(err)
	}
	ss.srv.logger.Warn("sftp setstat applied only in part", "session_id", ss.id, "server_id", ss.info.ServerID,
		"path", p, "applied", done, "failed", failed, "error", err.Error())
	return failure("attributes applied only in part")
}

// resize replaces the file by its first c.size bytes, followed by zero bytes
// when it grows, with the mode and the times of c if it has any. It is a write handle like any other: one per path, counted
// against the handle limit, streamed through fs with its reservation and
// quota, aborted with the session, published atomically. A server has one
// copy at a time (beginCopy); a resize next to another one is refused and does
// not wait.
func (h *handlers) resize(root *fs.Root, p string, c attrChange) error {
	ss, srv, size := h.ss, h.ss.srv, c.size
	epoch, err := srv.writeEpoch()
	if err != nil {
		return err
	}
	if known, _, _ := root.UsageState(); !known {
		return failure("disk usage unknown")
	}
	endCopy, err := srv.beginCopy(ss.ctx, ss.info.ServerID, 0)
	if err != nil {
		return err
	}
	defer endCopy()
	// Before any byte is copied: a few bytes of a request must not make the
	// node write up to the limit of the disk only to throw it away (S-06).
	if err := root.CheckSpace(ss.ctx, size); err != nil {
		return fsStatus(err)
	}
	if !ss.openHandle() {
		return errTooMany
	}
	w := newWriteStream(ss, root, p, epoch)
	w.setPending(c) // before the path is taken: what another session sets from then on is later
	// Every exit but a returned Close, a panic in Close included, aborts the
	// stream and frees the path. Close frees the handle slot once it began.
	closing, closed := false, false
	defer func() {
		if closed {
			return
		}
		w.abort()
		srv.unregisterWriter(w)
		if !closing {
			ss.closeHandle()
		}
	}()
	if err := h.registerWriter(w); err != nil {
		return err
	}
	srv.testHook("Setstat.registered")
	e, err := root.Lstat(ss.ctx, p) // again: now no other handle writes it
	if err != nil {
		return fsStatus(err)
	}
	if !e.IsRegular() {
		return failure("not a regular file")
	}
	w.mu.Lock() // a stat of the path finds the handle since registerWriter
	w.kind, w.keepMode = writeResize, e.Perm()
	w.existing, w.sourceSize, w.total, w.source = min(e.Size, size), e.Size, size, e.Identity
	w.size.set(w.existing, -1)
	w.mu.Unlock()
	w.keepPendingMode(e.Perm())
	if err := w.start(); err != nil {
		return err
	}
	// The first write returns once the kept bytes were copied, also when
	// there is nothing to add: Close, which holds the read-only gate, then
	// only publishes.
	zeros := make([]byte, 32<<10)
	for at := w.existing; ; {
		n, err := w.WriteAt(zeros[:min(int64(len(zeros)), size-at)], at)
		if err != nil {
			return err
		}
		if at += int64(n); at >= size {
			break
		}
	}
	closing = true
	err = w.Close()
	closed = true
	return err
}

// copyWait is how long the close of a handle waits for the copy of another
// file. fs ends a stream after 30 s without a byte, so a longer wait would
// only fail later and say less.
const copyWait = 20 * time.Second

// copySlot is the one place of a server for a copy of kept content.
type copySlot struct {
	taken chan struct{} // holds one value while a copy runs
	users int           // the copy and those who wait, guarded by Server.mu
}

// beginCopy takes the place of a server for a copy of content that stays, of a
// resize or of the close of a handle: such a copy writes up to the size of the
// file for a request of a few bytes, and two at a time need the space of both
// next to the old files. It waits up to wait, in the order of the calls, and
// answers errCopying after it.
func (s *Server) beginCopy(ctx context.Context, serverID string, wait time.Duration) (end func(), err error) {
	s.mu.Lock()
	slot := s.copying[serverID]
	if slot == nil {
		slot = &copySlot{taken: make(chan struct{}, 1)}
		s.copying[serverID] = slot
	}
	slot.users++
	s.mu.Unlock()
	leave := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if slot.users--; slot.users == 0 {
			delete(s.copying, serverID)
		}
	}
	end = func() {
		<-slot.taken
		leave()
	}
	select {
	case slot.taken <- struct{}{}:
		return end, nil
	default:
	}
	if wait > 0 {
		s.testHook("Copy.wait")
		timeout := time.NewTimer(wait)
		defer timeout.Stop()
		select {
		case slot.taken <- struct{}{}:
			return end, nil
		case <-timeout.C:
		case <-ctx.Done():
			leave()
			return nil, failure("session closed")
		}
	}
	leave()
	return nil, errCopying
}
