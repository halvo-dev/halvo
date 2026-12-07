//go:build linux || darwin

package sftp

import (
	"fmt"
	"io"
	iofs "io/fs"
	"runtime"
	"sync"

	"github.com/pkg/sftp"
)

// Panic containment after authentication (T-D03, TASK-0336). Server.handle
// recovers only on the connection goroutine; the session channel, the
// request server and pkg/sftp's worker goroutines (which run every handler
// and handle method) are covered here:
//
//   - channel and serveRequests recover, close only their session and log;
//   - safeHandlers wraps every handler and every returned ReaderAt,
//     WriterAt and ListerAt so that a panic becomes SSH_FX_FAILURE for that
//     request; a handle that panicked is poisoned and only closes;
//   - the openers (Fileread, Filelist "List", Filewrite) release a handle
//     slot, an open file or a registered write stream when they unwind.
//
// pkg/sftp's own code on its worker goroutines (between our calls) and
// x/crypto's own goroutines are outside any recover we can place: a panic
// there still ends the process (threat model T-D03 residual).

// errInternal is the status of a request whose handler panicked.
var errInternal = failure("internal error")

// recovered logs a recovered panic of this session at ERROR in the format
// of Server.recoverConn: the panic's type, a runtime error's text and the
// frame-only stack, never the panic value.
func (ss *session) recovered(op string, r any) {
	panicType, stack := fmt.Sprintf("%T", r), panicStack()
	var runtimeError string
	if re, ok := r.(runtime.Error); ok {
		runtimeError = re.Error()
	}
	ss.srv.logger.Error("sftp session panic", "op", op, "client_ip", ss.clientIP.String(), "panic_type", panicType, "runtime_error", runtimeError,
		"session_id", ss.id, "server_id", ss.info.ServerID, "user_id", ss.info.UserID, "stack", stack)
}

// callGate counts handler calls in flight and the handles they returned, so
// that a session whose request server panicked can wait for pkg/sftp's
// workers to leave our code and close what they left open.
type callGate struct {
	mu      sync.Mutex
	idle    *sync.Cond
	active  int
	stopped bool
	open    map[*safeHandle]struct{}
}

func (g *callGate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return false
	}
	g.active++
	return true
}

func (g *callGate) exit() {
	g.mu.Lock()
	g.active--
	if g.active == 0 && g.idle != nil {
		g.idle.Broadcast()
	}
	g.mu.Unlock()
}

func (g *callGate) track(h *safeHandle) {
	g.mu.Lock()
	if g.open == nil {
		g.open = map[*safeHandle]struct{}{}
	}
	g.open[h] = struct{}{}
	g.mu.Unlock()
}

func (g *callGate) untrack(h *safeHandle) {
	g.mu.Lock()
	delete(g.open, h)
	g.mu.Unlock()
}

// stop refuses further calls, waits until none is in flight (the session is
// already closed, so blocked calls see its canceled context) and closes
// every handle still open.
func (g *callGate) stop() {
	g.mu.Lock()
	g.stopped = true
	if g.idle == nil {
		g.idle = sync.NewCond(&g.mu)
	}
	for g.active > 0 {
		g.idle.Wait()
	}
	open := make([]*safeHandle, 0, len(g.open))
	for h := range g.open {
		open = append(open, h)
	}
	g.mu.Unlock()
	for _, h := range open {
		_ = h.Close()
	}
}

// safeHandlers wraps handlers with panic containment.
type safeHandlers struct {
	h *handlers
	g *callGate
}

func newSafeHandlers(h *handlers) *safeHandlers { return &safeHandlers{h: h, g: &h.ss.calls} }

// call runs one handler: refused once the gate stopped, a panic becomes
// errInternal.
func (s *safeHandlers) call(op string, fn func() error) (err error) {
	if !s.g.enter() {
		return failure("session closed")
	}
	defer s.g.exit()
	defer func() {
		if r := recover(); r != nil {
			s.h.ss.recovered(op, r)
			err = errInternal
		}
	}()
	return fn()
}

func (s *safeHandlers) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	h, err := s.open("Fileread", func() (any, error) { return s.h.Fileread(r) })
	if err != nil {
		return nil, err
	}
	return h, nil
}

func (s *safeHandlers) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	h, err := s.open("Filewrite", func() (any, error) { return s.h.Filewrite(r) })
	if err != nil {
		return nil, err
	}
	return h, nil
}

// open runs an opener and wraps (and tracks) the handle it returns inside
// the same call (TASK-0426): callGate.stop waits for calls in flight, so a
// handle tracked before the call exits is in the snapshot stop closes. A
// handle tracked after the exit could miss it after a serve panic, where
// pkg/sftp skips its own cleanup, and would hold its writer path or file
// until the daemon restarts.
func (s *safeHandlers) open(op string, fn func() (any, error)) (*safeHandle, error) {
	var inner any
	var h *safeHandle
	err := s.call(op, func() (err error) {
		inner, err = fn()
		if err != nil || inner == nil {
			return err
		}
		h = s.handle(op, inner)
		return nil
	})
	if err != nil && inner != nil {
		// The opener returned a handle but its call failed (a panic while
		// wrapping it): pkg/sftp never sees it, so abort it (a write stream
		// publishes nothing) and release it here.
		if h == nil {
			h = &safeHandle{s: s, op: op, inner: inner}
		}
		h.poison()
		_ = h.Close()
		h = nil
	}
	if h == nil {
		return nil, nonNil(err)
	}
	return h, nil
}

func (s *safeHandlers) Filecmd(r *sftp.Request) error {
	return s.call("Filecmd", func() error { return s.h.Filecmd(r) })
}

func (s *safeHandlers) PosixRename(r *sftp.Request) error {
	return s.call("PosixRename", func() error { return s.h.PosixRename(r) })
}

func (s *safeHandlers) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
	var st *sftp.StatVFS
	err := s.call("StatVFS", func() (err error) { st, err = s.h.StatVFS(r); return err })
	if err != nil || st == nil {
		return nil, nonNil(err)
	}
	return st, nil
}

func (s *safeHandlers) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	return s.lister("Filelist", func() (sftp.ListerAt, error) { return s.h.Filelist(r) })
}

func (s *safeHandlers) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	return s.lister("Lstat", func() (sftp.ListerAt, error) { return s.h.Lstat(r) })
}

func (s *safeHandlers) lister(op string, fn func() (sftp.ListerAt, error)) (sftp.ListerAt, error) {
	h, err := s.open(op, func() (any, error) { return fn() })
	if err != nil {
		return nil, err
	}
	return h, nil
}

func (s *safeHandlers) Readlink(p string) (string, error) {
	var out string
	err := s.call("Readlink", func() (err error) { out, err = s.h.Readlink(p); return err })
	return out, err
}

func (s *safeHandlers) RealPath(p string) (string, error) {
	var out string
	err := s.call("RealPath", func() (err error) { out, err = s.h.RealPath(p); return err })
	return out, err
}

// nonNil keeps pkg/sftp from treating a nil handle with a nil error as a
// success.
func nonNil(err error) error {
	if err == nil {
		return errInternal
	}
	return err
}

// safeHandle wraps one returned ReaderAt, WriterAt or ListerAt. After a
// panic in one of its methods the handle is poisoned: a write stream is
// aborted (its temporary file removed), every further call fails, and
// Close still releases the inner handle.
type safeHandle struct {
	s        *safeHandlers
	op       string
	inner    any
	mu       sync.Mutex
	poisoned bool
	closed   bool
}

// handle wraps inner and, if it has a Close, tracks it until Close (pkg/sftp
// never closes the one-shot listers of stat and lstat, which hold nothing).
// It runs inside the opener's call (see open).
// The returned value has the method set pkg/sftp expects for each kind:
// ReadAt, WriteAt or ListAt, plus Close and TransferError (pkg/sftp calls
// both only if present; both forward only to what inner implements).
func (s *safeHandlers) handle(op string, inner any) *safeHandle {
	h := &safeHandle{s: s, op: op, inner: inner}
	if _, ok := inner.(io.Closer); ok {
		s.h.ss.srv.testHook(op + ".track")
		s.g.track(h)
	}
	return h
}

// do runs fn on the handle: refused once poisoned or closed, a panic
// poisons the handle and becomes errInternal.
func (h *safeHandle) do(op string, fn func() (int, error)) (n int, err error) {
	h.mu.Lock()
	bad := h.poisoned || h.closed
	h.mu.Unlock()
	if bad {
		return 0, errInternal
	}
	if !h.s.g.enter() {
		return 0, failure("session closed")
	}
	defer h.s.g.exit()
	defer func() {
		if r := recover(); r != nil {
			h.s.h.ss.recovered(op, r)
			h.poison()
			n, err = 0, errInternal
		}
	}()
	return fn()
}

func (h *safeHandle) poison() {
	h.mu.Lock()
	h.poisoned = true
	h.mu.Unlock()
	if t, ok := h.inner.(sftp.TransferError); ok {
		h.guard("TransferError", func() { t.TransferError(errPanic) })
	}
}

// guard runs fn and contains (and logs) a panic in it.
func (h *safeHandle) guard(op string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			h.s.h.ss.recovered(op, r)
		}
	}()
	fn()
}

func (h *safeHandle) ReadAt(p []byte, off int64) (int, error) {
	rd, ok := h.inner.(io.ReaderAt)
	if !ok {
		return 0, errUnsupported
	}
	return h.do(h.op+".ReadAt", func() (int, error) { return rd.ReadAt(p, off) })
}

func (h *safeHandle) WriteAt(p []byte, off int64) (int, error) {
	wr, ok := h.inner.(io.WriterAt)
	if !ok {
		return 0, errUnsupported
	}
	return h.do(h.op+".WriteAt", func() (int, error) { return wr.WriteAt(p, off) })
}

func (h *safeHandle) ListAt(ls []iofs.FileInfo, off int64) (int, error) {
	l, ok := h.inner.(sftp.ListerAt)
	if !ok {
		return 0, errUnsupported
	}
	return h.do(h.op+".ListAt", func() (int, error) { return l.ListAt(ls, off) })
}

// TransferError forwards pkg/sftp's connection-lost notice.
func (h *safeHandle) TransferError(err error) {
	if t, ok := h.inner.(sftp.TransferError); ok {
		h.guard(h.op+".TransferError", func() { t.TransferError(err) })
	}
}

// Close closes the inner handle once, even after a panic or once the gate
// stopped (it is how a stopped session releases its handles).
func (h *safeHandle) Close() (err error) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	poisoned := h.poisoned
	h.mu.Unlock()
	defer h.s.g.untrack(h)
	c, ok := h.inner.(io.Closer)
	if !ok {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			h.s.h.ss.recovered(h.op+".Close", r)
			// A write stream that panicked while closing is aborted: its
			// temporary file is removed and its path freed.
			if t, ok := h.inner.(sftp.TransferError); ok {
				h.guard("TransferError", func() { t.TransferError(errPanic) })
			}
			err = errInternal
		}
	}()
	err = c.Close()
	if poisoned && err == nil {
		err = errInternal // the request failed; never report it as published
	}
	return err
}
