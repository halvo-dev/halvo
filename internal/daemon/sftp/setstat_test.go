//go:build linux || darwin

package sftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
)

var (
	oldATime = time.Unix(1_000_000_000, 0)
	oldMTime = time.Unix(1_100_000_000, 0)
)

func be64(n uint64) []byte { return binary.BigEndian.AppendUint64(nil, n) }

func attrsOf(flags uint32, fields ...[]byte) []byte {
	return cat(append([][]byte{be32(flags)}, fields...)...)
}

func timesField(atime, mtime time.Time) []byte {
	return cat(be32(uint32(atime.Unix())), be32(uint32(mtime.Unix()))) //nolint:gosec // test times fit
}

// rawSetstat sends one SETSTAT with exactly these attribute bytes on its own
// session and returns the status.
func rawSetstat(t *testing.T, h *harness, p string, attrs []byte) uint32 {
	t.Helper()
	_, status := runRaw(t, h, []rawRequest{{"setstat", 9, func(id uint32) []byte { return cat(be32(id), sstr(p), attrs) }, false}})
	code, ok := status[1]
	if !ok {
		t.Fatal("setstat not answered")
	}
	return code
}

func (h *harness) wantTimes(name string, atime, mtime time.Time) {
	h.t.Helper()
	var st unix.Stat_t
	must(h.t, unix.Lstat(filepath.Join(h.dir, name), &st))
	a, m := time.Unix(st.Atim.Sec, st.Atim.Nsec), time.Unix(st.Mtim.Sec, st.Mtim.Nsec)
	if !a.Equal(atime) || !m.Equal(mtime) {
		h.t.Fatalf("%s: atime %v mtime %v, want %v and %v", name, a, m, atime, mtime)
	}
}

func (h *harness) wantMode(name string, mode os.FileMode) {
	h.t.Helper()
	info, err := os.Lstat(filepath.Join(h.dir, name))
	must(h.t, err)
	if info.Mode().Perm() != mode {
		h.t.Fatalf("%s: mode %v, want %v", name, info.Mode().Perm(), mode)
	}
}

func (h *harness) age(name string) {
	h.t.Helper()
	must(h.t, os.Chtimes(filepath.Join(h.dir, name), oldATime, oldMTime))
}

// wantClean: no write handle, handle slot, temporary file or buffer is left.
func (h *harness) wantClean() {
	h.t.Helper()
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	if len(h.srv.copying) != 0 {
		h.t.Fatal("a copy is still registered")
	}
	if len(h.srv.held) != 0 {
		h.t.Fatal("a path is still held")
	}
	if len(h.srv.writers) != 0 || h.man.len() != 0 {
		h.t.Fatalf("%d write registrations, %d temporary files left", len(h.srv.writers), h.man.len())
	}
	for _, ss := range h.srv.sessions {
		ss.mu.Lock()
		handles := ss.handles
		ss.mu.Unlock()
		if handles != 0 {
			h.t.Fatalf("%d handles left", handles)
		}
	}
}

// TestSetstatTimes: a client library sets the times of a file and of a
// directory; links, special files and paths outside the tree are refused.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-04
func TestSetstatTimes(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	must(t, os.Mkdir(filepath.Join(h.dir, "world"), 0o700))
	outside := filepath.Join(t.TempDir(), "outside")
	must(t, os.WriteFile(outside, []byte("x"), 0o600))
	must(t, os.Chtimes(outside, oldATime, oldMTime))
	must(t, os.Symlink(outside, filepath.Join(h.dir, "link")))
	must(t, unix.Mkfifo(filepath.Join(h.dir, "fifo"), 0o600))
	_, c := h.sftpClient()
	at, mt := time.Unix(1_200_000_000, 0), time.Unix(4_000_000_000, 0)
	for _, name := range []string{"f.txt", "world"} {
		must(t, c.Chtimes("/"+name, at, mt))
		h.wantTimes(name, at, mt)
	}
	if h.read("f.txt") != "content" {
		t.Fatal(h.read("f.txt"))
	}
	st, err := c.Stat("/f.txt")
	must(t, err)
	if !st.ModTime().Equal(mt) {
		t.Fatalf("stat after setstat: %v", st.ModTime())
	}
	wantCode(t, "times of a link", c.Chtimes("/link", at, mt), codeFailure)
	wantCode(t, "times of a FIFO", c.Chtimes("/fifo", at, mt), codeFailure)
	wantCode(t, "times of a missing file", c.Chtimes("/missing", at, mt), codeNoSuchFile)
	wantCode(t, "times outside the root", c.Chtimes("/../../"+outside, at, mt), codeNoSuchFile)
	var info unix.Stat_t
	must(t, unix.Lstat(outside, &info))
	if info.Mtim.Sec != oldMTime.Unix() {
		t.Fatal("a link target outside the root was changed")
	}
}

// TestAttackSetstatDenied: no attribute of a path on the file denylist can
// be changed, alone or together with others.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-04, AC-05
func TestAttackSetstatDenied(t *testing.T) {
	h := newHarness(t, 0)
	h.put("secret.yml", "secret")
	h.age("secret.yml")
	h.wantMode("secret.yml", 0o600)
	list, err := fs.CompileDenylist([]string{"secret.yml"})
	must(t, err)
	h.deny.Set(list)
	size := be64(3)
	mode, times := be32(0o777), timesField(time.Unix(1, 0), time.Unix(1, 0))
	for name, a := range map[string][]byte{
		"times":     attrsOf(8, times),
		"size":      attrsOf(1, size),
		"same size": attrsOf(1, be64(6)),
		"mode":      attrsOf(4, mode),
		"all":       attrsOf(13, size, mode, times),
	} {
		if code := rawSetstat(t, h, "/secret.yml", a); code != codePermission {
			t.Errorf("%s: status %d", name, code)
		}
	}
	h.wantMode("secret.yml", 0o600)
	h.wantTimes("secret.yml", oldATime, oldMTime)
	if h.read("secret.yml") != "secret" {
		t.Fatal("content changed")
	}
}

// TestSetstatSize: equal, smaller, larger (zero bytes) and 0, through the
// atomic copy path: a new inode with the old mode and no leftovers.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-05
func TestSetstatSize(t *testing.T) {
	h := newHarness(t, 0)
	_, c := h.sftpClient()
	body := strings.Repeat("0123456789", 20_000) // several stream buffers
	inode := func() uint64 {
		var st unix.Stat_t
		must(t, unix.Lstat(filepath.Join(h.dir, "f.bin"), &st))
		return st.Ino
	}
	for name, size := range map[string]int{"equal": len(body), "shrink": 70_001, "grow": len(body) + 100_003, "zero": 0, "by one": len(body) + 1} {
		h.put("f.bin", body)
		must(t, os.Chmod(filepath.Join(h.dir, "f.bin"), 0o640)) //nolint:gosec // the mode under test
		h.age("f.bin")
		before := inode()
		must(t, c.Truncate("/f.bin", int64(size)))
		if size == len(body) {
			h.wantTimes("f.bin", oldATime, oldMTime) // nothing was read or written
		}
		want := body[:min(size, len(body))] + strings.Repeat("\x00", max(size-len(body), 0))
		if got := h.read("f.bin"); got != want {
			t.Fatalf("%s: %d bytes, want %d (or other content)", name, len(got), len(want))
		}
		h.wantMode("f.bin", 0o640)
		if same := inode() == before; same != (size == len(body)) {
			t.Fatalf("%s: same inode %v", name, same)
		}
		h.wantClean()
	}
	// Mode 0 is kept too, although fs reads it as "the default mode".
	h.put("none", "abc")
	must(t, os.Chmod(filepath.Join(h.dir, "none"), 0))
	if os.Getuid() == 0 { // without root the daemon cannot read the file
		must(t, c.Truncate("/none", 2))
	}
	must(t, c.Truncate("/none", 0))
	h.wantMode("none", 0)

	must(t, os.Mkdir(filepath.Join(h.dir, "dir"), 0o700))
	wantCode(t, "size of a directory", c.Truncate("/dir", 1<<20), codeFailure)
	wantCode(t, "size of a missing file", c.Truncate("/missing", 1), codeNoSuchFile)
	must(t, os.Symlink("f.bin", filepath.Join(h.dir, "link")))
	wantCode(t, "size of a link", c.Truncate("/link", 1), codeFailure)
	h.wantClean()
}

// TestSetstatSizeQuota: a size above the disk limit is refused with the
// quota status before a byte is copied; one that does not fit next to the
// used space is refused by the reservation. The file stays as it was.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-02, AC-05
func TestSetstatSizeQuota(t *testing.T) {
	const quota = 256 << 10
	h := newHarness(t, quota)
	h.put("f.bin", "content")
	h.age("f.bin")
	_, c := h.sftpClient()
	copies := 0
	open := openExisting
	openExisting = func(w *writeStream) (existingSource, error) { copies++; return open(w) }
	defer func() { openExisting = open }()
	for _, size := range []uint64{quota + 1, 1 << 62, 1 << 63, 1<<64 - 1} {
		if code := rawSetstat(t, h, "/f.bin", attrsOf(1, be64(size))); code != codeQuota {
			t.Fatalf("size %d: status %d", size, code)
		}
	}
	if copies != 0 {
		t.Fatal("copied before the refusal")
	}
	h.wantTimes("f.bin", oldATime, oldMTime)
	err := c.Truncate("/f.bin", quota)
	wantCode(t, "size that does not fit", err, codeQuota)
	if !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatal(err)
	}
	if h.read("f.bin") != "content" {
		t.Fatal("content changed")
	}
	h.wantClean()
}

// TestSetstatOwner: owner 0/0 (what stat's missing owner reads as) changes
// nothing; any other owner refuses the whole request.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-05
func TestSetstatOwner(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	h.age("f.txt")
	_, c := h.sftpClient()
	must(t, c.Chown("/f.txt", 0, 0))
	h.wantTimes("f.txt", oldATime, oldMTime)
	for _, id := range [][2]int{{1000, 1000}, {0, 1}, {1, 0}, {os.Getuid(), os.Getgid()}} {
		if id == [2]int{0, 0} {
			continue // the test runs as root
		}
		wantCode(t, "other owner", c.Chown("/f.txt", id[0], id[1]), codeUnsupported)
	}
}

// TestAttackSetstatRefusedAppliesNothing: one attribute that cannot be
// applied refuses the whole request; size, mode and times stay.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-05
func TestAttackSetstatRefusedAppliesNothing(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	h.age("f.txt")
	size, mode, times := be64(3), be32(0o777), timesField(time.Unix(1, 0), time.Unix(1, 0))
	pair := func(k, v string) []byte { return cat(be32(1), sstr(k), sstr(v)) }
	for name, tt := range map[string]struct {
		attrs []byte
		code  uint32
	}{
		"other owner":         {attrsOf(0xf, size, be32(1000), be32(1000), mode, times), codeUnsupported},
		"extended":            {attrsOf(0x8000000d, size, mode, times, pair("k", "v")), codeUnsupported},
		"extended, no pair":   {attrsOf(0x8000000d, size, mode, times, be32(0)), codeUnsupported},
		"unknown bit":         {attrsOf(0x1d, size, mode, times), codeUnsupported},
		"unknown bit alone":   {attrsOf(0x10), codeUnsupported},
		"no attribute":        {attrsOf(0), codeUnsupported},
		"setuid":              {attrsOf(0xd, size, be32(0o4755), times), codeUnsupported},
		"size over the limit": {attrsOf(0xd, be64(1<<40), mode, times), codeQuota},
		"trailing bytes":      {attrsOf(0xd, size, mode, times, []byte("x")), codeFailure},
		"cut short":           {attrsOf(0xd, size, mode, times[:6]), codeFailure},
	} {
		if code := rawSetstat(t, h, "/f.txt", tt.attrs); code != tt.code {
			t.Errorf("%s: status %d, want %d", name, code, tt.code)
		}
		h.wantMode("f.txt", 0o600)
		h.wantTimes("f.txt", oldATime, oldMTime)
		if h.read("f.txt") != "content" {
			t.Fatalf("%s: content changed", name)
		}
		h.age("f.txt") // the read above changed the access time
	}
	h.wantClean()
}

// TestSetstatAllInOrder: size, mode and times of one request are all on the
// file afterwards: the times come last, so the copy does not undo them.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-05
func TestSetstatAllInOrder(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	if code := rawSetstat(t, h, "/f.txt", attrsOf(0xf, be64(3), be32(0), be32(0), be32(0o100444), timesField(oldATime, oldMTime))); code != 0 {
		t.Fatalf("status %d", code)
	}
	h.wantTimes("f.txt", oldATime, oldMTime)
	h.wantMode("f.txt", 0o444)
	if got := h.read("f.txt"); got != "con" {
		t.Fatal(got)
	}
}

// TestAttackSetstatResizeIsAtomic: size, mode and times of one request appear
// together with the new content. Nothing is applied by path afterwards, so
// neither a file that takes the path nor read-only mode comes in between.
// Task: TASK-0574 AC-05
func TestAttackSetstatResizeIsAtomic(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	calls := 0
	h.srv.inGate = func(op string) {
		if op == "Setstat" {
			if calls++; calls == 2 { // after the publication
				must(t, os.Remove(filepath.Join(h.dir, "f.txt")))
				h.put("f.txt", "another file")
				h.age("f.txt")
			}
		}
	}
	at, mt := time.Unix(1_200_000_000, 0), time.Unix(1_300_000_000, 0)
	if code := rawSetstat(t, h, "/f.txt", attrsOf(0xd, be64(3), be32(0o444), timesField(at, mt))); code != 0 {
		t.Fatalf("status %d", code)
	}
	if calls != 1 {
		t.Fatalf("the path was changed %d times", calls)
	}
	h.wantTimes("f.txt", at, mt)
	h.wantMode("f.txt", 0o444)
	if h.read("f.txt") != "con" {
		t.Fatal(h.read("f.txt"))
	}

	// A publication that is refused applies none of the three.
	h.put("g.txt", "content")
	h.age("g.txt")
	open := openExisting
	openExisting = func(w *writeStream) (existingSource, error) {
		h.srv.SetReadOnly(true)
		return open(w)
	}
	defer func() { openExisting = open }()
	calls = 0
	if code := rawSetstat(t, h, "/g.txt", attrsOf(0xd, be64(3), be32(0o444), timesField(at, mt))); code != codePermission {
		t.Fatalf("status %d", code)
	}
	h.wantMode("g.txt", 0o600)
	var st unix.Stat_t // the copy read the file: only the modification time is as it was
	must(t, unix.Lstat(filepath.Join(h.dir, "g.txt"), &st))
	if st.Mtim.Sec != oldMTime.Unix() || h.read("g.txt") != "content" {
		t.Fatal("changed by a refused request")
	}
	h.wantClean()
}

// TestSetstatDuringResizeSurvives: mode and times another session sets as soon
// as a resize holds the path, and gets OK for, are those of the new file; they
// are later than the ones of the resize itself.
// Task: TASK-0574 AC-05
func TestSetstatDuringResizeSurvives(t *testing.T) {
	for name, attrs := range map[string][]byte{
		"size alone":           attrsOf(0x1, be64(3)),
		"size, mode and times": attrsOf(0xd, be64(3), be32(0o444), timesField(time.Unix(1, 0), time.Unix(1, 0))),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("f.txt", "content")
			_, c := h.sftpClient()
			hook := func(op string) {
				if op == "Setstat.registered" {
					if err := errors.Join(c.Chmod("/f.txt", 0o640), c.Chtimes("/f.txt", oldATime, oldMTime)); err != nil {
						t.Error(err)
					}
				}
			}
			h.srv.inHandler.Store(&hook)
			if code := rawSetstat(t, h, "/f.txt", attrs); code != 0 {
				t.Fatalf("status %d", code)
			}
			h.wantMode("f.txt", 0o640)
			h.wantTimes("f.txt", oldATime, oldMTime)
			if h.read("f.txt") != "con" {
				t.Fatal(h.read("f.txt"))
			}
			h.wantClean()
		})
	}
}

// TestSetstatPartlyApplied: when the times fail after the mode, the mode
// stays, the client gets a failure and the log names the steps.
// Task: TASK-0574 AC-05
func TestSetstatPartlyApplied(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	hook := func(op string) {
		if op == "Setstat.times" {
			must(t, os.Remove(filepath.Join(h.dir, "f.txt")))
			must(t, os.Symlink("elsewhere", filepath.Join(h.dir, "f.txt")))
		}
	}
	h.srv.inHandler.Store(&hook)
	if code := rawSetstat(t, h, "/f.txt", attrsOf(0xc, be32(0o640), timesField(oldATime, oldMTime))); code != codeFailure {
		t.Fatalf("status %d", code)
	}
	if log := h.logs.String(); !strings.Contains(log, "applied only in part") || !strings.Contains(log, "applied=[mode]") || !strings.Contains(log, "failed=times") {
		t.Fatalf("log: %s", log)
	}
}

// TestSetstatReadOnlyDuringResize: read-only mode that is switched on while
// a resize copies does not wait for the copy, and nothing is published.
// Task: TASK-0574 AC-05
func TestSetstatReadOnlyDuringResize(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	open := openExisting
	openExisting = func(w *writeStream) (existingSource, error) {
		h.srv.SetReadOnly(true) // returns: the resize does not hold the gate
		return open(w)
	}
	defer func() { openExisting = open }()
	_, c := h.sftpClient()
	wantCode(t, "resize", c.Truncate("/f.txt", 3), codePermission)
	if h.read("f.txt") != "content" {
		t.Fatal(h.read("f.txt"))
	}
	h.wantClean()
}

// TestSetstatResizeIsOneWriteStream: a resize takes the write handle of its
// path and one handle slot, and ends with the session.
// Task: TASK-0574 AC-05
func TestSetstatResizeIsOneWriteStream(t *testing.T) {
	h := newHarness(t, 0, withLimits(func(l *Limits) { l.MaxHandles = 1 }))
	h.put("f.txt", "content")
	h.put("g.txt", "other")
	_, c := h.sftpClient()
	_, c2 := h.sftpClient()
	r, err := c.Open("/g.txt")
	must(t, err)
	wantCode(t, "resize over the handle limit", c.Truncate("/f.txt", 3), codeFailure)
	must(t, r.Close())

	entered, leave := make(chan struct{}), make(chan struct{})
	open := openExisting
	openExisting = func(w *writeStream) (existingSource, error) {
		f, err := open(w)
		return &heldSource{existingSource: f, ctx: w.ss.ctx, entered: entered, leave: leave}, err
	}
	defer func() { openExisting = open }()
	done := make(chan error, 1)
	go func() { done <- c.Truncate("/f.txt", 3) }()
	<-entered
	_, err = c2.OpenFile("/f.txt", os.O_WRONLY|os.O_TRUNC)
	wantCode(t, "write during the resize", err, codeFailure)
	wantCode(t, "second resize", c2.Truncate("/f.txt", 5), codeFailure)
	wantCode(t, "rename during the resize", c2.Rename("/f.txt", "/x"), codeFailure)
	close(leave)
	must(t, <-done)
	if h.read("f.txt") != "con" {
		t.Fatal(h.read("f.txt"))
	}
	h.wantClean()

	// The session ends in the middle of the copy: nothing is published.
	entered, leave = make(chan struct{}), make(chan struct{})
	go func() { done <- c.Truncate("/f.txt", 1) }()
	<-entered
	h.srv.mu.Lock()
	var writer *session
	for _, w := range h.srv.writers {
		writer = w.ss
	}
	h.srv.mu.Unlock()
	writer.close(errClientClosed)
	if err := <-done; err == nil {
		t.Fatal("resize of a closed session succeeded")
	}
	waitFor(t, func() bool { return h.sessions() == 1 })
	if h.read("f.txt") != "con" {
		t.Fatal(h.read("f.txt"))
	}
	h.wantClean()
}

// TestAttackSetstatResizePanic: a panic at any point of a resize fails the
// request and leaves nothing behind: the next resize, also of another
// session, and an open for writing work, and the handle slot is free once.
// Task: TASK-0574 AC-05 (T-D03)
func TestAttackSetstatResizePanic(t *testing.T) {
	for _, op := range []string{"Filewrite.register", "WriteStream", "WriteAt", "WriteClose"} {
		t.Run(op, func(t *testing.T) {
			h := newHarness(t, 0)
			h.put("f.txt", "content")
			var armed atomic.Bool
			armed.Store(true)
			hook := func(at string) {
				if at == op && armed.CompareAndSwap(true, false) {
					panic("injected")
				}
			}
			h.srv.inHandler.Store(&hook)
			_, c := h.sftpClient()
			_, c2 := h.sftpClient()
			wantCode(t, "resize that panics", c.Truncate("/f.txt", 3), codeFailure)
			if armed.Load() {
				t.Fatal("no panic")
			}
			if h.read("f.txt") != "content" {
				t.Fatal(h.read("f.txt"))
			}
			h.wantClean()
			must(t, c2.Truncate("/f.txt", 5))
			must(t, c.Truncate("/f.txt", 3))
			if h.read("f.txt") != "con" {
				t.Fatal(h.read("f.txt"))
			}
			f, err := c2.OpenFile("/f.txt", os.O_WRONLY|os.O_TRUNC)
			must(t, err)
			must(t, f.Close())
			h.wantClean()
		})
	}
}

// TestAttackSetstatSizeAmplification: a size that does not fit next to the
// used space, or not above the free-space reserve of the disk, is refused
// before the first byte: the file is not opened and no zero is written.
// Task: TASK-0574 AC-02, AC-05 (S-06)
func TestAttackSetstatSizeAmplification(t *testing.T) {
	const mib = 1 << 20
	for name, tt := range map[string]struct {
		quota, size int64
		code        uint32
		msg         string
	}{
		"quota":        {8 * mib, 7 * mib, codeQuota, "quota exceeded"},
		"quota, whole": {8 * mib, 8 * mib, codeQuota, "quota exceeded"},
		"disk reserve": {1 << 60, 1 << 59, codeFailure, "disk reserve exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tt.quota)
			h.put("big", strings.Repeat("x", 2*mib))
			h.put("f.txt", "content")
			h.age("f.txt")
			_, err := h.roots.root.DiskUsage(t.Context())
			must(t, err)
			var writes, opens atomic.Int64
			hook := func(op string) {
				if op == "WriteAt" {
					writes.Add(1)
					panic("a refused size writes") // instead of filling the disk of this machine
				}
			}
			h.srv.inHandler.Store(&hook)
			open := openExisting
			openExisting = func(w *writeStream) (existingSource, error) { opens.Add(1); return open(w) }
			defer func() { openExisting = open }()
			_, c := h.sftpClient()
			err = c.Truncate("/f.txt", tt.size)
			wantCode(t, "size", err, tt.code)
			if !strings.Contains(err.Error(), tt.msg) {
				t.Fatal(err)
			}
			if writes.Load() != 0 || opens.Load() != 0 {
				t.Fatalf("%d writes and %d copies for a refused request", writes.Load(), opens.Load())
			}
			h.wantTimes("f.txt", oldATime, oldMTime)
			h.wantClean()
			h.srv.inHandler.Store(nil)
			must(t, c.Truncate("/f.txt", 5*mib))
		})
	}
}

// TestSetstatResizeHoldsItsQuota: the space of a resize is reserved before
// its first byte, so an upload cannot take it away halfway.
// Task: TASK-0574 AC-05 (S-06)
func TestSetstatResizeHoldsItsQuota(t *testing.T) {
	const mib = 1 << 20
	h := newHarness(t, 8*mib)
	h.put("f.txt", "content")
	var entered atomic.Bool
	reached, leave := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(leave) })
	defer release()
	hook := func(op string) {
		if op == "WriteStream.read" && entered.CompareAndSwap(false, true) {
			close(reached)
			<-leave
		}
	}
	h.srv.inHandler.Store(&hook)
	_, c := h.sftpClient()
	_, c2 := h.sftpClient()
	done := make(chan error, 1)
	go func() { done <- c.Truncate("/f.txt", 6*mib) }()
	<-reached
	w, err := c2.Create("/up.bin")
	must(t, err)
	_, err = w.Write(make([]byte, 4*mib))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	wantCode(t, "upload into the space of the resize", err, codeQuota)
	release()
	must(t, <-done)
	h.wantClean()
}

// TestAttackSetstatOneResizePerServer: while a size of a server is being
// changed, a second one of another session fails at once, whatever the file
// (requests of one session come one after the other anyway); another server
// is not affected and the place is free again afterwards.
// Task: TASK-0574 AC-05 (S-06)
func TestAttackSetstatOneResizePerServer(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	h.put("g.txt", "other")
	entered, leave := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(leave) })
	defer release()
	open := openExisting
	openExisting = func(w *writeStream) (existingSource, error) {
		f, err := open(w)
		if w.path != "f.txt" {
			return f, err
		}
		return &heldSource{existingSource: f, ctx: w.ss.ctx, entered: entered, leave: leave}, err
	}
	defer func() { openExisting = open }()
	_, c := h.sftpClient()
	_, c2 := h.sftpClient()
	done := make(chan error, 1)
	go func() { done <- c.Truncate("/f.txt", 3) }()
	<-entered
	err := c2.Truncate("/g.txt", 2) // answered while the first one waits
	wantCode(t, "second resize", err, codeFailure)
	if !strings.Contains(err.Error(), "another file of this server is being copied") {
		t.Fatal(err)
	}
	if h.read("g.txt") != "other" {
		t.Fatal(h.read("g.txt"))
	}
	// The place is taken before the space is compared.
	if err := c2.Truncate("/g.txt", 1<<60); err == nil || !strings.Contains(err.Error(), "another file of this server is being copied") {
		t.Fatal(err)
	}
	endCopy, err := h.srv.beginCopy(t.Context(), "other server", 0)
	if err != nil {
		t.Fatal("another server is refused")
	}
	endCopy()
	release()
	must(t, <-done)
	openExisting = open
	must(t, c2.Truncate("/g.txt", 2))
	wantCode(t, "a resize that fails", c2.Truncate("/dir", 2), codeNoSuchFile)
	must(t, c.Truncate("/f.txt", 1))
	h.wantClean()
}

// heldSource holds the first read of the existing content.
type heldSource struct {
	existingSource
	ctx            context.Context
	entered, leave chan struct{}
	held           bool
}

func (s *heldSource) ReadAt(p []byte, off int64) (int, error) {
	if !s.held {
		s.held = true
		close(s.entered)
		select {
		case <-s.leave:
		case <-s.ctx.Done():
			return 0, context.Cause(s.ctx)
		}
	}
	return s.existingSource.ReadAt(p, off)
}

// TestSetstatOnOpenWriteHandle: mode and times wait for the publication
// (sftp put -p sends them before the close); the size may only repeat the
// bytes written so far.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-04, AC-05
func TestSetstatOnOpenWriteHandle(t *testing.T) {
	h := newHarness(t, 0)
	_, c := h.sftpClient()
	w, err := c.Create("/up.bin")
	must(t, err)
	_, err = w.Write([]byte("12345"))
	must(t, err)
	must(t, w.Truncate(5)) // the size so far
	wantCode(t, "shrink while writing", w.Truncate(3), codeFailure)
	err = c.Truncate("/up.bin", 9)
	wantCode(t, "grow while writing", err, codeFailure)
	if !strings.Contains(err.Error(), "file is being written") {
		t.Fatal(err)
	}
	// A refused size takes mode and times of the same request with it.
	if code := rawSetstat(t, h, "/up.bin", attrsOf(0xd, be64(3), be32(0o777), timesField(time.Unix(1, 0), time.Unix(1, 0)))); code != codeFailure {
		t.Fatalf("status %d", code)
	}
	if code := rawSetstat(t, h, "/up.bin", attrsOf(0xd, be64(5), be32(0o640), timesField(oldATime, oldMTime))); code != 0 {
		t.Fatalf("status %d", code)
	}
	st, err := c.Stat("/up.bin")
	must(t, err)
	if !st.ModTime().Equal(oldMTime) || st.Mode().Perm() != 0o640 {
		t.Fatalf("stat of a path being written: %v %v", st.ModTime(), st.Mode())
	}
	if _, err := os.Lstat(filepath.Join(h.dir, "up.bin")); !os.IsNotExist(err) {
		t.Fatal("published before the close")
	}
	_, err = w.Write([]byte("67"))
	must(t, err)
	must(t, w.Close())
	h.wantTimes("up.bin", oldATime, oldMTime)
	h.wantMode("up.bin", 0o640)
	if h.read("up.bin") != "1234567" {
		t.Fatal(h.read("up.bin"))
	}
	h.wantClean()
}

// TestPendingTimesFollowTheUpload: like the pending mode, pending times go to
// the uploaded file, never to another file that took its path meanwhile.
// Task: TASK-0574 AC-04
func TestPendingTimesFollowTheUpload(t *testing.T) {
	h := newHarness(t, 0)
	must(t, os.Mkdir(filepath.Join(h.dir, "dir"), 0o700))
	_, c := h.sftpClient()
	_, c2 := h.sftpClient()
	w, err := c.Create("/dir/f")
	must(t, err)
	_, err = w.Write([]byte("upload"))
	must(t, err)
	must(t, c.Chtimes("/dir/f", oldATime, oldMTime))
	must(t, c2.Rename("/dir", "/moved"))
	must(t, os.Mkdir(filepath.Join(h.dir, "dir"), 0o700))
	h.put("dir/f", "other")
	other := time.Unix(1_300_000_000, 0)
	must(t, os.Chtimes(filepath.Join(h.dir, "dir/f"), other, other))
	must(t, w.Close())
	h.wantTimes("moved/f", oldATime, oldMTime)
	h.wantTimes("dir/f", other, other)
}

// TestPendingAttributesWithoutAWrite: a resumed upload that has nothing left
// to send (sftp put -a -p) still gets its mode and times.
// Task: TASK-0574 AC-04
func TestPendingAttributesWithoutAWrite(t *testing.T) {
	h := newHarness(t, 0)
	h.put("done.bin", "complete")
	_, c := h.sftpClient()
	w, err := c.OpenFile("/done.bin", os.O_WRONLY)
	must(t, err)
	must(t, w.Truncate(8))
	must(t, w.Chmod(0o640))
	must(t, c.Chtimes("/done.bin", oldATime, oldMTime))
	must(t, w.Close())
	h.wantMode("done.bin", 0o640)
	h.wantTimes("done.bin", oldATime, oldMTime)
	if h.read("done.bin") != "complete" {
		t.Fatal(h.read("done.bin"))
	}
	h.wantClean()
}

// TestSetstatNeedsUpdate: files.update is needed for every attribute.
// Task: TASK-0574 AC-05
func TestSetstatNeedsUpdate(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "content")
	h.age("f.txt")
	h.panel.perms = Perms{Read: true, ReadContent: true, Create: true, Delete: true}
	_, c := h.sftpClient()
	wantCode(t, "times", c.Chtimes("/f.txt", time.Unix(1, 0), time.Unix(1, 0)), codePermission)
	wantCode(t, "size", c.Truncate("/f.txt", 1), codePermission)
	wantCode(t, "owner", c.Chown("/f.txt", 0, 0), codePermission)
	h.wantTimes("f.txt", oldATime, oldMTime)
	if !bytes.Equal([]byte(h.read("f.txt")), []byte("content")) {
		t.Fatal(h.read("f.txt"))
	}
}

var _ io.ReaderAt = (*heldSource)(nil)
