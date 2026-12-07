//go:build linux || darwin

package sftp

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC-0003 AC-16, D46: one write handle per path per server; fstat on a
// write handle answers from the stream; fsetstat is pending until
// publication; rename, replace and remove of a path with an open write
// handle fail; read handles fstat the path.
// AC: SPEC-0003 AC-16
func TestOneWriteHandlePerPath(t *testing.T) {
	h := newHarness(t, 0)
	h.put("old.txt", "old")
	_, c := h.sftpClient()
	_, c2 := h.sftpClient() // a second session of the same server

	w, err := c.Create("/up.bin")
	must(t, err)
	// A second write open of the same name fails, in this and another session.
	_, err = c.Create("/up.bin")
	wantCode(t, "second write handle", err, codeFailure)
	_, err = c2.OpenFile("/up.bin", os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	wantCode(t, "write handle in another session", err, codeFailure)
	if !strings.Contains(err.Error(), "file is being written") {
		t.Fatalf("message: %v", err)
	}
	_, err = w.Write([]byte("12345"))
	must(t, err)
	// fstat of the write handle: size = bytes written so far.
	st, err := w.Stat()
	must(t, err)
	if st.Size() != 5 {
		t.Fatalf("fstat on a write handle: size %d", st.Size())
	}
	// fsetstat (mode) is pending until publication.
	must(t, w.Chmod(0600))
	st, err = c.Stat("/up.bin")
	must(t, err)
	if st.Mode().Perm() != 0600 || st.Size() != 5 {
		t.Fatalf("stat of a path being written: %v %d", st.Mode(), st.Size())
	}
	if _, err := os.Lstat(filepath.Join(h.dir, "up.bin")); !os.IsNotExist(err) {
		t.Fatal("published before close")
	}
	// rename, replace and remove of the path being written fail.
	wantCode(t, "rename source", c.Rename("/up.bin", "/x"), codeFailure)
	wantCode(t, "rename onto", c2.Rename("/old.txt", "/up.bin"), codeFailure)
	wantCode(t, "remove", c2.Remove("/up.bin"), codeFailure)
	if h.read("old.txt") != "old" {
		t.Fatal("a refused rename changed something")
	}
	// Reorder: a write ahead of the next offset waits, then drains.
	_, err = w.WriteAt([]byte("CD"), 7)
	must(t, err)
	_, err = w.WriteAt([]byte("AB"), 5)
	must(t, err)
	must(t, w.Close())
	if h.read("up.bin") != "12345ABCD" {
		t.Fatal(h.read("up.bin"))
	}
	info, _ := os.Stat(filepath.Join(h.dir, "up.bin"))
	if info.Mode().Perm() != 0600 {
		t.Fatalf("pending mode not applied: %v", info.Mode())
	}
	// The path is free again.
	again, err := c2.OpenFile("/up.bin", os.O_WRONLY|os.O_TRUNC)
	must(t, err)
	must(t, again.Close())

	// A gap left at close is an incomplete write and publishes nothing.
	g, err := c.Create("/gap.bin")
	must(t, err)
	_, err = g.WriteAt([]byte("later"), 10)
	must(t, err)
	wantCode(t, "close with a gap", g.Close(), codeFailure)
	if _, err := os.Lstat(filepath.Join(h.dir, "gap.bin")); !os.IsNotExist(err) {
		t.Fatal("incomplete write published")
	}
	if h.srv.budgets.used != 0 {
		t.Fatalf("budget leak %d", h.srv.budgets.used)
	}
}

// Two read handles on one file work; a read handle's fstat describes the
// current entry after a rename (documented D46 behavior).
func TestReadHandlesAndRenameBehindThem(t *testing.T) {
	h := newHarness(t, 0)
	h.put("a.txt", "first")
	_, c := h.sftpClient()
	r1, err := c.Open("/a.txt")
	must(t, err)
	r2, err := c.Open("/a.txt")
	must(t, err)
	b1, _ := io.ReadAll(r1)
	b2, _ := io.ReadAll(r2)
	if string(b1) != "first" || string(b2) != "first" {
		t.Fatal(string(b1), string(b2))
	}
	must(t, c.Rename("/a.txt", "/b.txt"))
	h.put("a.txt", "replacement!")
	st, err := r1.Stat() // pkg/sftp sends a path stat for fstat
	must(t, err)
	if st.Size() != int64(len("replacement!")) {
		t.Fatalf("fstat after rename: %d", st.Size())
	}
	// The open descriptor still reads the original content.
	buf := make([]byte, 5)
	n, _ := r1.ReadAt(buf, 0)
	if !bytes.Equal(buf[:n], []byte("first")) {
		t.Fatalf("read after rename: %q", buf[:n])
	}
	must(t, r1.Close())
	must(t, r2.Close())
}

// The handle limit is enforced and released.
func TestHandleLimit(t *testing.T) {
	h := newHarness(t, 0, withLimits(func(l *Limits) { l.MaxHandles = 2 }))
	h.put("f", "x")
	_, c := h.sftpClient()
	a, err := c.Open("/f")
	must(t, err)
	b, err := c.Open("/f")
	must(t, err)
	_, err = c.Open("/f")
	wantCode(t, "third handle", err, codeFailure)
	_, err = c.ReadDir("/")
	wantCode(t, "directory handle over the limit", err, codeFailure)
	must(t, a.Close())
	d, err := c.Open("/f")
	must(t, err)
	must(t, d.Close())
	must(t, b.Close())
}

// TASK-0022 review nit 1: a pending fsetstat is applied to the upload itself
// before publication, never by path afterwards: a parent renamed during the
// upload and a new file at the old path keep their own modes.
func TestPendingModeAppliedBeforePublication(t *testing.T) {
	h := newHarness(t, 0)
	must(t, os.Mkdir(filepath.Join(h.dir, "dir"), 0700))
	_, c := h.sftpClient()
	_, c2 := h.sftpClient()
	w, err := c.Create("/dir/f")
	must(t, err)
	_, err = w.Write([]byte("upload"))
	must(t, err)
	must(t, w.Chmod(0600))
	must(t, c2.Rename("/dir", "/moved")) // a parent rename is not refused
	must(t, os.Mkdir(filepath.Join(h.dir, "dir"), 0700))
	h.put("dir/f", "other")                                // a new file at the old path
	must(t, os.Chmod(filepath.Join(h.dir, "dir/f"), 0644)) //nolint:gosec // the other file's mode under test
	must(t, w.Close())
	if h.read("moved/f") != "upload" {
		t.Fatal(h.read("moved/f"))
	}
	up, _ := os.Stat(filepath.Join(h.dir, "moved/f"))
	other, _ := os.Stat(filepath.Join(h.dir, "dir/f"))
	if up.Mode().Perm() != 0600 || other.Mode().Perm() != 0644 {
		t.Fatalf("upload %v, other file %v", up.Mode(), other.Mode())
	}
}
