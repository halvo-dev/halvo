//go:build linux || darwin

package sftp

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// watchSources runs f with the number of sources opened so far whenever one of
// kept content is opened.
func watchSources(t *testing.T, f func(n int64, w *writeStream, s existingSource) existingSource) {
	t.Helper()
	var n atomic.Int64
	open := openExisting
	openExisting = func(w *writeStream) (existingSource, error) {
		s, err := open(w)
		if err != nil {
			return s, err
		}
		return f(n.Add(1), w, s), nil
	}
	t.Cleanup(func() { openExisting = open })
}

// overwrite opens p without TRUNC and replaces its first byte.
func overwrite(t *testing.T, c *sftp.Client, p string) *sftp.File {
	t.Helper()
	f, err := c.OpenFile(p, os.O_WRONLY)
	must(t, err)
	_, err = f.WriteAt([]byte("X"), 0)
	must(t, err)
	return f
}

// TestAttackOneCopyPerServer: the close of a handle that keeps a part of the
// file shares the one copy of a server with every other close and with a new
// size. A second close waits until the first file is published, so two files
// that only fit one after the other both succeed; a new size is refused.
// Task: TASK-0683 AC-01 (S-06)
func TestAttackOneCopyPerServer(t *testing.T) {
	const mib = 1 << 20
	h := newHarness(t, 64*mib)
	h.put("a", strings.Repeat("a", 16*mib))
	h.put("b", strings.Repeat("b", 16*mib)) // 32 MiB used: one copy fits next to the 8 MiB of an open upload, two do not
	_, err := h.roots.root.DiskUsage(t.Context())
	must(t, err)
	_, c := h.sftpClient()
	_, c2 := h.sftpClient()
	_, c3 := h.sftpClient()
	entered, leave, waits := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(leave) })
	defer release()
	var second atomic.Bool
	watchSources(t, func(n int64, w *writeStream, s existingSource) existingSource {
		if n == 1 {
			return &heldSource{existingSource: s, ctx: w.ss.ctx, entered: entered, leave: leave}
		}
		second.Store(true)
		return s
	})
	fa, fb := overwrite(t, c, "/a"), overwrite(t, c2, "/b")
	h.once("Copy.wait", func() { close(waits) })
	closed := make(chan error, 2)
	go func() { closed <- fa.Close() }()
	<-entered
	go func() { closed <- fb.Close() }()
	select {
	case <-waits:
	case err := <-closed:
		t.Fatal("the second close did not wait:", err)
	}
	if second.Load() {
		t.Fatal("two copies at a time")
	}
	h.put("c", "content")
	err = c3.Truncate("/c", 1)
	wantCode(t, "new size next to a copy", err, codeFailure)
	if !strings.Contains(err.Error(), "another file of this server is being copied") {
		t.Fatal(err)
	}
	release()
	must(t, <-closed)
	must(t, <-closed)
	if a, b := h.read("a"), h.read("b"); a != "X"+strings.Repeat("a", 16*mib-1) || b != "X"+strings.Repeat("b", 16*mib-1) {
		t.Fatal("content differs")
	}
	h.wantClean()
}

// TestCopyWaitEnds: a close that waits too long for the copy of another file
// says so and keeps the old file; the end of the session ends the wait too.
// Task: TASK-0683 AC-01 (S-06)
func TestCopyWaitEnds(t *testing.T) {
	for _, name := range []string{"too long", "session"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("f.txt", "content")
			_, c := h.sftpClient()
			f := overwrite(t, c, "/f.txt")
			endCopy, err := h.srv.beginCopy(t.Context(), h.serverID, 0)
			must(t, err)
			watchSources(t, func(int64, *writeStream, existingSource) existingSource {
				t.Error("copied without the place")
				panic("copied without the place")
			})
			if name == "too long" {
				h.srv.copyWait = time.Nanosecond
				err = f.Close()
				wantCode(t, "close", err, codeFailure)
				if !strings.Contains(err.Error(), "another file of this server is being copied") {
					t.Fatal(err)
				}
			} else {
				h.once("Copy.wait", func() {
					h.srv.mu.Lock()
					defer h.srv.mu.Unlock()
					for _, w := range h.srv.writers {
						w.ss.cancel(errIdle)
					}
				})
				if err := f.Close(); err == nil {
					t.Fatal("closed")
				}
			}
			endCopy()
			if h.read("f.txt") != "content" {
				t.Fatal(h.read("f.txt"))
			}
			waitFor(t, func() bool { return h.writers() == 0 })
			h.wantClean()
		})
	}
}

// TestCopyHoldsItsSpace: with the first bytes of the kept rest the space for
// all of it is reserved, so another upload cannot make the copy fail.
// Task: TASK-0683 AC-01 (S-06)
func TestCopyHoldsItsSpace(t *testing.T) {
	const mib = 1 << 20
	h := newHarness(t, 60*mib)
	h.put("a", strings.Repeat("a", 24*mib))
	_, err := h.roots.root.DiskUsage(t.Context())
	must(t, err)
	_, c := h.sftpClient()
	_, c2 := h.sftpClient()
	other := make(chan error, 1)
	watchSources(t, func(_ int64, _ *writeStream, s existingSource) existingSource {
		return &hookedSource{existingSource: s, at: 2 * mib, f: func() {
			f, err := c2.Create("/other") // 24 MiB of the file and 24 of its copy: 16 do not fit
			if err == nil {
				_, err = f.Write(make([]byte, 16*mib))
				if cerr := f.Close(); err == nil {
					err = cerr
				}
			}
			other <- err
		}}
	})
	must(t, overwrite(t, c, "/a").Close())
	wantCode(t, "upload into the reserved space", <-other, codeQuota)
	if h.read("a") != "X"+strings.Repeat("a", 24*mib-1) {
		t.Fatal("content differs")
	}
	h.wantClean()
}

// hookedSource runs f before the first read at or after at.
type hookedSource struct {
	existingSource
	at   int64
	f    func()
	done bool
}

func (s *hookedSource) ReadAt(p []byte, off int64) (int, error) {
	if !s.done && off >= s.at {
		s.done = true
		s.f()
	}
	return s.existingSource.ReadAt(p, off)
}

// TestCopyCountsItsOwnSpaceOnce: the space an upload reserved already is part
// of what the kept rest needs, not on top of it.
// Task: TASK-0683 AC-01 (S-06)
func TestCopyCountsItsOwnSpaceOnce(t *testing.T) {
	const mib = 1 << 20
	h := newHarness(t, 27*mib)
	h.put("a", strings.Repeat("a", 13*mib))
	_, err := h.roots.root.DiskUsage(t.Context())
	must(t, err)
	_, c := h.sftpClient()
	must(t, overwrite(t, c, "/a").Close())
	if h.read("a") != "X"+strings.Repeat("a", 13*mib-1) {
		t.Fatal("content differs")
	}
	h.wantClean()
}

// TestCopyIsActivity: the copy at the close, and the one of a new size, keep
// the session alive: the client waits for the answer and sends nothing
// meanwhile.
// Task: TASK-0683 AC-01
func TestCopyIsActivity(t *testing.T) {
	for name, copies := range map[string]func(c *sftp.Client) error{
		"close":    func(c *sftp.Client) error { return overwrite(t, c, "/f.bin").Close() },
		"new size": func(c *sftp.Client) error { return c.Truncate("/f.bin", 1<<19) },
	} {
		t.Run(name, func(t *testing.T) { copyIsActivity(t, copies) })
	}
}

func copyIsActivity(t *testing.T, copies func(c *sftp.Client) error) {
	h := newHarness(t, 0)
	h.put("f.bin", strings.Repeat("f", 1<<20))
	_, c := h.sftpClient()
	var reads, idle atomic.Int64
	watchSources(t, func(_ int64, w *writeStream, s existingSource) existingSource {
		return timerSource{s, func() {
			// Every read finds the idle timer started again after the last
			// one stopped it.
			reads.Add(1)
			w.ss.mu.Lock()
			defer w.ss.mu.Unlock()
			if !w.ss.idle.Stop() {
				idle.Add(1)
			}
		}}
	})
	must(t, copies(c))
	if reads.Load() < 2 || idle.Load() != 0 {
		t.Fatalf("%d of %d reads without activity", idle.Load(), reads.Load())
	}
}

type timerSource struct {
	existingSource
	read func()
}

func (s timerSource) ReadAt(p []byte, off int64) (int, error) {
	s.read()
	return s.existingSource.ReadAt(p, off)
}

// TestAttackReplacedDuringUpload: a file that takes the path between the open
// and the copy of the kept content is not mixed with the upload: the close
// fails and the new file stays as it is. An upload that keeps nothing replaces
// it, like every other upload.
// Task: TASK-0683 AC-01
func TestAttackReplacedDuringUpload(t *testing.T) {
	h := newHarness(t, 0)
	_, c := h.sftpClient()
	replace := func() {
		h.put("n", "NEW-NEW-NEW")
		must(t, os.Rename(filepath.Join(h.dir, "n"), filepath.Join(h.dir, "f.txt")))
	}
	for name, tt := range map[string]struct {
		flags int
		write string
		at    int64
		size  int64 // set before the close
		want  string
	}{
		"overwrite":             {os.O_WRONLY, "HEL", 0, -1, ""},
		"cut":                   {os.O_WRONLY, "", 0, 4, ""},
		"append":                {os.O_WRONLY | os.O_APPEND, "HEL", 0, -1, ""},
		"resume":                {os.O_WRONLY, "HEL", 11, -1, ""},
		"overwrite as a whole":  {os.O_WRONLY, "HELLO-HELLO", 0, -1, "HELLO-HELLO"},
		"size set to the write": {os.O_WRONLY, "HEL", 0, 3, "HEL"},
	} {
		t.Run(name, func(t *testing.T) {
			h.put("f.txt", "old-old-old")
			f, err := c.OpenFile("/f.txt", tt.flags)
			must(t, err)
			replace()
			if tt.write != "" {
				_, err = f.WriteAt([]byte(tt.write), tt.at)
			}
			if err == nil && tt.size >= 0 {
				must(t, f.Truncate(tt.size))
			}
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if tt.want != "" {
				must(t, err)
			} else {
				wantCode(t, "upload", err, codeFailure)
				if !strings.Contains(err.Error(), "replaced by another one") {
					t.Fatal(err)
				}
				tt.want = "NEW-NEW-NEW"
			}
			if h.read("f.txt") != tt.want {
				t.Fatal(h.read("f.txt"))
			}
			h.wantClean()
		})
	}
}
