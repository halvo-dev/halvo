//go:build linux || darwin

package sftp

import (
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/pkg/sftp"
)

// Task: TASK-0426 AC-01
// Task: TASK-0426 AC-03
// A panic on the request server's read loop while an OPEN or OPENDIR is on
// a worker must wait for that opener through handle tracking, even after
// the inner handler has returned. pkg/sftp skips its own cleanup on this
// path, so the call gate must close every reader, writer and directory, and
// the writer's path must take a new upload.
func TestServePanicTracksOpeningHandles(t *testing.T) {
	for _, test := range []struct {
		op, started, close string
		open               func(*sftp.Client) error
	}{
		{"Filewrite", "Filewrite.started", "WriteClose", func(c *sftp.Client) error {
			return openWrite(c, "a.txt", os.O_WRONLY|os.O_TRUNC)
		}},
		{"Fileread", "Fileread.opened", "ReadClose", func(c *sftp.Client) error {
			return openWrite(c, "a.txt", os.O_RDONLY)
		}},
		{"Filelist", "Filelist.opened", "ListClose", func(c *sftp.Client) error {
			_, err := c.ReadDir("/")
			return err
		}},
	} {
		t.Run(test.op, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				h.put("a.txt", "original")
				_, c1 := h.sftpClient()
				ss := onlySession(t, h)
				_, c2 := h.sftpClient()
				// The read loop waits at "frame.open" while the opener runs;
				// it panics there once the opener is held at its start hook.
				armed := panicOnce(h, "frame.open")
				panicHook := *h.srv.inHandler.Load()
				started, track := make(chan struct{}), make(chan struct{})
				resumeStart, resumeTrack := make(chan struct{}), make(chan struct{})
				releaseStart := sync.OnceFunc(func() { close(resumeStart) })
				releaseTrack := sync.OnceFunc(func() { close(resumeTrack) })
				t.Cleanup(releaseTrack)
				t.Cleanup(releaseStart)
				var closes atomic.Int32
				hook := func(at string) {
					switch at {
					case "frame.open":
						<-started
					case test.started:
						close(started)
						<-resumeStart
					case test.op + ".track":
						close(track)
						<-resumeTrack
					case test.close:
						closes.Add(1)
					}
					panicHook(at)
				}
				h.srv.inHandler.Store(&hook)
				opened := make(chan error, 1)
				go func() { opened <- test.open(c1) }()
				<-started
				synctest.Wait()
				if armed.Load() {
					t.Fatal("serve panic hook never ran")
				}
				ss.calls.mu.Lock()
				stopped := ss.calls.stopped
				ss.calls.mu.Unlock()
				if !stopped {
					t.Fatal("serve panic did not stop the call gate")
				}
				releaseStart()
				<-track
				synctest.Wait()
				ss.calls.mu.Lock()
				active := ss.calls.active
				ss.calls.mu.Unlock()
				if active != 1 {
					t.Fatalf("%d active calls before tracking the handle, want 1", active)
				}
				select {
				case <-ss.done:
					t.Fatal("session cleanup finished before tracking the handle")
				default:
				}
				releaseTrack()
				<-ss.done
				if err := <-opened; err == nil {
					t.Fatal("open succeeded after serve panic")
				}
				synctest.Wait()
				assertPanicLogged(t, h, "frame.open")
				ss.mu.Lock()
				left := ss.handles
				ss.mu.Unlock()
				ss.calls.mu.Lock()
				tracked := len(ss.calls.open)
				ss.calls.mu.Unlock()
				if left != 0 || tracked != 0 || closes.Load() != 1 {
					t.Fatalf("handle slots %d, tracked %d, closes %d; want 0, 0, 1", left, tracked, closes.Load())
				}
				if h.writers() != 0 || h.man.len() != 0 || h.roots.held() != 1 {
					t.Fatalf("writers %d, temporary records %d, roots %d; want 0, 0, 1", h.writers(), h.man.len(), h.roots.held())
				}
				// Stop holding hooks before opening another handle of the same kind.
				h.srv.inHandler.Store(nil)
				f, err := c2.OpenFile("a.txt", os.O_WRONLY|os.O_TRUNC)
				must(t, err)
				_, err = f.Write([]byte("replacement"))
				must(t, err)
				must(t, f.Close())
				r, err := c2.Open("a.txt")
				must(t, err)
				data, err := io.ReadAll(r)
				must(t, err)
				must(t, r.Close())
				if string(data) != "replacement" {
					t.Fatalf("later upload read back %q", data)
				}
			})
		})
	}
}

// Task: TASK-0426 AC-02
// A Filewrite that passed its handle slot before its session closed does
// not register a writer afterwards: close has already aborted the session's
// streams, so a late writer would hold the path (or publish) with no owner.
func TestClosedSessionRegistersNoWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.put("a.txt", "original")
		_, c1 := h.sftpClient()
		ss := onlySession(t, h)
		_, c2 := h.sftpClient()
		held, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		t.Cleanup(release)
		var registered atomic.Bool
		hook := func(at string) {
			switch at {
			case "Filewrite.register":
				close(held)
				<-resume
			case "Filewrite":
				registered.Store(true)
			}
		}
		h.srv.inHandler.Store(&hook)
		opened := make(chan error, 1)
		go func() { opened <- openWrite(c1, "a.txt", os.O_WRONLY|os.O_TRUNC) }()
		<-held
		ss.close(errClientClosed)
		release()
		<-ss.done
		if err := <-opened; err == nil {
			t.Fatal("open succeeded on a closed session")
		}
		synctest.Wait()
		if registered.Load() {
			t.Fatal("a closed session registered a writer")
		}
		if h.writers() != 0 || h.man.len() != 0 {
			t.Fatalf("writers %d, temporary records %d; want 0, 0", h.writers(), h.man.len())
		}
		ss.mu.Lock()
		left := ss.handles
		ss.mu.Unlock()
		if left != 0 {
			t.Fatalf("closed session holds %d handle slots", left)
		}
		h.srv.inHandler.Store(nil)
		f, err := c2.OpenFile("a.txt", os.O_WRONLY|os.O_TRUNC)
		must(t, err)
		_, err = f.Write([]byte("replacement"))
		must(t, err)
		must(t, f.Close())
		if got := h.read("a.txt"); got != "replacement" {
			t.Fatalf("later upload left %q", got)
		}
	})
}

// Task: TASK-0426 AC-01
// A panic inside an opener's call after its handle was wrapped never hands
// the handle to pkg/sftp: open aborts and closes it, so no slot, writer or
// temporary file stays behind and the session keeps working.
func TestOpenerPanicAfterWrapReleasesHandle(t *testing.T) {
	for _, test := range []struct {
		op, close string
		open      func(*sftp.Client) error
	}{
		{"Filewrite", "WriteClose", func(c *sftp.Client) error { return openWrite(c, "a.txt", os.O_WRONLY|os.O_TRUNC) }},
		{"Fileread", "ReadClose", func(c *sftp.Client) error { return openWrite(c, "a.txt", os.O_RDONLY) }},
		{"Filelist", "ListClose", func(c *sftp.Client) error { _, err := c.ReadDir("/"); return err }},
	} {
		t.Run(test.op, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("a.txt", "original")
			_, c := h.sftpClient()
			armed := panicOnce(h, test.op+".track")
			panicHook := *h.srv.inHandler.Load()
			var closes atomic.Int32
			hook := func(at string) {
				if at == test.close {
					closes.Add(1)
				}
				panicHook(at)
			}
			h.srv.inHandler.Store(&hook)
			if err := test.open(c); err == nil {
				t.Fatal("open succeeded although its call panicked")
			}
			if armed.Load() {
				t.Fatal("panic hook never ran")
			}
			assertPanicLogged(t, h, test.op+".track")
			if closes.Load() != 1 || h.openHandles() != 0 || h.writers() != 0 || h.man.len() != 0 {
				t.Fatalf("closes %d, handle slots %d, writers %d, temporary records %d; want 1, 0, 0, 0",
					closes.Load(), h.openHandles(), h.writers(), h.man.len())
			}
			if got := h.read("a.txt"); got != "original" {
				t.Fatalf("aborted write changed a.txt to %q", got)
			}
			h.srv.inHandler.Store(nil)
			f, err := c.OpenFile("a.txt", os.O_WRONLY|os.O_TRUNC)
			must(t, err)
			_, err = f.Write([]byte("replacement"))
			must(t, err)
			must(t, f.Close())
			if got := h.read("a.txt"); got != "replacement" {
				t.Fatalf("later upload left %q", got)
			}
		})
	}
}
