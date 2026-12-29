//go:build linux || darwin

package sftp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// TestOverwriteWithoutTruncate: a handle on an existing file without TRUNC
// whose first write is at 0 writes the file anew in order and keeps the rest
// at the close, unless the size was set on it.
// Task: TASK-0683 AC-01
func TestOverwriteWithoutTruncate(t *testing.T) {
	const old = "hello world"
	write := func(s string, off int64) func(*sftp.File) error {
		return func(f *sftp.File) error { _, err := f.WriteAt([]byte(s), off); return err }
	}
	size := func(n int64) func(*sftp.File) error { return func(f *sftp.File) error { return f.Truncate(n) } }
	for name, tt := range map[string]struct {
		steps []func(*sftp.File) error
		want  string
		code  uint32 // of the last step or the close; 0 = success
	}{
		"shorter keeps the rest":       {[]func(*sftp.File) error{write("HEL", 0), write("LO", 3)}, "HELLO world", 0},
		"whole":                        {[]func(*sftp.File) error{write("HELLO WORLD", 0)}, "HELLO WORLD", 0},
		"longer":                       {[]func(*sftp.File) error{write("HELLO", 0), write(" WORLD, all", 5)}, "HELLO WORLD, all", 0},
		"size set at the end":          {[]func(*sftp.File) error{write("HELLO", 0), size(5)}, "HELLO", 0},
		"size set, then more":          {[]func(*sftp.File) error{write("HELLO", 0), size(5), write("!", 5)}, "HELLO!", 0},
		"size that keeps a part":       {[]func(*sftp.File) error{write("HELLO", 0), size(8)}, "HELLO wo", 0},
		"size cut twice":               {[]func(*sftp.File) error{write("HELLO", 0), size(8), size(6)}, "HELLO ", 0},
		"size as it is":                {[]func(*sftp.File) error{write("HELLO", 0), size(11)}, "HELLO world", 0},
		"size of the longer file":      {[]func(*sftp.File) error{write("HELLO WORLD, all", 0), size(16)}, "HELLO WORLD, all", 0},
		"emptied before the write":     {[]func(*sftp.File) error{size(0), write("HELLO", 0)}, "HELLO", 0},
		"cut before the write":         {[]func(*sftp.File) error{size(8), write("HELLO", 0)}, "HELLO wo", 0},
		"cut, then written at the end": {[]func(*sftp.File) error{size(5), write("!", 5)}, "hello!", 0},
		"cut without a write":          {[]func(*sftp.File) error{size(5)}, "hello", 0},
		"emptied without a write":      {[]func(*sftp.File) error{size(0)}, "", 0},
		"nothing done":                 {nil, old, 0},
		"written at the old end":       {[]func(*sftp.File) error{write("!", 11)}, old + "!", 0},
		"written at the old end, cut":  {[]func(*sftp.File) error{size(5), write("!", 11)}, old, codeUnsupported},
		"size over the file":           {[]func(*sftp.File) error{write("HELLO", 0), size(12)}, "", codeFailure},
		"size below the writes":        {[]func(*sftp.File) error{write("HELLO", 0), size(4)}, "", codeFailure},
		"size over the file, first":    {[]func(*sftp.File) error{size(12)}, "", codeFailure},
		"random write":                 {[]func(*sftp.File) error{write("X", 2)}, old, codeUnsupported},
		"random write over the end":    {[]func(*sftp.File) error{write("X", 12)}, old, codeUnsupported},
		"write again at the start":     {[]func(*sftp.File) error{write("HELLO", 0), write("J", 0)}, old, codeUnsupported},
		"write with a gap":             {[]func(*sftp.File) error{write("HELLO", 0), write("X", 7)}, old, codeFailure},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("f.txt", old)
			must(t, os.Chmod(filepath.Join(h.dir, "f.txt"), 0o640)) //nolint:gosec // the mode under test
			_, c := h.sftpClient()
			f, err := c.OpenFile("/f.txt", os.O_WRONLY|os.O_CREATE)
			must(t, err)
			for i, step := range tt.steps {
				if err = step(f); err != nil && i < len(tt.steps)-1 {
					t.Fatal(err)
				}
				if h.read("f.txt") != old {
					t.Fatal("changed before the close")
				}
			}
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if tt.code != 0 {
				wantCode(t, "refused", err, tt.code)
			} else {
				must(t, err)
			}
			if got := h.read("f.txt"); got != tt.want && (tt.code == 0 || tt.want != "") {
				t.Fatalf("%q, want %q", got, tt.want)
			}
			h.wantMode("f.txt", 0o640)
			h.wantClean()
		})
	}
}

// TestOverwriteStat: stat of a path that is being overwritten names the size
// the file has when the handle is closed now.
// Task: TASK-0683 AC-01
func TestOverwriteStat(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "hello world")
	_, c := h.sftpClient()
	f, err := c.OpenFile("/f.txt", os.O_WRONLY)
	must(t, err)
	size := func(want int64) {
		t.Helper()
		st, err := f.Stat()
		must(t, err)
		if st.Size() != want {
			t.Fatalf("size %d, want %d", st.Size(), want)
		}
	}
	size(11)
	_, err = f.WriteAt([]byte("HELLO"), 0)
	must(t, err)
	size(11)
	must(t, f.Truncate(7))
	size(7)
	_, err = f.WriteAt([]byte(", you"), 5)
	must(t, err)
	size(10)
	must(t, f.Chmod(0o604))
	must(t, c.Chtimes("/f.txt", oldATime, oldMTime))
	must(t, f.Close())
	h.wantMode("f.txt", 0o604)
	h.wantTimes("f.txt", oldATime, oldMTime)
	if h.read("f.txt") != "HELLO, you" {
		t.Fatal(h.read("f.txt"))
	}
}

// TestFirstWriteOvertaken: pkg/sftp hands pipelined writes to several workers.
// Whichever reaches a handle without TRUNC first, the handle goes by the
// first one in the file; a write that no earlier one follows is refused.
// Task: TASK-0683 AC-01
func TestFirstWriteOvertaken(t *testing.T) {
	type chunk struct {
		off  int64
		data string
	}
	for name, tt := range map[string]struct {
		flags  int
		old    string
		chunks []chunk // in the order they arrive
		want   string
		waits  bool // the first one waits for firstWriteWait
		code   uint32
	}{
		"overwrite, ambiguous":    {0, "old!", []chunk{{4, "efgh"}, {0, "abcd"}}, "abcdefgh", false, 0},
		"overwrite, third first":  {0, "old!", []chunk{{8, "ijkl"}, {4, "efgh"}, {0, "abcd"}}, "abcdefghijkl", false, 0},
		"overwrite, keeps":        {0, "0123456789", []chunk{{2, "cd"}, {0, "ab"}}, "abcd456789", false, 0},
		"empty file":              {0, "", []chunk{{4, "efgh"}, {0, "abcd"}}, "abcdefgh", false, 0},
		"resume":                  {0, "old!", []chunk{{4, "abcd"}}, "old!abcd", true, 0},
		"resume, second first":    {0, "old!", []chunk{{8, "efgh"}, {4, "abcd"}}, "old!abcdefgh", true, 0},
		"append, second first":    {os.O_APPEND, "old!", []chunk{{8, "efgh"}, {4, "abcd"}}, "old!abcdefgh", true, 0},
		"append from 0, reversed": {os.O_APPEND, "old!", []chunk{{4, "efgh"}, {0, "abcd"}}, "old!abcdefgh", false, 0},
		"random alone":            {0, "old!", []chunk{{2, "x"}}, "old!", true, codeUnsupported},
		"resume of a large file":  {0, strings.Repeat("x", 64), []chunk{{64, "abcd"}}, strings.Repeat("x", 64) + "abcd", false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0, withLimits(func(l *Limits) { l.ReorderBytes = 64 }))
				h.put("f.txt", tt.old)
				_, c := h.sftpClient()
				f, err := c.OpenFile("/f.txt", os.O_WRONLY|tt.flags)
				must(t, err)
				h.srv.mu.Lock()
				w := h.srv.writers[writerKey(h.serverID, "f.txt")]
				h.srv.mu.Unlock()
				start := time.Now()
				results := make(chan error, len(tt.chunks))
				for _, p := range tt.chunks {
					go func() { _, err := w.WriteAt([]byte(p.data), p.off); results <- err }()
					synctest.Wait() // it waits or is done before the next one comes
				}
				for range tt.chunks {
					if e := <-results; e != nil {
						err = e
					}
				}
				if waited := time.Since(start); waited != 0 != tt.waits || waited > firstWriteWait {
					t.Fatalf("waited %v", waited)
				}
				if tt.code != 0 {
					wantCode(t, "write", asStatus(err), tt.code)
					_ = f.Close()
				} else {
					must(t, err)
					must(t, f.Close())
				}
				if h.read("f.txt") != tt.want {
					t.Fatalf("%q, want %q", h.read("f.txt"), tt.want)
				}
				h.wantClean()
			})
		})
	}
}

// asStatus is err as the client gets it.
func asStatus(err error) error {
	var st *statusError
	if errors.As(err, &st) && errors.Is(st.code, sftp.ErrSSHFxOpUnsupported) {
		return &sftp.StatusError{Code: codeUnsupported}
	}
	return err
}

// TestFirstWriteWaitEnds: a write that waits for an earlier one ends with its
// session or with read-only mode, and nothing is published.
// Task: TASK-0683 AC-01
func TestFirstWriteWaitEnds(t *testing.T) {
	for name, end := range map[string]func(h *harness, w *writeStream){
		"session closed": func(_ *harness, w *writeStream) { w.ss.close(errIdle) },
		"read-only":      func(h *harness, _ *writeStream) { h.srv.SetReadOnly(true) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				h.put("f.txt", "old!")
				_, c := h.sftpClient()
				f, err := c.OpenFile("/f.txt", os.O_WRONLY)
				must(t, err)
				h.srv.mu.Lock()
				w := h.srv.writers[writerKey(h.serverID, "f.txt")]
				h.srv.mu.Unlock()
				result := make(chan error, 1)
				go func() { _, err := w.WriteAt([]byte("x"), 4); result <- err }()
				synctest.Wait()
				end(h, w)
				if err := <-result; err == nil {
					t.Fatal("written")
				}
				_ = f.Close()
				synctest.Wait()
				if h.read("f.txt") != "old!" {
					t.Fatal(h.read("f.txt"))
				}
				h.wantClean()
			})
		})
	}
}

// TestAttackOverwriteRest: the copy of the rest is reserved like every write:
// what does not fit is refused before it is read. Read-only mode, the end of
// the session and a panic during the copy publish nothing and leave nothing.
// Task: TASK-0683 AC-01 (S-06, T-D03)
func TestAttackOverwriteRest(t *testing.T) {
	body := strings.Repeat("0123456789abcdef", 200<<10/16)
	for name, tt := range map[string]struct {
		quota int64
		open  func(h *harness, w *writeStream) // instead of the open of the rest
		code  uint32
	}{
		"kept":      {0, func(*harness, *writeStream) {}, 0},
		"quota":     {256 << 10, nil, codeQuota},
		"read-only": {0, func(h *harness, _ *writeStream) { h.srv.SetReadOnly(true) }, codePermission},
		"panic":     {0, func(*harness, *writeStream) { panic("injected") }, codeFailure},
		"session":   {0, func(_ *harness, w *writeStream) { w.ss.cancel(errIdle) }, codeFailure},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tt.quota)
			h.put("f.bin", body)
			_, err := h.roots.root.DiskUsage(t.Context())
			must(t, err)
			var opens, sources, closes atomic.Int64
			open := openExisting
			openExisting = func(w *writeStream) (existingSource, error) {
				opens.Add(1)
				if tt.open != nil {
					tt.open(h, w)
				}
				f, err := open(w)
				if err == nil {
					sources.Add(1)
				}
				return countedSource{f, &closes}, err
			}
			defer func() { openExisting = open }()
			_, c := h.sftpClient()
			f, err := c.OpenFile("/f.bin", os.O_WRONLY)
			must(t, err)
			_, err = f.WriteAt([]byte("X"), 0)
			must(t, err)
			err, want := f.Close(), body
			if tt.code == 0 {
				must(t, err)
				want = "X" + body[1:]
			} else {
				wantCode(t, "close", err, tt.code)
			}
			if (opens.Load() != 0) != (tt.open != nil) {
				t.Fatalf("%d copies", opens.Load())
			}
			if closes.Load() != sources.Load() {
				t.Fatalf("%d of %d sources closed", closes.Load(), sources.Load())
			}
			if h.read("f.bin") != want {
				t.Fatal("content differs")
			}
			h.wantClean()
		})
	}
}

// countedSource counts the closes of the existing content.
type countedSource struct {
	existingSource
	closes *atomic.Int64
}

func (s countedSource) Close() error { s.closes.Add(1); return s.existingSource.Close() }

// TestAttackOverwriteOfARecreatedFile: a process in the container deletes the
// file and creates another one while an upload of it is open. A file system like
// ext4 gives the new file the number of the old one at once; the upload still
// notices and publishes no mixture of both.
// Task: TASK-0683 AC-01
func TestAttackOverwriteOfARecreatedFile(t *testing.T) {
	for name, flags := range map[string]int{"overwrite": os.O_WRONLY, "append": os.O_WRONLY | os.O_APPEND} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			_, c := h.sftpClient()
			for range 10 {
				h.put("f.txt", "old-old-old")
				f, err := c.OpenFile("/f.txt", flags)
				must(t, err)
				must(t, os.Remove(filepath.Join(h.dir, "f.txt")))
				h.put("f.txt", "NEW-NEW-NEW")
				_, err = f.WriteAt([]byte("HEL"), 0)
				if cerr := f.Close(); err == nil && cerr == nil {
					t.Error("closed with success")
				}
				if got := h.read("f.txt"); got != "NEW-NEW-NEW" {
					t.Fatalf("content %q", got)
				}
			}
			h.wantClean()
		})
	}
}

// TestOverwriteHoldsItsSource: the file that an upload may keep a part of is
// open until the upload ends, whatever ends it, and counts as a handle.
// Task: TASK-0683 AC-01 (S-08)
func TestOverwriteHoldsItsSource(t *testing.T) {
	for name, end := range map[string]func(*harness, *ssh.Client, *sftp.File){
		"close without a write": func(_ *harness, _ *ssh.Client, f *sftp.File) { must(t, f.Close()) },
		"close": func(_ *harness, _ *ssh.Client, f *sftp.File) {
			_, err := f.WriteAt([]byte("X"), 0)
			must(t, err)
			must(t, f.Close())
		},
		"write that is refused": func(_ *harness, _ *ssh.Client, f *sftp.File) {
			if _, err := f.WriteAt([]byte("X"), 3); err == nil {
				t.Error("write in the middle")
			}
		},
		"lost connection": func(_ *harness, sc *ssh.Client, _ *sftp.File) { _ = sc.Close() },
		"revocation":      func(h *harness, _ *ssh.Client, _ *sftp.File) { h.authz.revoke(h.userID, 1<<60) },
		"read-only": func(h *harness, _ *ssh.Client, f *sftp.File) {
			h.srv.SetReadOnly(true)
			if f.Close() == nil {
				t.Error("closed with success")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("f.txt", strings.Repeat("content", 1<<18)) // longer than the reorder window
			sc, c := h.sftpClient()
			f, err := c.OpenFile("/f.txt", os.O_WRONLY)
			must(t, err)
			w := h.srv.writerFor(h.serverID, "f.txt")
			w.mu.Lock()
			pin, _ := w.pin.(*fs.Reader)
			w.mu.Unlock()
			if n := h.openHandles(); pin == nil || n != 2 {
				t.Fatalf("source %v, %d handles", pin, n)
			}
			end(h, sc, f)
			waitFor(t, func() bool { return h.openHandles() <= 1 && h.writers() == 0 })
			if _, err := pin.ReadAt(make([]byte, 1), 0); err == nil {
				t.Error("the source is still open")
			}
			_ = f.Close()
			waitFor(t, func() bool { return h.openHandles() == 0 })
		})
	}
	t.Run("limit", func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) { l.MaxHandles = 1 }))
		h.put("f.txt", "content")
		_, c := h.sftpClient()
		if _, err := c.OpenFile("/f.txt", os.O_WRONLY); err == nil {
			t.Error("the source is not counted")
		}
		waitFor(t, func() bool { return h.openHandles() == 0 && h.writers() == 0 })
		f, err := c.OpenFile("/f.txt", os.O_WRONLY|os.O_TRUNC) // keeps nothing
		must(t, err)
		must(t, f.Close())
	})
}

// TestAttackOverwriteOfAHardLink: a file with a second name is refused at the
// open, not only at the first write.
// Task: TASK-0683 AC-01
func TestAttackOverwriteOfAHardLink(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	must(t, os.Link(filepath.Join(h.dir, "f.txt"), filepath.Join(h.dir, "g.txt")))
	_, c := h.sftpClient()
	for name, flags := range map[string]int{"overwrite": os.O_WRONLY, "append": os.O_WRONLY | os.O_APPEND} {
		if _, err := c.OpenFile("/f.txt", flags); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	waitFor(t, func() bool { return h.openHandles() == 0 && h.writers() == 0 })
	if h.read("f.txt") != "content" || h.read("g.txt") != "content" {
		t.Errorf("content %q, %q", h.read("f.txt"), h.read("g.txt"))
	}
}

// TestOverwriteOfAFileReplacedAtTheOpen: the upload is about the file that it
// holds open, not about the one that was there a moment earlier.
// Task: TASK-0683 AC-01
func TestOverwriteOfAFileReplacedAtTheOpen(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	_, c := h.sftpClient()
	reached := h.once("pinSource", func() {
		must(t, os.Remove(filepath.Join(h.dir, "f.txt")))
		h.put("f.txt", "another content")
	})
	f := overwrite(t, c, "/f.txt")
	must(t, f.Close())
	if got := h.read("f.txt"); got != "Xnother content" || !reached.Load() {
		t.Errorf("content %q", got)
	}
	h.wantClean()
}

// TestSizeSetWhileAHandleCloses: a size that another session sets while a handle
// closes holds when it was answered with success, else it is refused.
// Task: TASK-0683 AC-01
func TestSizeSetWhileAHandleCloses(t *testing.T) {
	size := func(n int64, ok bool) func(*testing.T, *sftp.Client) {
		return func(t *testing.T, c *sftp.Client) {
			if err := c.Truncate("/f.txt", n); (err == nil) != ok {
				t.Errorf("size %d: %v", n, err)
			}
		}
	}
	for name, tt := range map[string]struct {
		write string
		admit func(*testing.T, *sftp.Client) // after the close looked at the size
		copy  []func(*testing.T, *sftp.Client)
		want  string
	}{
		"without a write":            {"", size(3, true), nil, "con"},
		"without a write, then less": {"", size(3, true), []func(*testing.T, *sftp.Client){size(2, false), size(7, false), size(3, true)}, "con"},
		"to nothing":                 {"", size(0, true), nil, ""},
		"to what was written":        {"CO", nil, []func(*testing.T, *sftp.Client){size(2, false), size(4, false), size(7, true)}, "COntent"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("f.txt", "content")
			_, c := h.sftpClient()
			_, c2 := h.sftpClient()
			copied := false
			open := openExisting
			openExisting = func(w *writeStream) (existingSource, error) {
				copied = true
				for _, step := range tt.copy {
					step(t, c2)
				}
				return open(w)
			}
			defer func() { openExisting = open }()
			f, err := c.OpenFile("/f.txt", os.O_WRONLY)
			must(t, err)
			if tt.write != "" {
				_, err = f.WriteAt([]byte(tt.write), 0)
				must(t, err)
			}
			if tt.admit != nil {
				h.once("WriteClose.admit", func() { tt.admit(t, c2) })
			}
			must(t, f.Close())
			if got := h.read("f.txt"); got != tt.want || copied != (tt.want != "") {
				t.Errorf("content %q, copied %v", got, copied)
			}
			h.srv.SetReadOnly(true) // the close left the gate
			h.wantClean()
		})
	}
}
