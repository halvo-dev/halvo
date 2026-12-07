//go:build linux || darwin

package sftp

import (
	"errors"
	"io"
	iofs "io/fs"
	"sync"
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
	writeCreate   writeKind = iota // new file: fs.Create with SizeUnknown
	writeTruncate                  // TRUNC on an existing file: fs.WriteFile
	writeAppend                    // APPEND: existing content first, then the writes
	writeResume                    // no TRUNC/APPEND: only a first write at the current size
)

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
	existing int64         // size of the existing file (append, resume)
	keepMode iofs.FileMode // mode of the replaced file (0 = FileMode)
	shift    int64         // added to client offsets (append relative to the end)
	next     int64         // next file offset the stream expects
	pending  map[int64][]byte
	parkedAt map[int64]time.Time // when each pending chunk was parked
	ahead    int64               // bytes in pending
	progress chan struct{}       // closed and replaced whenever next advances
	pw       *io.PipeWriter
	result   chan error
	fsErr    error
	waited   bool
	err      error // sticky: the handle is aborted
	closed   bool
	modeMu   sync.Mutex // guards mode and hasMode (read by fs at publication)
	mode     iofs.FileMode
	hasMode  bool
	oldestT  *time.Timer // fires when the oldest parked chunk reaches BufferStall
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
	}
	s.mu.Unlock()
}

// Filewrite opens a write handle (§ 5.7 rows open write): a new file needs
// files.create, TRUNC/APPEND/resume on an existing file files.update; a path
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
	if !ss.openHandle() {
		return nil, errTooMany
	}
	w := &writeStream{srv: srv, ss: ss, root: root, key: writerKey(ss.info.ServerID, p), path: p, epoch: epoch, pending: map[int64][]byte{}, parkedAt: map[int64]time.Time{}, progress: make(chan struct{})}
	srv.testHook("Filewrite.register")
	// A closed session registers no writer (TASK-0426): close sets
	// ss.closed before it collects streamsOf under srv.mu, so a writer
	// registered after that collection would never be aborted. Checking
	// ss.closed under srv.mu (lock order srv.mu, then ss.mu) orders the
	// registration before the collection or refuses it.
	srv.mu.Lock()
	ss.mu.Lock()
	closed := ss.closed
	ss.mu.Unlock()
	if closed {
		srv.mu.Unlock()
		ss.closeHandle()
		return nil, failure("session closed")
	}
	if srv.writers[w.key] != nil {
		srv.mu.Unlock()
		ss.closeHandle()
		return nil, errBeingWriten
	}
	srv.writers[w.key] = w
	srv.mu.Unlock()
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
	fail := func(err error) (io.WriterAt, error) { return nil, err }
	srv.testHook("Filewrite")
	e, err := root.Lstat(ss.ctx, p)
	switch {
	case errors.Is(err, fs.ErrNotFound):
		if !flags.Creat {
			return fail(errNoSuchFile)
		}
		if !perms.Create {
			return fail(errPermission)
		}
		w.kind = writeCreate
	case err != nil:
		return fail(fsStatus(err))
	case !e.IsRegular():
		return fail(failure("not a regular file"))
	case flags.Creat && flags.Excl:
		return fail(errExists)
	case !perms.Update:
		return fail(errPermission)
	case flags.Trunc:
		w.kind, w.keepMode = writeTruncate, e.Perm()
	case flags.Append:
		w.kind, w.existing, w.keepMode = writeAppend, e.Size, e.Perm()
	default:
		w.kind, w.existing, w.keepMode = writeResume, e.Size, e.Perm()
	}
	if w.kind == writeCreate || w.kind == writeTruncate {
		if err := w.start(); err != nil {
			return fail(err)
		}
	}
	srv.testHook("Filewrite.started")
	handed = true
	return w, nil
}

// start runs startLocked under w.mu (released on a panic too).
func (w *writeStream) start() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.startLocked()
}

// startLocked starts the fs stream; append and resume first copy the
// existing content through ReadAt.
func (w *writeStream) startLocked() error {
	var src io.Reader
	pr, pw := io.Pipe()
	src = pr
	var existing *existingReader
	if w.existing > 0 {
		f, err := openExisting(w)
		if err != nil {
			_ = pr.Close()
			_ = pw.Close()
			return fsStatus(err)
		}
		existing = &existingReader{f: f, size: w.existing}
		src = io.MultiReader(existing, pr)
		w.next = w.existing
	}
	w.started, w.pw, w.result = true, pw, make(chan error, 1)
	kind, mode := w.kind, w.keepMode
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
			err = w.root.WriteFile(w.ss.ctx, w.path, src, fs.SizeUnknown, mode)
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
}

// openExisting opens the existing content of w; tests replace it to observe
// the source's lifecycle.
var openExisting = func(w *writeStream) (existingSource, error) {
	return w.root.Open(w.ss.ctx, w.path, w.existing)
}

// existingReader copies the existing content (append, resume) with
// positional reads and closes the reader at its end. Read and close run on
// the stream worker only.
type existingReader struct {
	f      existingSource
	size   int64
	off    int64
	closed bool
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
		switch {
		case w.kind == writeAppend && off == 0 && w.existing > 0:
			w.shift = w.existing // offsets counted from the end
		case off == w.existing:
		default:
			return 0, w.abortLocked(errUnsupported)
		}
		if err := w.startLocked(); err != nil {
			return 0, w.abortLocked(err)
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
	w.srv.testHook("WriteClose")
	if w.err != nil {
		return w.err
	}
	release, err := w.srv.admitWrite(&w.epoch)
	if err != nil {
		return w.abortLocked(err)
	}
	defer release()
	if len(w.pending) > 0 {
		return w.abortLocked(failure("incomplete write"))
	}
	if !w.started {
		w.srv.unregisterWriter(w) // append/resume without a write: nothing changes
		return nil
	}
	_ = w.pw.Close()
	err = w.waitLocked() // fs applied a pending fsetstat before the rename (D46)
	w.srv.unregisterWriter(w)
	if err != nil {
		w.err = fsStatus(err)
		return w.err
	}
	w.ss.activity(gen.ServerSftpWrite, w.path) // published (SPEC-0008 D10)
	return nil
}

// setPendingMode records a setstat of the path for publication (D46).
func (w *writeStream) setPendingMode(m iofs.FileMode) {
	w.modeMu.Lock()
	defer w.modeMu.Unlock()
	w.mode, w.hasMode = m, true
}

// modeSource hands the pending mode to fs at publication (fs.PublishModer).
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

func (m *modeSource) PublishMode() (iofs.FileMode, bool) {
	if hook := m.w.srv.inGate; hook != nil {
		hook("Close") // fs publishes now, inside Close's admitted section
	}
	m.w.modeMu.Lock()
	defer m.w.modeMu.Unlock()
	return m.w.mode, m.w.hasMode
}

// stat answers stat/fstat of the path from the stream: size = bytes written
// so far, mode = the pending mode, mtime = now.
func (w *writeStream) stat(name string) iofs.FileInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	mode := w.keepMode
	w.modeMu.Lock()
	if w.hasMode {
		mode = w.mode
	}
	w.modeMu.Unlock()
	if mode == 0 {
		mode, _ = w.root.Modes()
	}
	size := w.next
	if !w.started {
		size = w.existing
	}
	return streamInfo{name: name, size: size, mode: mode, mtime: time.Now()}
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
