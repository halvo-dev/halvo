//go:build linux || darwin

package sftp

import (
	"errors"
	"io"
	iofs "io/fs"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// errAborted ends the fs stream of an aborted write handle; fs then removes
// its temporary file and keeps the old destination.
var errAborted = errors.New("sftp: write aborted")

// writeKind is how a write handle reaches fs.
type writeKind int

const (
	writeCreate    writeKind = iota // new file: fs.Create with SizeUnknown
	writeTruncate                   // TRUNC on an existing file: fs.WriteFile
	writeAppend                     // APPEND: existing content first, then the writes
	writeResume                     // no TRUNC/APPEND: existing content first, then the writes from its end
	writeOverwrite                  // no TRUNC/APPEND, first write at 0: the writes, then the rest of the existing content
	writeResize                     // setstat size: the kept bytes first, then zero bytes (D57)
)

// firstWriteWait is how long the first write to reach a handle without TRUNC
// waits for an earlier one. pkg/sftp hands the writes of a client to several
// workers, so the second one may come first, and the offset of the first
// decides how the handle writes.
const firstWriteWait = 100 * time.Millisecond

// writeStream is one open write handle (D14, D46). Writes reach fs in offset
// order through a pipe; writes ahead of the next offset wait in a bounded
// reorder window whose bytes count against the session and node budgets.
// At most one write handle exists per path per server.
type writeStream struct {
	srv  *Server
	ss   *session
	root *fs.Root
	key  string
	path string
	kind writeKind
	// epoch is the read-only epoch the handle was opened in (readOnlyGate).
	epoch uint64

	mu       sync.Mutex
	started  bool
	existing int64 // bytes of the existing file to keep (append, resume, resize)
	// sourceSize is the size of the existing file when a resize keeps less.
	sourceSize int64
	source     fs.Identity   // the existing file when the handle was opened
	pin        io.Closer     // holds that file open until the handle ends (pinSource)
	final      atomic.Int64  // the size of the new file once a kept rest is copied (fs.FinalSizer)
	total      int64         // final size of a resize, reserved before the first byte
	keepMode   iofs.FileMode // mode of the replaced file (0 = FileMode)
	shift      int64         // added to client offsets (append relative to the end)
	next       int64         // next file offset the stream expects
	pending    map[int64][]byte
	parkedAt   map[int64]time.Time // when each pending chunk was parked
	ahead      int64               // bytes in pending
	progress   chan struct{}       // closed and replaced whenever next advances
	pw         *io.PipeWriter
	result     chan error
	fsErr      error
	waited     bool
	err        error // sticky: the handle is aborted
	closed     bool
	modeMu     sync.Mutex    // guards attrs and taken (read by fs at publication)
	attrs      attrChange    // pending mode and times
	taken      bool          // attrs were handed over or the handle ended: nothing can be added
	gone       chan struct{} // closed once the handle left its path
	size       streamSize
	resume     bool        // a write at the end of the existing content waits (startAtLocked)
	oldestT    *time.Timer // fires when the oldest parked chunk reaches BufferStall
}

func writerKey(serverID, p string) string { return serverID + "\x00" + p }

// writerFor returns the open write handle of a path of a server, if any.
func (s *Server) writerFor(serverID, p string) *writeStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writers[writerKey(serverID, p)]
}

func (s *Server) streamsOf(ss *session) []*writeStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*writeStream
	for _, w := range s.writers {
		if w.ss == ss {
			out = append(out, w)
		}
	}
	return out
}

func (s *Server) unregisterWriter(w *writeStream) {
	s.mu.Lock()
	if s.writers[w.key] == w {
		delete(s.writers, w.key)
		close(w.gone)
	}
	s.mu.Unlock()
}

// holdPath keeps new write handles, and other setstats, off a path until
// release is called: a setstat then knows every handle its change has to
// reach. It is held for metadata only, never while content is copied.
func (h *handlers) holdPath(p string) (release func(), err error) {
	ss, srv := h.ss, h.ss.srv
	key := writerKey(ss.info.ServerID, p)
	for {
		srv.mu.Lock()
		held := srv.held[key]
		if held == nil {
			mine := make(chan struct{})
			srv.held[key] = mine
			srv.mu.Unlock()
			return func() {
				srv.mu.Lock()
				delete(srv.held, key)
				srv.mu.Unlock()
				close(mine)
			}, nil
		}
		srv.mu.Unlock()
		select {
		case <-held:
		case <-ss.ctx.Done():
			return nil, failure("session closed")
		}
	}
}

func newWriteStream(ss *session, root *fs.Root, p string, epoch uint64) *writeStream {
	w := &writeStream{srv: ss.srv, ss: ss, root: root, key: writerKey(ss.info.ServerID, p), path: p, epoch: epoch, pending: map[int64][]byte{}, parkedAt: map[int64]time.Time{}, progress: make(chan struct{}), gone: make(chan struct{})}
	w.size.set(-1, -1) // no size matches until the kind of the handle is known
	return w
}

// registerWriter makes w the one write handle of its path (D46).
// A closed session registers no writer (TASK-0426): close sets ss.closed
// before it collects streamsOf under srv.mu, so a writer registered after
// that collection would never be aborted. Checking ss.closed under srv.mu
// (lock order srv.mu, then ss.mu) orders the registration before the
// collection or refuses it.
// It waits for a setstat of the path under way (holdPath), so the caller must
// not hold the read-only gate.
func (h *handlers) registerWriter(w *writeStream) error {
	ss, srv := h.ss, h.ss.srv
	srv.testHook("Filewrite.register")
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for held := srv.held[w.key]; held != nil; held = srv.held[w.key] {
		srv.mu.Unlock()
		srv.testHook("Filewrite.wait")
		select {
		case <-held:
		case <-ss.ctx.Done():
		}
		srv.mu.Lock()
		if ss.ctx.Err() != nil {
			return failure("session closed")
		}
	}
	ss.mu.Lock()
	closed := ss.closed
	ss.mu.Unlock()
	if closed {
		return failure("session closed")
	}
	if srv.writers[w.key] != nil {
		return errBeingWriten
	}
	srv.writers[w.key] = w
	return nil
}

// Filewrite opens a write handle (§ 5.7 rows open write): a new file needs
// files.create, every other open of an existing file files.update; a path
// that already has an open write handle on this server is refused (D46).
// In read-only mode every open for writing is refused (SPEC-0010 D29).
func (h *handlers) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	ss, srv := h.ss, h.ss.srv
	epoch, err := srv.writeEpoch()
	if err != nil {
		return nil, err
	}
	root, err := h.root()
	if err != nil {
		return nil, err
	}
	p := rel(r.Filepath)
	if p == "." {
		return nil, failure("not a regular file or directory")
	}
	flags := r.Pflags()
	perms := ss.currentPerms()
	if known, _, _ := root.UsageState(); !known {
		return nil, failure("disk usage unknown") // every write would be refused
	}
	// SPEC-0014 D15: refused at open, before a handle exists (fs checks the
	// write again when it starts).
	if err := root.CheckDenied(ss.ctx, p, false); err != nil {
		return nil, fsStatus(err)
	}
	// Refused before the path is taken: a handle that a user may not open must
	// not get between the file and the requests of others.
	if _, _, err := h.openKind(root, p, flags, perms); err != nil {
		return nil, err
	}
	if !ss.openHandle() {
		return nil, errTooMany
	}
	w := newWriteStream(ss, root, p, epoch)
	if err := h.registerWriter(w); err != nil {
		ss.closeHandle()
		return nil, err
	}
	// Every exit without a handle, a panic included, aborts the stream
	// (removing a started temporary file), frees the path and the slot.
	handed := false
	defer func() {
		if !handed {
			w.abort()
			srv.unregisterWriter(w)
			ss.closeHandle()
		}
	}()
	srv.testHook("Filewrite")
	kind, e, err := h.openKind(root, p, flags, perms) // again: now no other handle writes it
	if err != nil {
		return nil, err
	}
	if (kind == writeAppend || kind == writeResume) && e.Size > 0 {
		if e, err = w.pinSource(e); err != nil {
			return nil, err
		}
	}
	w.mu.Lock() // a stat of the path finds the handle since registerWriter
	w.kind = kind
	if kind != writeCreate {
		w.keepMode = e.Perm()
	}
	if kind == writeAppend || kind == writeResume {
		w.existing, w.source = e.Size, e.Identity
	}
	if kind == writeResume {
		w.size.set(0, e.Size)
	} else {
		w.size.set(w.existing, -1)
	}
	w.mu.Unlock()
	if kind == writeCreate || kind == writeTruncate {
		if err := w.start(); err != nil {
			return nil, err
		}
	}
	srv.testHook("Filewrite.started")
	handed = true
	return w, nil
}

// pinSource holds the existing file open, as a handle of its own, until the
// upload ends and returns its entry. A file system gives the number of a deleted
// file to the next one at once; while this one is open, another file at the path
// has another identity (openSource).
func (w *writeStream) pinSource(e fs.Entry) (fs.Entry, error) {
	w.srv.testHook("pinSource")
	f, err := w.root.Open(w.ss.ctx, w.path, max(e.Size, w.root.QuotaBytes(), 1))
	if err != nil {
		return e, fsStatus(err)
	}
	if !w.ss.openHandle() {
		_ = f.Close()
		return e, errTooMany
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pin = f
	return f.Stat(), nil
}

// unpinLocked closes the file of pinSource.
func (w *writeStream) unpinLocked() {
	if w.pin != nil {
		_ = w.pin.Close()
		w.pin = nil
		w.ss.closeHandle()
	}
}

// openKind decides how an open for writing reaches the file, or refuses it.
func (h *handlers) openKind(root *fs.Root, p string, flags sftp.FileOpenFlags, perms Perms) (writeKind, fs.Entry, error) {
	e, err := root.Lstat(h.ss.ctx, p)
	switch {
	case errors.Is(err, fs.ErrNotFound):
		if !flags.Creat {
			return 0, e, errNoSuchFile
		}
		if !perms.Create {
			return 0, e, errPermission
		}
		return writeCreate, e, nil
	case err != nil:
		return 0, e, fsStatus(err)
	case !e.IsRegular():
		return 0, e, failure("not a regular file")
	case flags.Creat && flags.Excl:
		return 0, e, errExists
	case !perms.Update:
		return 0, e, errPermission
	case flags.Trunc:
		return writeTruncate, e, nil
	case flags.Append:
		return writeAppend, e, nil
	}
	return writeResume, e, nil
}

// start runs startLocked under w.mu (released on a panic too).
func (w *writeStream) start() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.startLocked()
}

// startAtLocked starts the stream of a handle without TRUNC with its first
// write (D14): at 0 it writes the file anew from its start (appends count from
// the end instead), at the end of the existing content it goes on there,
// anywhere else it is unsupported. A write that may have overtaken the one at
// 0 waits for it first.
func (w *writeStream) startAtLocked(off int64) error {
	size := w.existing
	if w.kind == writeResume {
		size = w.size.kept() // a setstat may have cut the file since the open
	}
	if off != 0 && (off != size || size < w.srv.lim.ReorderBytes) {
		w.resume = w.resume || off == size
		w.awaitFirstLocked()
		switch {
		case w.err != nil:
			return w.err
		case w.closed:
			return failure("handle closed")
		case !w.srv.writable(w.epoch): // switched to read-only while waiting
			return w.abortLocked(errPermission)
		case w.started:
			return nil
		}
	}
	switch {
	case off != size && off != 0 && !w.resume:
		return w.abortLocked(errUnsupported)
	case off == 0 && size > 0 && w.kind == writeAppend:
		w.shift = size
	case off == 0 && size > 0:
		w.kind = writeOverwrite
	case w.kind == writeResume:
		w.sourceSize = w.existing
		w.existing = w.size.decide() // a setstat may have cut it again
	}
	if err := w.startLocked(); err != nil {
		return w.abortLocked(err)
	}
	return nil
}

// awaitFirstLocked waits without holding the handle until its stream made
// progress, the session ended or firstWriteWait passed. The re-lock is
// deferred for the same reason as in WriteAt.
func (w *writeStream) awaitFirstLocked() {
	progress := w.progress
	w.mu.Unlock()
	defer w.mu.Lock()
	w.srv.testHook("WriteAt.first")
	t := time.NewTimer(firstWriteWait)
	defer t.Stop()
	select {
	case <-progress:
	case <-w.ss.ctx.Done():
	case <-t.C:
	}
}

// startLocked starts the fs stream; append, resume and resize first copy the
// existing content through ReadAt.
func (w *writeStream) startLocked() error {
	var src io.Reader
	pr, pw := io.Pipe()
	src = pr
	var existing *existingReader
	if w.existing > 0 && w.kind != writeOverwrite {
		f, err := openSource(w)
		if err != nil {
			_ = pr.Close()
			_ = pw.Close()
			return fsStatus(err)
		}
		existing = &existingReader{f: f, size: w.existing, touch: w.ss.touch}
		src = io.MultiReader(existing, pr)
		w.next = w.existing
	}
	w.started, w.pw, w.result = true, pw, make(chan error, 1)
	kind, mode, reservation := w.kind, w.keepMode, fs.SizeUnknown
	if kind == writeResize {
		reservation = w.total
	}
	src = &modeSource{Reader: src, w: w}
	go func() {
		// fs reads the upload on this goroutine (T-D03, TASK-0336): a
		// panic fails the stream, so WriteAt and Close abort and nothing
		// is published, and ends only this handle.
		defer func() {
			if r := recover(); r != nil {
				w.ss.recovered("write.stream", r)
				if existing != nil {
					existing.close()
				}
				_ = pr.CloseWithError(errInternal)
				w.result <- errInternal
			}
		}()
		w.srv.testHook("WriteStream")
		var err error
		if kind == writeCreate {
			err = w.root.Create(w.ss.ctx, w.path, src, fs.SizeUnknown, 0)
		} else {
			err = w.root.WriteFile(w.ss.ctx, w.path, src, reservation, mode)
		}
		// The destination may stop before the existing content was read
		// to its end (reservation refused, write failed): close it on
		// every outcome.
		if existing != nil {
			existing.close()
		}
		if err == nil {
			_ = pr.CloseWithError(errAborted) // the stream ended; later writes fail
		} else {
			_ = pr.CloseWithError(err)
		}
		w.result <- err
	}()
	return nil
}

// existingSource is the existing content an append or resume copies first.
type existingSource interface {
	io.ReaderAt
	io.Closer
	Stat() fs.Entry
}

// openSource opens the content that stays and refuses another file than the
// one the handle was opened on: the new file would be a mixture of both. The pin
// keeps the identity of that one from being given out again.
func openSource(w *writeStream) (existingSource, error) {
	f, err := openExisting(w)
	if err != nil {
		return nil, fsStatus(err)
	}
	if f.Stat().Identity != w.source {
		_ = f.Close()
		return nil, errReplaced
	}
	return f, nil
}

// openExisting opens the existing content of w; tests replace it to observe
// the source's lifecycle.
var openExisting = func(w *writeStream) (existingSource, error) {
	return w.root.Open(w.ss.ctx, w.path, max(w.existing, w.sourceSize))
}

// existingReader copies the existing content (append, resume) with
// positional reads and closes the reader at its end. Read and close run on
// the stream worker only.
type existingReader struct {
	f      existingSource
	size   int64
	off    int64
	closed bool
	touch  func() // activity of the session: the client waits for the copy and sends nothing
}

func (e *existingReader) close() {
	if !e.closed {
		e.closed = true
		_ = e.f.Close()
	}
}

func (e *existingReader) Read(p []byte) (int, error) {
	if e.off >= e.size {
		e.close()
		return 0, io.EOF
	}
	if int64(len(p)) > e.size-e.off {
		p = p[:e.size-e.off]
	}
	e.touch()
	n, err := e.f.ReadAt(p, e.off)
	e.off += int64(n)
	if err != nil && (!errors.Is(err, io.EOF) || e.off < e.size) {
		e.close()
		return n, errors.New("sftp: existing content changed")
	}
	return n, nil
}

// WriteAt places data at off: at the next offset it streams through, ahead
// of it (≤ ReorderPackets packets, ≤ ReorderBytes) it waits in the reorder
// window; anything else is SSH_FX_OP_UNSUPPORTED and aborts the handle.
// After a switch to read-only the handle is aborted with permission denied
// (SPEC-0010 D29).
func (w *writeStream) WriteAt(data []byte, off int64) (int, error) {
	w.srv.testHook("WriteAt")
	w.ss.touch()
	lim := w.srv.lim
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}
	if w.closed {
		return 0, failure("handle closed")
	}
	if !w.srv.writable(w.epoch) {
		return 0, w.abortLocked(errPermission)
	}
	if !w.started {
		if err := w.startAtLocked(off); err != nil {
			return 0, err
		}
	}
	at := off + w.shift
	n := int64(len(data))
	switch {
	case at == w.next:
		if err := w.pushLocked(data); err != nil {
			return 0, err
		}
		return len(data), w.drainLocked()
	case at > w.next:
		if len(w.pending) >= lim.ReorderPackets || at+n-w.next > lim.ReorderBytes {
			return 0, w.abortLocked(errUnsupported)
		}
		if _, dup := w.pending[at]; dup {
			return 0, w.abortLocked(errUnsupported)
		}
		// Wait for budget without holding the handle (the in-order write
		// that drains the window needs it). The wait also ends when the
		// handle progresses: if this chunk became in-order meanwhile it is
		// written directly and needs no budget (TASK-0022 re-review).
		// The re-lock is deferred so that a panic in the wait still leaves
		// w.mu locked for WriteAt's deferred unlock (an unlock of an
		// unlocked mutex is fatal, not a recoverable panic).
		err := func() error {
			w.mu.Unlock()
			defer w.mu.Lock()
			w.srv.testHook("WriteAt.reserve")
			err := w.srv.budgets.reserve(w.ss, n, w.progressChan, func() bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				return at == w.next || w.err != nil || w.closed
			})
			if errors.Is(err, errBufferStall) {
				w.ss.close(errBufferStall) // no room for BufferStall
			}
			return err
		}()
		reserved := err == nil
		if err != nil && !errors.Is(err, errNotNeeded) {
			return 0, w.abortLocked(failure("write buffer full"))
		}
		unreserve := func() {
			if reserved {
				w.srv.budgets.release(w.ss, n)
			}
		}
		if w.err != nil || w.closed {
			unreserve()
			if w.err != nil {
				return 0, w.err
			}
			return 0, failure("handle closed")
		}
		if !w.srv.writable(w.epoch) { // switched to read-only while waiting
			unreserve()
			return 0, w.abortLocked(errPermission)
		}
		if at == w.next {
			unreserve()
			if err := w.pushLocked(data); err != nil {
				return 0, err
			}
			return len(data), w.drainLocked()
		}
		// Other workers may have filled the window while this one waited
		// (TASK-0022 review nit 2): check its limits again.
		if !reserved || len(w.pending) >= lim.ReorderPackets || at+n-w.next > lim.ReorderBytes {
			unreserve()
			return 0, w.abortLocked(errUnsupported)
		}
		if _, dup := w.pending[at]; dup || at < w.next {
			unreserve()
			return 0, w.abortLocked(errUnsupported)
		}
		w.pending[at] = append([]byte(nil), data...)
		w.parkedAt[at] = time.Now()
		w.ahead += n
		w.armOldestLocked()
		return len(data), nil
	}
	return 0, w.abortLocked(errUnsupported)
}

// pushLocked streams data at the next offset.
func (w *writeStream) pushLocked(data []byte) error {
	if _, err := w.pw.Write(data); err != nil {
		if errors.Is(err, errAborted) {
			err = failure("write stream ended")
		}
		return w.abortLocked(fsStatus(err))
	}
	w.next += int64(len(data))
	w.size.reach(w.next)
	close(w.progress)
	w.progress = make(chan struct{})
	return nil
}

// progressChan returns the channel closed at the handle's next progress.
func (w *writeStream) progressChan() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.progress
}

// armOldestLocked bounds the age of every parked byte (TASK-0022 re-review,
// B3): each chunk is parked with its own time, and when the oldest one has
// waited BufferStall the session is closed, whatever in-order writes happen
// meanwhile. Data waits in the window only for an in-order packet that is
// already on its way; a client that keeps a gap open holds node budget.
func (w *writeStream) armOldestLocked() {
	var oldest time.Time
	for _, at := range w.parkedAt {
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	if oldest.IsZero() {
		if w.oldestT != nil {
			w.oldestT.Stop()
		}
		return
	}
	wait := time.Until(oldest.Add(w.srv.lim.BufferStall))
	if w.oldestT == nil {
		w.oldestT = time.AfterFunc(wait, w.oldestExpired)
		return
	}
	w.oldestT.Reset(wait)
}

// oldestExpired closes the session if a parked chunk is BufferStall old.
func (w *writeStream) oldestExpired() {
	w.mu.Lock()
	expired := false
	for _, at := range w.parkedAt {
		if time.Since(at) >= w.srv.lim.BufferStall {
			expired = true
		}
	}
	if !expired && w.err == nil {
		w.armOldestLocked()
	}
	w.mu.Unlock()
	if expired {
		w.ss.close(errParkedTooLong) // aborts this and every other handle
	}
}

func (w *writeStream) drainLocked() error {
	defer w.armOldestLocked()
	for {
		data, ok := w.pending[w.next]
		if !ok {
			return nil
		}
		delete(w.pending, w.next)
		delete(w.parkedAt, w.next)
		w.ahead -= int64(len(data))
		w.srv.budgets.release(w.ss, int64(len(data)))
		if err := w.pushLocked(data); err != nil {
			return err
		}
	}
}

// abortLocked ends the stream (temporary file removed by fs), frees the
// window and the path, and makes err sticky.
func (w *writeStream) abortLocked(err error) error {
	if w.err == nil {
		w.err = err
	}
	if w.pw != nil {
		_ = w.pw.CloseWithError(errAborted)
		_ = w.waitLocked() // an aborted stream fails by design
	}
	for at, data := range w.pending {
		delete(w.pending, at)
		delete(w.parkedAt, at)
		w.srv.budgets.release(w.ss, int64(len(data)))
	}
	w.ahead = 0
	if w.oldestT != nil {
		w.oldestT.Stop()
	}
	w.takeAttrs()
	w.unpinLocked()
	w.srv.unregisterWriter(w)
	return w.err
}

func (w *writeStream) waitLocked() error {
	if !w.waited && w.result != nil {
		w.fsErr = <-w.result
		w.waited = true
	}
	return w.fsErr
}

// abort ends the handle because its session or connection ended.
func (w *writeStream) abort() {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.abortLocked(failure("session closed"))
}

// TransferError aborts the handle when the connection is lost mid-upload.
func (w *writeStream) TransferError(error) { w.abort() }

// Close publishes the write (atomic rename by fs); errors are returned on
// close. A gap in the reorder window is an incomplete write. A handle
// opened before a switch to read-only is discarded with permission denied
// and publishes nothing; the publication runs inside the read-only gate
// (SPEC-0010 D29).
func (w *writeStream) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	defer w.ss.closeHandle()
	defer w.unpinLocked()
	w.srv.testHook("WriteClose")
	if w.err != nil {
		return w.err
	}
	var release func()
	for {
		if w.keepsRestLocked() {
			// Held until the publication: only then is the space of the old file
			// free for the copy of the next one.
			endCopy, err := w.srv.beginCopy(w.ss.ctx, w.ss.info.ServerID, w.srv.copyWait)
			if err != nil {
				return w.abortLocked(err)
			}
			defer endCopy() // the copy starts the stream, so there is no second one
			if err := w.keepRestLocked(); err != nil {
				return err
			}
		}
		w.srv.testHook("WriteClose.admit")
		var err error
		if release, err = w.srv.admitWrite(&w.epoch); err != nil {
			return w.abortLocked(err)
		}
		if w.sizeSettledLocked() {
			break
		}
		release()
	}
	defer release()
	if len(w.pending) > 0 {
		return w.abortLocked(failure("incomplete write"))
	}
	if !w.started {
		// Append or resume without a write: no content changes, but a
		// setstat of the handle was answered with success.
		defer w.srv.unregisterWriter(w)
		return w.ss.applyAttrs(w.root, w.path, w.takeAttrs())
	}
	_ = w.pw.Close()
	err := w.waitLocked() // fs applied a pending fsetstat before the rename (D46)
	w.srv.unregisterWriter(w)
	if err != nil {
		w.err = fsStatus(err)
		return w.err
	}
	w.ss.activity(gen.ServerSftpWrite, w.path) // published (SPEC-0008 D10)
	return nil
}

// keepsRestLocked reports whether Close has to copy a part of the replaced
// file, or to start the stream for one that is cut to nothing.
func (w *writeStream) keepsRestLocked() bool {
	to := w.size.kept()
	switch {
	case len(w.pending) > 0:
		return false // an incomplete write; Close refuses it
	case !w.started:
		return to >= 0 && to != w.existing // else no write and no other size: the content stays
	}
	return to > w.next
}

// sizeSettledLocked ends the choice of the size for a handle without a write:
// from then on a setstat gets only the size that stays. It reports false when
// another session set one after keepsRestLocked looked, which it can do in the
// read-only gate next to this Close.
func (w *writeStream) sizeSettledLocked() bool {
	return w.started || len(w.pending) > 0 || w.size.settle(w.existing)
}

// keepRestLocked adds what an overwriting handle left of the replaced file: a
// client that opens without TRUNC and writes less than the file holds keeps
// the rest, unless it set the size (scp does). Like the copy of an append it
// runs outside the read-only gate, so the publication only renames.
func (w *writeStream) keepRestLocked() error {
	if !w.started {
		w.kind = writeOverwrite // cut to a smaller size without a write
		if err := w.startLocked(); err != nil {
			return w.abortLocked(err)
		}
	}
	to := w.size.decide()
	if to <= w.next {
		return nil
	}
	if !w.srv.writable(w.epoch) {
		return w.abortLocked(errPermission)
	}
	// Before the first byte of the copy fs reserves the space for all of it and
	// holds it until the publication. fs asks for the size after a read: the
	// first empty write is that read, the second one returns when fs is done.
	w.final.Store(to)
	for range 2 {
		if _, err := w.pw.Write(nil); err != nil {
			return w.abortLocked(fsStatus(err))
		}
	}
	f, err := openSource(w)
	if err != nil {
		return w.abortLocked(err)
	}
	rest := &existingReader{f: f, size: to, off: w.next, touch: w.ss.touch}
	defer rest.close()
	buf := make([]byte, 32<<10)
	for w.next < to {
		if !w.srv.writable(w.epoch) {
			return w.abortLocked(errPermission)
		}
		n, err := rest.Read(buf)
		if err != nil {
			return w.abortLocked(fsStatus(err))
		}
		if err := w.pushLocked(buf[:n]); err != nil {
			return err
		}
	}
	return nil
}

// setPending records the mode and the times of a setstat of the path for the
// publication (D46, D57). It reports false, and records nothing, once they
// were taken: the publication runs or the handle ended, and gone is closed
// soon.
func (w *writeStream) setPending(c attrChange) bool {
	w.modeMu.Lock()
	defer w.modeMu.Unlock()
	if w.taken {
		return false
	}
	if c.hasMode {
		w.attrs.mode, w.attrs.hasMode = c.mode, true
	}
	if c.hasTimes {
		w.attrs.atime, w.attrs.mtime, w.attrs.hasTimes = c.atime, c.mtime, true
	}
	return true
}

// takeAttrs returns the pending mode and times and accepts no others.
func (w *writeStream) takeAttrs() attrChange {
	w.modeMu.Lock()
	defer w.modeMu.Unlock()
	w.taken = true
	return w.attrs
}

// keepPendingMode makes mode, that of the replaced file, the one of the
// publication, 0 included, unless a setstat already asked for another one.
func (w *writeStream) keepPendingMode(mode iofs.FileMode) {
	w.modeMu.Lock()
	defer w.modeMu.Unlock()
	if !w.attrs.hasMode {
		w.attrs.mode, w.attrs.hasMode = mode, true
	}
}

func (w *writeStream) pendingAttrs() attrChange {
	w.modeMu.Lock()
	defer w.modeMu.Unlock()
	return w.attrs
}

// modeSource hands the pending mode and times to fs at publication
// (fs.PublishModer, fs.PublishTimer).
// It takes only modeMu: fs calls it while Close holds w.mu.
type modeSource struct {
	io.Reader
	w *writeStream
}

// Read is the upload as fs reads it (on the stream goroutine).
func (m *modeSource) Read(p []byte) (int, error) {
	m.w.srv.testHook("WriteStream.read")
	return m.Reader.Read(p)
}

// FinalSize is the size of the new file once Close copies the kept rest
// (fs.FinalSizer).
func (m *modeSource) FinalSize() int64 { return m.w.final.Load() }

func (m *modeSource) PublishMode() (iofs.FileMode, bool) {
	if hook := m.w.srv.inGate; hook != nil {
		hook("Close") // fs publishes now, inside Close's admitted section
	}
	a := m.w.takeAttrs() // the times, read next, are of the same moment
	return a.mode, a.hasMode
}

func (m *modeSource) PublishTimes() (atime, mtime time.Time, ok bool) {
	a := m.w.pendingAttrs()
	return a.atime, a.mtime, a.hasTimes
}

// stat answers stat/fstat of the path from the stream: size = bytes written
// so far, mode = the pending mode, mtime = the pending one, else now.
func (w *writeStream) stat(name string) iofs.FileInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	mode, mtime := w.keepMode, time.Now()
	pending := w.pendingAttrs()
	if pending.hasMode {
		mode = pending.mode
	}
	if pending.hasTimes {
		mtime = pending.mtime
	}
	if mode == 0 {
		mode, _ = w.root.Modes()
	}
	size := w.next
	if !w.started {
		size = w.existing
	}
	if to := w.size.kept(); to >= 0 {
		size = max(w.next, to)
	}
	return streamInfo{name: name, size: size, mode: mode, mtime: mtime}
}

type streamInfo struct {
	name  string
	size  int64
	mode  iofs.FileMode
	mtime time.Time
}

func (i streamInfo) Name() string        { return i.name }
func (i streamInfo) Size() int64         { return i.size }
func (i streamInfo) Mode() iofs.FileMode { return i.mode }
func (i streamInfo) ModTime() time.Time  { return i.mtime }
func (i streamInfo) IsDir() bool         { return false }
func (i streamInfo) Sys() any            { return nil }
