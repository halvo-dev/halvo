//go:build linux || darwin

package sftp

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// tree renders every entry under dir (mode, size, content hash) so a test
// can prove that nothing changed on disk.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var rows []string
	err := filepath.WalkDir(dir, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		row := strings.TrimPrefix(p, dir) + " " + info.Mode().String() + " " + info.ModTime().UTC().Format(time.RFC3339Nano)
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p) //nolint:gosec // test temp dir
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			row += " " + hex.EncodeToString(sum[:])
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(rows)
	return strings.Join(rows, "\n")
}

// readOnlyFixture is the tree every read-only case runs against.
func readOnlyFixture(t *testing.T, h *harness) {
	t.Helper()
	h.put("a.txt", "alpha")
	h.put("b.txt", "bravo")
	must(t, os.Mkdir(filepath.Join(h.dir, "dir"), 0700))
	must(t, os.Mkdir(filepath.Join(h.dir, "empty"), 0700))
	h.put("dir/c.txt", "charlie")
}

// openWrite opens a write handle and returns only the open's error.
func openWrite(c *sftp.Client, p string, flags int) error {
	f, err := c.OpenFile(p, flags)
	if err == nil {
		_ = f.Close()
	}
	return err
}

// SPEC-0010 AC-05, negative case 1: in read-only mode every SFTP request
// that can change the server's files is refused with permission denied
// before anything reaches the filesystem, and every read keeps working.
// The table names the pkg/sftp request method each row reaches; the
// completeness check below fails when a write method is left out.
// AC: SPEC-0010 AC-05
func TestReadOnlyRefusesEveryWriteRequest(t *testing.T) {
	h := newHarness(t, 0)
	readOnlyFixture(t, h)
	_, c := h.sftpClient()
	h.srv.SetReadOnly(true)
	before := tree(t, h.dir)

	writes := []struct {
		method, name string
		op           func() error
	}{
		{"Put", "open write+create new", func() error { return openWrite(c, "/new.txt", os.O_WRONLY|os.O_CREATE) }},
		{"Put", "open create exclusive", func() error { return openWrite(c, "/new.txt", os.O_WRONLY|os.O_CREATE|os.O_EXCL) }},
		{"Put", "open read+write+create (Create)", func() error { _, err := c.Create("/a.txt"); return err }},
		{"Put", "open truncate existing", func() error { return openWrite(c, "/a.txt", os.O_WRONLY|os.O_TRUNC) }},
		{"Put", "open append existing", func() error { return openWrite(c, "/a.txt", os.O_WRONLY|os.O_APPEND) }},
		{"Put", "open write existing (resume)", func() error { return openWrite(c, "/a.txt", os.O_WRONLY) }},
		{"Put", "open read+write existing", func() error { return openWrite(c, "/a.txt", os.O_RDWR) }},
		{"Put", "open write in subdirectory", func() error { return openWrite(c, "/dir/d.txt", os.O_WRONLY|os.O_CREATE) }},
		{"Setstat", "setstat permissions", func() error { return c.Chmod("/a.txt", 0o644) }},
		{"Setstat", "setstat times", func() error { return c.Chtimes("/a.txt", time.Unix(1, 0), time.Unix(1, 0)) }},
		{"Setstat", "setstat size", func() error { return c.Truncate("/a.txt", 0) }},
		{"Setstat", "setstat owner", func() error { return c.Chown("/a.txt", 0, 0) }},
		{"Setstat", "fsetstat on a read handle", func() error {
			f, err := c.Open("/a.txt")
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			return f.Chmod(0o644)
		}},
		{"Rename", "rename", func() error { return c.Rename("/a.txt", "/z.txt") }},
		{"Rename", "rename onto existing", func() error { return c.Rename("/a.txt", "/b.txt") }},
		{"PosixRename", "posix-rename@openssh.com", func() error { return c.PosixRename("/a.txt", "/z.txt") }},
		{"Remove", "remove", func() error { return c.Remove("/a.txt") }},
		{"Remove", "remove in subdirectory", func() error { return c.Remove("/dir/c.txt") }},
		{"Rmdir", "rmdir", func() error { return c.RemoveDirectory("/empty") }},
		{"Mkdir", "mkdir", func() error { return c.Mkdir("/newdir") }},
		{"Symlink", "symlink", func() error { return c.Symlink("/a.txt", "/link") }},
		{"Link", "hardlink@openssh.com", func() error { return c.Link("/a.txt", "/hard") }},
	}
	covered := map[string]bool{}
	for _, w := range writes {
		covered[w.method] = true
		wantCode(t, w.name, w.op(), codePermission)
	}
	// Every method pkg/sftp v1.13.12 routes to FilePut or FileCmd except
	// StatVFS, which only reads (request.go call()).
	for _, m := range []string{"Put", "Setstat", "Rename", "PosixRename", "Remove", "Rmdir", "Mkdir", "Symlink", "Link"} {
		if !covered[m] {
			t.Errorf("write method %s has no read-only row", m)
		}
	}
	if after := tree(t, h.dir); after != before {
		t.Fatalf("read-only mode changed the server's files:\nbefore\n%s\nafter\n%s", before, after)
	}
	if n := h.man.len(); n != 0 {
		t.Fatalf("%d temporary files reserved in read-only mode", n)
	}

	// Reads keep working: opendir/readdir, stat, lstat, fstat, open read,
	// realpath, statvfs.
	entries, err := c.ReadDir("/")
	must(t, err)
	if len(entries) != 4 {
		t.Fatalf("readdir: %d entries", len(entries))
	}
	_, err = c.Stat("/a.txt")
	must(t, err)
	_, err = c.Lstat("/dir")
	must(t, err)
	f, err := c.Open("/dir/c.txt")
	must(t, err)
	b, err := io.ReadAll(f)
	must(t, err)
	if string(b) != "charlie" {
		t.Fatalf("read: %q", b)
	}
	_, err = f.Stat()
	must(t, err)
	must(t, f.Close())
	_, err = c.RealPath("/dir/../a.txt")
	must(t, err)
	_, err = c.StatVFS("/")
	must(t, err)

	// Turned off, the same session writes again.
	h.srv.SetReadOnly(false)
	w, err := c.Create("/new.txt")
	must(t, err)
	_, err = w.Write([]byte("november"))
	must(t, err)
	must(t, w.Close())
	if got := h.read("new.txt"); got != "november" {
		t.Fatalf("write after read-only: %q", got)
	}
	must(t, c.Mkdir("/newdir"))
}

// The handler level, without a client: every FileCmd method, including one
// pkg/sftp does not know, and every open for writing are refused.
func TestReadOnlyHandlersRefuseEveryMethod(t *testing.T) {
	h := newHarness(t, 0)
	readOnlyFixture(t, h)
	_, _ = h.sftpClient()
	h.srv.mu.Lock()
	var ss *session
	for _, s := range h.srv.sessions {
		ss = s
	}
	h.srv.mu.Unlock()
	if ss == nil {
		t.Fatal("no session")
	}
	hd := &handlers{ss: ss}
	h.srv.SetReadOnly(true)
	before := tree(t, h.dir)
	for _, m := range []string{"Setstat", "Rename", "PosixRename", "Remove", "Rmdir", "Mkdir", "Symlink", "Link", "Unknown"} {
		r := sftp.NewRequest(m, "/a.txt")
		r.Target = "/z.txt"
		if m == "Rmdir" {
			r.Filepath = "/empty"
		}
		var err error
		if m == "PosixRename" {
			err = hd.PosixRename(r)
		} else {
			err = hd.Filecmd(r)
		}
		if err != errPermission { //nolint:errorlint // the fixed status value itself
			t.Errorf("Filecmd %s: %v, want permission denied", m, err)
		}
	}
	for _, p := range []string{"/a.txt", "/new.txt"} {
		if _, err := hd.Filewrite(sftp.NewRequest("Put", p)); err != errPermission { //nolint:errorlint // the fixed status value itself
			t.Errorf("Filewrite %s: %v, want permission denied", p, err)
		}
	}
	if _, err := hd.Fileread(sftp.NewRequest("Get", "/a.txt")); err != nil {
		t.Errorf("Fileread in read-only mode: %v", err)
	}
	if after := tree(t, h.dir); after != before {
		t.Fatalf("handlers changed files:\n%s\n%s", before, after)
	}
	ss.mu.Lock()
	handles := ss.handles
	ss.mu.Unlock()
	if handles != 1 { // the read handle above; refused opens hold none
		t.Fatalf("handles %d", handles)
	}
}

// SPEC-0010 D29: a write handle opened before the switch gets permission
// denied at its next WriteAt and publishes nothing at Close; one whose next
// request is Close is discarded there. A handle opened before a read-only
// period stays refused after it ends; new handles write again.
func TestReadOnlyOpenWriteHandles(t *testing.T) {
	h := newHarness(t, 0)
	h.put("existing.txt", "old content")
	_, c := h.sftpClient()

	// 1. New file, written before the switch, WriteAt after it.
	created, err := c.OpenFile("/created.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	must(t, err)
	_, err = created.Write([]byte("first chunk "))
	must(t, err)
	// 2. Truncating an existing file, Close right after the switch.
	trunc, err := c.OpenFile("/existing.txt", os.O_WRONLY|os.O_TRUNC)
	must(t, err)
	_, err = trunc.Write([]byte("replacement"))
	must(t, err)
	// 3. A new file that has not been written yet.
	appendH, err := c.OpenFile("/existing.txt.2", os.O_WRONLY|os.O_CREATE)
	must(t, err)
	// 4. Opened before a read-only period that ends before its next request.
	survivor, err := c.OpenFile("/survivor.txt", os.O_WRONLY|os.O_CREATE)
	must(t, err)
	_, err = survivor.Write([]byte("before"))
	must(t, err)

	h.srv.SetReadOnly(true)
	_, err = created.Write([]byte("second chunk"))
	wantCode(t, "WriteAt after the switch", err, codePermission)
	wantCode(t, "Close after a refused WriteAt", created.Close(), codePermission)
	wantCode(t, "Close of a written handle after the switch", trunc.Close(), codePermission)
	wantCode(t, "Close of an unwritten handle after the switch", appendH.Close(), codePermission)

	h.srv.SetReadOnly(false)
	_, err = survivor.Write([]byte(" after"))
	wantCode(t, "WriteAt after a read-only period", err, codePermission)
	wantCode(t, "Close after a read-only period", survivor.Close(), codePermission)

	if got := h.read("existing.txt"); got != "old content" {
		t.Errorf("existing.txt published: %q", got)
	}
	for _, name := range []string{"created.txt", "existing.txt.2", "survivor.txt"} {
		if _, err := os.Lstat(filepath.Join(h.dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s published: %v", name, err)
		}
	}
	if n := h.man.len(); n != 0 {
		t.Fatalf("%d temporary files left behind", n)
	}
	for _, k := range []string{"created.txt", "existing.txt", "existing.txt.2", "survivor.txt"} {
		if h.srv.writerFor(h.serverID, k) != nil {
			t.Fatalf("write handle of %s still registered", k)
		}
	}

	// A handle opened after the period writes and publishes normally.
	fresh, err := c.OpenFile("/existing.txt", os.O_WRONLY|os.O_TRUNC)
	must(t, err)
	_, err = fresh.Write([]byte("new content"))
	must(t, err)
	must(t, fresh.Close())
	if got := h.read("existing.txt"); got != "new content" {
		t.Fatalf("after read-only: %q", got)
	}
}

// awaitSwitchPending returns once SetReadOnly waits for the gate's write
// lock: from then on a new read lock fails (sync.RWMutex.TryRLock), so the
// switch has reached admission and only the held operation keeps it from
// completing. A switch that returns first fails the test: it did not wait
// for the operation. This is the synchronization seam of the tests below;
// the deadline is only a watchdog.
func awaitSwitchPending(t *testing.T, s *Server, switched <-chan struct{}, what string) {
	t.Helper()
	watchdog := time.Now().Add(time.Minute)
	for s.ro.mu.TryRLock() {
		s.ro.mu.RUnlock()
		select {
		case <-switched:
			t.Fatalf("SetReadOnly returned while %s was running", what)
		default:
		}
		if time.Now().After(watchdog) {
			t.Fatal("watchdog: SetReadOnly never reached the gate")
		}
		runtime.Gosched()
	}
	select {
	case <-switched:
		t.Fatalf("SetReadOnly returned while %s was running", what)
	default:
	}
}

// switchAsync starts SetReadOnly(true) and returns the channel closed when
// it returned.
func switchAsync(s *Server) <-chan struct{} {
	switched := make(chan struct{})
	go func() {
		s.SetReadOnly(true)
		close(switched)
	}()
	return switched
}

// The switch waits for every mutation that already passed the gate, and no
// mutation passes after it.
func TestReadOnlySwitchWaitsForAdmittedMutations(t *testing.T) {
	h := newHarness(t, 0)
	release, err := h.srv.admitWrite(nil)
	must(t, err)
	switched := switchAsync(h.srv)
	awaitSwitchPending(t, h.srv, switched, "an admitted mutation")
	release()
	<-switched
	if _, err := h.srv.admitWrite(nil); err != errPermission { //nolint:errorlint // the fixed status value itself
		t.Fatalf("mutation admitted after the switch: %v", err)
	}
	if _, err := h.srv.writeEpoch(); err != errPermission { //nolint:errorlint // the fixed status value itself
		t.Fatalf("write handle admitted after the switch: %v", err)
	}
	h.srv.SetReadOnly(true) // idempotent: no new epoch
	h.srv.SetReadOnly(false)
	epoch, err := h.srv.writeEpoch()
	must(t, err)
	if epoch != 1 || !h.srv.writable(epoch) || h.srv.writable(0) {
		t.Fatalf("epoch %d", epoch)
	}
}

// holdInGate makes the next admitted operation op block inside the gate
// until the returned release is called; entered is closed once it is there.
// A failing test releases it in its cleanup, before the harness stops.
func holdInGate(t *testing.T, h *harness, op string) (entered <-chan struct{}, release func()) {
	in, out := make(chan struct{}), make(chan struct{})
	var held, released sync.Once
	h.srv.inGate = func(got string) {
		if got != op {
			return
		}
		held.Do(func() {
			close(in)
			<-out
		})
	}
	release = func() { released.Do(func() { close(out) }) }
	t.Cleanup(release)
	return in, release
}

// A real Mkdir and a real Close publication held inside the gate: the
// switch waits for each, the held operation completes as admitted before
// the switch, and the same operation is refused after it.
func TestReadOnlySwitchWaitsForInFlightOperations(t *testing.T) {
	t.Run("Filecmd", func(t *testing.T) {
		h := newHarness(t, 0)
		_, c := h.sftpClient()
		entered, release := holdInGate(t, h, "Mkdir")
		done := make(chan error, 1)
		go func() { done <- c.Mkdir("/held") }()
		<-entered
		switched := switchAsync(h.srv)
		awaitSwitchPending(t, h.srv, switched, "an admitted Mkdir")
		release()
		must(t, <-done)
		<-switched
		if st, err := os.Lstat(filepath.Join(h.dir, "held")); err != nil || !st.IsDir() {
			t.Fatalf("admitted Mkdir not applied: %v", err)
		}
		wantCode(t, "Mkdir after the switch", c.Mkdir("/later"), codePermission)
	})
	t.Run("Close", func(t *testing.T) {
		h := newHarness(t, 0)
		_, c := h.sftpClient()
		f, err := c.OpenFile("/held.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
		must(t, err)
		_, err = f.Write([]byte("published"))
		must(t, err)
		entered, release := holdInGate(t, h, "Close")
		done := make(chan error, 1)
		go func() { done <- f.Close() }()
		<-entered // fs is publishing inside Close's admitted section
		switched := switchAsync(h.srv)
		awaitSwitchPending(t, h.srv, switched, "an admitted Close")
		release()
		must(t, <-done)
		<-switched
		if got := h.read("held.txt"); got != "published" {
			t.Fatalf("admitted Close not published: %q", got)
		}
		g, err := c.OpenFile("/later.txt", os.O_WRONLY|os.O_CREATE)
		if err == nil {
			_ = g.Close()
		}
		wantCode(t, "open after the switch", err, codePermission)
	})
}
