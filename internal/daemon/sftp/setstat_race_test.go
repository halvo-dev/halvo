//go:build linux || darwin

package sftp

import (
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// once runs f the first time a handler reaches op.
func (h *harness) once(op string, f func()) *atomic.Bool {
	var reached atomic.Bool
	hook := func(at string) {
		if at == op && reached.CompareAndSwap(false, true) {
			f()
		}
	}
	h.srv.inHandler.Store(&hook)
	return &reached
}

// openPending opens f.txt for writing and sets a mode and times on the handle.
func (h *harness) openPending(flags int) *sftp.File {
	h.t.Helper()
	_, c := h.sftpClient()
	f, err := c.OpenFile("/f.txt", flags)
	must(h.t, err)
	if flags&os.O_TRUNC != 0 {
		_, err = f.Write([]byte("new"))
		must(h.t, err)
	}
	must(h.t, f.Chmod(0o604))
	must(h.t, c.Chtimes("/f.txt", time.Unix(1_200_000_000, 0), time.Unix(1_200_000_000, 0)))
	return f
}

// TestSetstatDuringPublication: mode and times that another session sets are
// not lost when the new file is published between the two places they go to,
// the old file and the open handle.
// Task: TASK-0574 AC-05
func TestSetstatDuringPublication(t *testing.T) {
	for name, tt := range map[string]struct {
		start func(h *harness) (publish func() error)
		want  string
	}{
		"upload": {func(h *harness) func() error {
			return h.openPending(os.O_WRONLY | os.O_TRUNC).Close
		}, "new"},
		"handle without a write": {func(h *harness) func() error {
			return h.openPending(os.O_WRONLY).Close
		}, "content"},
		"resize": {func(h *harness) func() error {
			_, c := h.sftpClient()
			done, leave, ready := make(chan error, 1), make(chan struct{}), make(chan struct{})
			hook := func(op string) {
				if op == "WriteClose" {
					close(ready)
					<-leave
				}
			}
			h.srv.inHandler.Store(&hook)
			go func() { done <- c.Truncate("/f.txt", 3) }()
			<-ready
			return func() error { close(leave); return <-done }
		}, "con"},
	} {
		for _, kind := range []string{"mode", "times"} {
			t.Run(name+", "+kind, func(t *testing.T) {
				h := newHarness(t, 0)
				h.put("f.txt", "content")
				_, c := h.sftpClient()
				publish := tt.start(h)
				published := h.once("Setstat.pending", func() { must(t, publish()) })
				if kind == "mode" {
					must(t, c.Chmod("/f.txt", 0o640))
					h.wantMode("f.txt", 0o640)
				} else {
					must(t, c.Chtimes("/f.txt", oldATime, oldMTime))
					h.wantTimes("f.txt", oldATime, oldMTime)
				}
				if !published.Load() || h.read("f.txt") != tt.want {
					t.Fatal(published.Load(), h.read("f.txt"))
				}
				h.wantClean()
			})
		}
	}
}

// TestSetstatWaitsForTheHandle: a handle that took its own values already and
// is still setting them does not overwrite what another session sets now: that
// request waits for the end of the handle.
// Task: TASK-0574 AC-05
func TestSetstatWaitsForTheHandle(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	_, c := h.sftpClient()
	f := h.openPending(os.O_WRONLY)
	closing, leave, closed := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	release := sync.OnceFunc(func() { close(leave) })
	var first atomic.Bool
	hook := func(op string) {
		switch {
		case op == "Setstat.times" && first.CompareAndSwap(false, true): // of the handle, its mode is set
			close(closing)
			<-leave
		case op == "Setstat.wait":
			release()
		}
	}
	h.srv.inHandler.Store(&hook)
	go func() { closed <- f.Close() }()
	<-closing
	err := c.Chtimes("/f.txt", oldATime, oldMTime)
	release() // answered without waiting
	must(t, err)
	must(t, <-closed)
	h.wantTimes("f.txt", oldATime, oldMTime)
	h.wantMode("f.txt", 0o604)
	h.wantClean()
}

// TestSetstatKeepsNewHandlesOff: a handle that is opened while a setstat of
// its path runs waits for it, so it takes over the new mode instead of the one
// it saw before.
// Task: TASK-0574 AC-05
func TestSetstatKeepsNewHandlesOff(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	_, c := h.sftpClient()
	_, c2 := h.sftpClient()
	type result struct {
		f   interface{ Close() error }
		err error
	}
	opened := make(chan result, 1)
	ready := make(chan struct{})
	proceed := sync.OnceFunc(func() { close(ready) })
	var started atomic.Bool
	hook := func(op string) {
		switch {
		case op == "Filewrite.wait":
			proceed()
		case op == "Setstat.free" && started.CompareAndSwap(false, true):
			go func() {
				f, err := c2.OpenFile("/f.txt", os.O_WRONLY|os.O_TRUNC)
				opened <- result{f, err}
				proceed() // opened without waiting
			}()
			<-ready
		}
	}
	h.srv.inHandler.Store(&hook)
	must(t, c.Chmod("/f.txt", 0o640))
	r := <-opened
	must(t, r.err)
	must(t, r.f.Close())
	h.wantMode("f.txt", 0o640)
	h.wantClean()
}

// TestSetstatOutlivesAFailedUpload: what another session sets while a file is
// uploaded, and gets OK for, stays when the upload ends without a new file.
// Task: TASK-0574 AC-05
func TestSetstatOutlivesAFailedUpload(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	_, c := h.sftpClient()
	conn, c2 := h.sftpClient()
	f, err := c2.OpenFile("/f.txt", os.O_WRONLY|os.O_TRUNC)
	must(t, err)
	_, err = f.Write([]byte("part"))
	must(t, err)
	must(t, c.Chmod("/f.txt", 0o640))
	must(t, c.Chtimes("/f.txt", oldATime, oldMTime))
	must(t, conn.Close())
	waitFor(t, func() bool { return h.sessions() == 1 })
	h.wantMode("f.txt", 0o640)
	h.wantTimes("f.txt", oldATime, oldMTime)
	if h.read("f.txt") != "content" {
		t.Fatal(h.read("f.txt"))
	}
	h.wantClean()
}

// TestRefusedOpenTakesNoPath: an open for writing that the user may not do is
// refused before the handle takes the path.
// Task: TASK-0574 AC-05
func TestRefusedOpenTakesNoPath(t *testing.T) {
	for name, tt := range map[string]struct {
		perms Perms
		path  string
		flags int
		code  uint32
	}{
		"no update": {Perms{Read: true, ReadContent: true, Create: true}, "/f.txt", os.O_WRONLY | os.O_TRUNC, codePermission},
		"no create": {Perms{Read: true, ReadContent: true, Update: true}, "/new", os.O_WRONLY | os.O_CREATE, codePermission},
		"missing":   {Perms{Read: true, ReadContent: true, Update: true}, "/new", os.O_WRONLY, codeNoSuchFile},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("f.txt", "content")
			h.panel.perms = tt.perms
			_, c := h.sftpClient()
			reached := h.once("Filewrite.register", func() {})
			_, err := c.OpenFile(tt.path, tt.flags)
			wantCode(t, "open", err, tt.code)
			if reached.Load() {
				t.Fatal("the handle took the path")
			}
			h.wantClean()
		})
	}
}

// A stat of the path by another session finds a handle that is just being
// opened; the race detector watches what both of them touch.
//
// Task: TASK-0574
func TestStatWhileAHandleOpens(t *testing.T) {
	for name, open := range map[string]struct {
		hook string
		do   func(*sftp.Client) error
	}{
		"upload": {"Filewrite", func(c *sftp.Client) error {
			f, err := c.OpenFile("/f.txt", os.O_WRONLY|os.O_APPEND)
			if err != nil {
				return err
			}
			return f.Close()
		}},
		"resize": {"Setstat.registered", func(c *sftp.Client) error { return c.Truncate("/f.txt", 3) }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("f.txt", "content")
			_, c := h.sftpClient()
			stats := make(chan struct{})
			h.once(open.hook, func() {
				w := h.srv.writerFor(h.serverID, "f.txt")
				go func() {
					defer close(stats)
					_ = w.stat("f.txt")
				}()
			})
			must(t, open.do(c))
			<-stats
		})
	}
}
