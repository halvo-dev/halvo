//go:build linux || darwin

package sftp

import (
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/pkg/sftp"
)

// panicOnce arms the handler hook to panic once with a runtime error at op.
func panicOnce(h *harness, op string) *atomic.Bool {
	armed := &atomic.Bool{}
	armed.Store(true)
	hook := func(at string) {
		if at == op && armed.CompareAndSwap(true, false) {
			parts := strings.Fields(at)
			_ = parts[len(at)] // index out of range: a runtime.Error
		}
	}
	h.srv.inHandler.Store(&hook)
	return armed
}

// openHandles sums the handle counters of every live session.
func (h *harness) openHandles() int {
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	n := 0
	for _, ss := range h.srv.sessions {
		ss.mu.Lock()
		n += ss.handles
		ss.mu.Unlock()
	}
	return n
}

// trackedHandles sums the handles the containment wrappers track.
func (h *harness) trackedHandles() int {
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	n := 0
	for _, ss := range h.srv.sessions {
		ss.calls.mu.Lock()
		n += len(ss.calls.open)
		ss.calls.mu.Unlock()
	}
	return n
}

func (h *harness) writers() int {
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	return len(h.srv.writers)
}

// assertPanicLogged checks the ERROR line: the panic's type and a
// frame-only stack that names the panicking hook (op).
func assertPanicLogged(t *testing.T, h *harness, op string) {
	t.Helper()
	logs := h.logs.String()
	if !strings.Contains(logs, `level=ERROR msg="sftp session panic"`) || !strings.Contains(logs, "panic_type=runtime.boundsError") ||
		!strings.Contains(logs, `runtime_error="runtime error: index out of range`) || !strings.Contains(logs, "sftp.panicOnce.") {
		t.Fatalf("panic of %s not logged at ERROR with op, type and stack:\n%s", op, logs)
	}
}

// Task: TASK-0336 AC-02
// Task: TASK-0336 AC-03
// A panic inside each handler kind, and inside each returned handle's
// methods, after a real login answers that request with SSH_FX_FAILURE (or
// fails the client call), leaks no handle, write stream or temporary file,
// leaves the panicking session usable and a second concurrent session on the
// same server working, and the process keeps running.
func TestHandlerPanicIsContained(t *testing.T) {
	type check func(t *testing.T, c *sftp.Client) error
	open := func(c *sftp.Client, name string) (*sftp.File, error) { return c.OpenFile(name, os.O_RDONLY) }
	create := func(c *sftp.Client, name string) (*sftp.File, error) {
		return c.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	}
	read := func(t *testing.T, c *sftp.Client) error {
		f, err := open(c, "a.txt")
		if err != nil {
			return err
		}
		_, err = io.ReadAll(f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}
	write := func(t *testing.T, c *sftp.Client) error {
		f, err := create(c, "n.txt")
		if err != nil {
			return err
		}
		_, err = f.Write([]byte("new"))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}
	list := func(t *testing.T, c *sftp.Client) error { _, err := c.ReadDir("/"); return err }
	for _, test := range []struct {
		op string
		do check
		// mustFail: the request answers with an error (a Close failure
		// may be swallowed by the client for read-side handles).
		mustFail bool
	}{
		{"Filecmd", func(t *testing.T, c *sftp.Client) error { return c.Mkdir("x") }, true},
		{"Filelist", list, true},
		{"Filelist.opened", list, true},
		{"Lstat", func(t *testing.T, c *sftp.Client) error { _, err := c.Lstat("a.txt"); return err }, true},
		{"Readlink", func(t *testing.T, c *sftp.Client) error { _, err := c.ReadLink("a.txt"); return err }, true},
		{"ListAt", list, true},
		{"ListClose", list, false},
		{"Fileread", read, true},
		{"Fileread.opened", read, true},
		{"ReadAt", read, true},
		{"ReadClose", read, false},
		{"Filewrite", write, true},
		{"Filewrite.started", write, true},
		{"WriteAt", write, true},
		{"WriteClose", write, true},
		// fs reads the upload on startLocked's stream goroutine.
		{"WriteStream", write, true},
		{"WriteStream.read", write, true},
		// An out-of-order chunk waits for buffer budget with w.mu released.
		{"WriteAt.reserve", func(t *testing.T, c *sftp.Client) error {
			f, err := create(c, "n.txt")
			if err != nil {
				return err
			}
			_, err = f.Write([]byte("new"))
			if err == nil {
				_, err = f.WriteAt([]byte("gap"), 64)
			}
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			return err
		}, true},
	} {
		t.Run(test.op, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				h.put("a.txt", "hello")
				_, c1 := h.sftpClient()
				_, c2 := h.sftpClient()
				armed := panicOnce(h, test.op)
				err := test.do(t, c1)
				synctest.Wait()
				if armed.Load() {
					t.Fatalf("hook %s never ran", test.op)
				}
				if test.mustFail && err == nil {
					t.Fatalf("%s: request succeeded after a panic", test.op)
				}
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					if code := statusCode(err); code != codeFailure && code != 0 {
						t.Fatalf("%s: status %d (%v), want SSH_FX_FAILURE", test.op, code, err)
					}
				}
				assertPanicLogged(t, h, test.op)
				// No partial state: no handle slot, write stream, temporary
				// record or published file of the failed write remains.
				if n := h.openHandles(); n != 0 {
					t.Fatalf("%d handle slots left after the panic", n)
				}
				if n := h.writers(); n != 0 {
					t.Fatalf("%d write streams left after the panic", n)
				}
				if h.man.len() != 0 {
					t.Fatalf("%d temporary records left after the panic", h.man.len())
				}
				if strings.HasPrefix(test.op, "Write") || strings.HasPrefix(test.op, "Filewrite") {
					if got := h.read("n.txt"); !strings.HasPrefix(got, "<") {
						t.Fatalf("a panicked write published n.txt = %q", got)
					}
				}
				// Both sessions keep working; the panicking one included.
				if h.sessions() != 2 {
					t.Fatalf("%d sessions after a handler panic, want 2", h.sessions())
				}
				for i, c := range []*sftp.Client{c2, c1} {
					if err := read(t, c); err != nil {
						t.Fatalf("session %d read after the panic: %v", 2-i, err)
					}
					if err := write(t, c); err != nil {
						t.Fatalf("session %d write after the panic: %v", 2-i, err)
					}
					if err := list(t, c); err != nil {
						t.Fatalf("session %d list after the panic: %v", 2-i, err)
					}
				}
				if got := h.read("n.txt"); got != "new" {
					t.Fatalf("n.txt = %q after the follow-up writes", got)
				}
				// Stat and lstat listers are never closed by pkg/sftp; they
				// must not stay tracked.
				for range 3 {
					_, _ = c1.Stat("a.txt")
					_, _ = c1.Lstat("a.txt")
				}
				synctest.Wait()
				if n, open := h.trackedHandles(), h.openHandles(); n != 0 || open != 0 {
					t.Fatalf("%d tracked handles, %d handle slots after every handle closed", n, open)
				}
			})
		})
	}
}

// Task: TASK-0336 AC-01
// Task: TASK-0336 AC-03
// A panic on the request server's read loop (where pkg/sftp decodes
// packets) or on the session's channel goroutine closes only that session:
// its open handles are closed and its slots and root released; a second
// concurrent session keeps working and Serve accepts new connections.
func TestSessionGoroutinePanicClosesOnlyThatSession(t *testing.T) {
	for _, op := range []string{"frame", "channel", "framer.watch"} {
		t.Run(op, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				h.put("a.txt", "hello")
				// c1 runs on a raw session channel so the test can send a
				// further channel request after the subsystem started.
				sc1, err := h.connect("192.0.2.10", clientConfig(h.username(), testPassword))
				must(t, err)
				t.Cleanup(func() { _ = sc1.Close() })
				sess, err := sc1.NewSession()
				must(t, err)
				stdin, err := sess.StdinPipe()
				must(t, err)
				stdout, err := sess.StdoutPipe()
				must(t, err)
				must(t, sess.RequestSubsystem("sftp"))
				c1, err := sftp.NewClientPipe(stdout, stdin)
				must(t, err)
				t.Cleanup(func() { _ = c1.Close() })
				var ss1 *session // c1's session, the only one so far
				h.srv.mu.Lock()
				for _, ss := range h.srv.sessions {
					ss1 = ss
				}
				h.srv.mu.Unlock()
				_, c2 := h.sftpClient()
				// c1 holds a read handle and a write stream across the panic.
				_, err = c1.OpenFile("a.txt", os.O_RDONLY)
				must(t, err)
				wf, err := c1.OpenFile("n.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
				must(t, err)
				_, err = wf.Write([]byte("partial"))
				must(t, err)
				armed := panicOnce(h, op)
				// Count the inner closes of c1's handles (the stop path
				// closes what pkg/sftp left open after a read-loop panic).
				var readCloses, writeCloses atomic.Int32
				panicHook := *h.srv.inHandler.Load()
				counting := func(at string) {
					switch at {
					case "ReadClose":
						readCloses.Add(1)
					case "WriteClose":
						writeCloses.Add(1)
					}
					panicHook(at)
				}
				h.srv.inHandler.Store(&counting)
				switch op {
				case "frame", "framer.watch":
					_, err = c1.Stat("a.txt") // the next packet panics the read loop
				case "channel":
					err = sess.Setenv("LANG", "C") // the next channel request
				}
				_ = err
				synctest.Wait()
				if armed.Load() {
					t.Fatalf("hook %s never ran", op)
				}
				assertPanicLogged(t, h, op)
				if !strings.Contains(h.logs.String(), `reason="sftp: connection handler panicked"`) {
					t.Fatalf("the session was not closed for the panic:\n%s", h.logs.String())
				}
				if h.sessions() != 1 {
					t.Fatalf("%d sessions after the panic, want only the second", h.sessions())
				}
				if n := h.openHandles(); n != 0 {
					t.Fatalf("%d handle slots left on the surviving session", n)
				}
				if n := h.writers(); n != 0 || h.man.len() != 0 {
					t.Fatalf("write streams %d, temporary records %d left after the panic", n, h.man.len())
				}
				if got := h.read("n.txt"); !strings.HasPrefix(got, "<") {
					t.Fatalf("the panicked session published n.txt = %q", got)
				}
				if r, w := readCloses.Load(), writeCloses.Load(); r != 1 || w != 1 {
					t.Fatalf("panicked session closed %d read and %d write handles, want 1 each", r, w)
				}
				ss1.mu.Lock()
				left := ss1.handles
				ss1.mu.Unlock()
				if left != 0 {
					t.Fatalf("panicked session holds %d handle slots", left)
				}
				if held := h.roots.held(); held != 1 {
					t.Fatalf("%d roots held, want 1 (the second session)", held)
				}
				b, err := c2.OpenFile("a.txt", os.O_RDONLY)
				must(t, err)
				data, err := io.ReadAll(b)
				must(t, err)
				must(t, b.Close())
				if string(data) != "hello" {
					t.Fatalf("second session read %q", data)
				}
				_, c3 := h.sftpClient() // Serve still accepts and admits
				if _, err := c3.Stat("a.txt"); err != nil {
					t.Fatalf("new session after the panic: %v", err)
				}
			})
		})
	}
}
