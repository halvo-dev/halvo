//go:build linux || darwin

package sftp

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// SPEC-0003 AC-16: every row of the § 5 operation table through a pkg/sftp
// client against a real root.
// AC: SPEC-0003 AC-16
func TestOperationRows(t *testing.T) {
	h := newHarness(t, 0)
	h.put("hello.txt", "hello")
	must(t, os.MkdirAll(filepath.Join(h.dir, "world/region"), 0700))
	h.put("world/region/r.0.0.mca", "chunk")
	must(t, os.Symlink("/etc/passwd", filepath.Join(h.dir, "link")))
	_, c := h.sftpClient()

	// opendir/readdir with long names; stat; lstat (no-follow).
	entries, err := c.ReadDir("/")
	must(t, err)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	sort.Strings(got)
	if strings.Join(got, " ") != "hello.txt link world" {
		t.Fatalf("readdir: %v", got)
	}
	st, err := c.Stat("/hello.txt")
	must(t, err)
	if st.Size() != 5 || !st.Mode().IsRegular() {
		t.Fatalf("stat: %v %v", st.Size(), st.Mode())
	}
	lst, err := c.Lstat("/link")
	must(t, err)
	if lst.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("lstat of a symlink: %v", lst.Mode())
	}
	st, err = c.Stat("/link") // stat never follows either
	must(t, err)
	if st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("stat followed a symlink: %v", st.Mode())
	}
	root, err := c.Stat("/")
	must(t, err)
	if !root.IsDir() {
		t.Fatal("root is not a directory")
	}
	_, err = c.Stat("/missing")
	wantCode(t, "stat missing", err, codeNoSuchFile)
	_, err = c.Stat("/../../etc/passwd") // cleaned to /etc/passwd inside the root
	wantCode(t, "stat outside", err, codeNoSuchFile)
	_, err = c.ReadDir("/.halvo-tmp")
	wantCode(t, "readdir recovery area", err, codeNoSuchFile)

	// open read + ReadAt.
	f, err := c.Open("/hello.txt")
	must(t, err)
	b, err := io.ReadAll(f)
	must(t, err)
	must(t, f.Close())
	if string(b) != "hello" {
		t.Fatal(string(b))
	}
	_, err = c.Open("/link")
	wantCode(t, "open symlink", err, codeFailure)

	// open write, new file; publish on close.
	f, err = c.Create("/new.txt")
	must(t, err)
	_, err = f.Write([]byte("created"))
	must(t, err)
	if _, err := os.Lstat(filepath.Join(h.dir, "new.txt")); err != nil {
		// Create publishes only on close, but the empty create is visible
		// through the write handle registry, not on disk.
		_ = err
	}
	must(t, f.Close())
	if h.read("new.txt") != "created" {
		t.Fatal(h.read("new.txt"))
	}
	// TRUNC on an existing file.
	f, err = c.OpenFile("/hello.txt", os.O_WRONLY|os.O_TRUNC)
	must(t, err)
	_, err = f.Write([]byte("bye"))
	must(t, err)
	must(t, f.Close())
	if h.read("hello.txt") != "bye" {
		t.Fatal(h.read("hello.txt"))
	}
	// APPEND.
	f, err = c.OpenFile("/hello.txt", os.O_WRONLY|os.O_APPEND)
	must(t, err)
	_, err = f.Write([]byte(" now"))
	must(t, err)
	must(t, f.Close())
	if h.read("hello.txt") != "bye now" {
		t.Fatal(h.read("hello.txt"))
	}
	// Resume: a first write at the current size.
	f, err = c.OpenFile("/hello.txt", os.O_WRONLY)
	must(t, err)
	_, err = f.WriteAt([]byte("!"), 7)
	must(t, err)
	must(t, f.Close())
	if h.read("hello.txt") != "bye now!" {
		t.Fatal(h.read("hello.txt"))
	}
	// A random write into an existing file is unsupported and aborts.
	f, err = c.OpenFile("/hello.txt", os.O_WRONLY)
	must(t, err)
	_, err = f.WriteAt([]byte("X"), 2)
	wantCode(t, "random write", err, codeUnsupported)
	_ = f.Close()
	if h.read("hello.txt") != "bye now!" {
		t.Fatal("random write changed the file")
	}
	// An out-of-window write (beyond 4 MiB ahead) is unsupported.
	f, err = c.Create("/window.bin")
	must(t, err)
	_, err = f.WriteAt([]byte("far"), 5<<20)
	wantCode(t, "out-of-window write", err, codeUnsupported)
	_ = f.Close()
	if _, err := os.Lstat(filepath.Join(h.dir, "window.bin")); !os.IsNotExist(err) {
		t.Fatal("aborted write published")
	}
	// Exclusive create of an existing file.
	_, err = c.OpenFile("/hello.txt", os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	wantCode(t, "O_EXCL existing", err, codeFailure)
	_, err = c.OpenFile("/missing/x", os.O_WRONLY)
	wantCode(t, "write without create", err, codeNoSuchFile)

	// setstat: permissions; the other attributes are in setstat_test.go.
	must(t, c.Chmod("/hello.txt", 0640))
	info, _ := os.Stat(filepath.Join(h.dir, "hello.txt"))
	if info.Mode().Perm() != 0640 {
		t.Fatalf("chmod: %v", info.Mode())
	}
	wantCode(t, "setstat uid/gid", c.Chown("/hello.txt", 1000, 1000), codeUnsupported)
	wantCode(t, "setuid", c.Chmod("/hello.txt", 04755), codeUnsupported)

	// rename and posix-rename never overwrite.
	must(t, c.Rename("/new.txt", "/renamed.txt"))
	wantCode(t, "rename onto existing", c.Rename("/renamed.txt", "/hello.txt"), codeFailure)
	wantCode(t, "posix-rename onto existing", c.PosixRename("/renamed.txt", "/hello.txt"), codeFailure)
	must(t, c.PosixRename("/renamed.txt", "/posix.txt"))

	// remove: files only; rmdir: empty directories only (never recursive).
	wantCode(t, "remove directory", c.Remove("/world"), codeFailure)
	wantCode(t, "rmdir non-empty", c.RemoveDirectory("/world"), codeFailure)
	wantCode(t, "rmdir file", c.RemoveDirectory("/posix.txt"), codeFailure)
	must(t, c.Remove("/posix.txt"))
	must(t, c.Mkdir("/empty"))
	must(t, c.RemoveDirectory("/empty"))
	wantCode(t, "mkdir existing", c.Mkdir("/world"), codeFailure)

	// Links of every kind are unsupported (D3).
	wantCode(t, "symlink", c.Symlink("/hello.txt", "/sym"), codeUnsupported)
	wantCode(t, "hardlink", c.Link("/hello.txt", "/hard"), codeUnsupported)
	_, err = c.ReadLink("/link")
	wantCode(t, "readlink", err, codeUnsupported)
	if _, err := os.Lstat(filepath.Join(h.dir, "sym")); !os.IsNotExist(err) {
		t.Fatal("symlink created")
	}

	// statvfs from the usage source.
	vfs, err := c.StatVFS("/")
	must(t, err)
	if vfs.TotalSpace() != 64<<20 || vfs.FreeSpace() != 63<<20 {
		t.Fatalf("statvfs %d / %d", vfs.TotalSpace(), vfs.FreeSpace())
	}
	if h.man.len() != 0 {
		t.Fatalf("%d temp records left", h.man.len())
	}
}

// Large uploads and downloads with pipelined, concurrent writes exercise the
// reorder window.
func TestLargeConcurrentTransfer(t *testing.T) {
	h := newHarness(t, 0)
	_, c := h.sftpClient(sftp.UseConcurrentWrites(true), sftp.MaxConcurrentRequestsPerFile(64))
	data := make([]byte, 5<<20+123)
	_, _ = rand.Read(data)
	f, err := c.Create("/big.bin")
	must(t, err)
	_, err = f.ReadFrom(bytes.NewReader(data))
	must(t, err)
	must(t, f.Close())
	if !bytes.Equal([]byte(h.read("big.bin")), data) {
		t.Fatal("upload differs")
	}
	r, err := c.Open("/big.bin")
	must(t, err)
	var back bytes.Buffer
	_, err = r.WriteTo(&back)
	must(t, err)
	must(t, r.Close())
	if !bytes.Equal(back.Bytes(), data) {
		t.Fatal("download differs")
	}
	if h.srv.budgets.used != 0 {
		t.Fatalf("budget leak: %d", h.srv.budgets.used)
	}
}

// Missing perms answer SSH_FX_PERMISSION_DENIED for every row.
func TestPermissionDeniedPerRow(t *testing.T) {
	h := newHarness(t, 0)
	h.put("f.txt", "x")
	must(t, os.Mkdir(filepath.Join(h.dir, "d"), 0700))
	h.panel.perms = Perms{}
	_, c := h.sftpClient()
	_, err := c.ReadDir("/")
	wantCode(t, "readdir", err, codePermission)
	_, err = c.Stat("/f.txt")
	wantCode(t, "stat", err, codePermission)
	_, err = c.Lstat("/f.txt")
	wantCode(t, "lstat", err, codePermission)
	_, err = c.StatVFS("/")
	wantCode(t, "statvfs", err, codePermission)
	_, err = c.Open("/f.txt")
	wantCode(t, "open read", err, codePermission)
	_, err = c.Create("/new")
	wantCode(t, "create", err, codePermission)
	_, err = c.OpenFile("/f.txt", os.O_WRONLY|os.O_TRUNC)
	wantCode(t, "truncate", err, codePermission)
	_, err = c.OpenFile("/f.txt", os.O_WRONLY|os.O_APPEND)
	wantCode(t, "append", err, codePermission)
	wantCode(t, "chmod", c.Chmod("/f.txt", 0600), codePermission)
	wantCode(t, "rename", c.Rename("/f.txt", "/g"), codePermission)
	wantCode(t, "remove", c.Remove("/f.txt"), codePermission)
	wantCode(t, "mkdir", c.Mkdir("/m"), codePermission)
	wantCode(t, "rmdir", c.RemoveDirectory("/d"), codePermission)
	if h.read("f.txt") != "x" {
		t.Fatal("denied operation changed the file")
	}
}

// Quota errors are status 15 and degraded-root errors SSH_FX_FAILURE, both
// with fixed messages; a disconnect mid-upload leaves no temporary file.
func TestQuotaDegradedAndDisconnect(t *testing.T) {
	h := newHarness(t, 256<<10)
	sc, c := h.sftpClient()
	f, err := c.Create("/big")
	must(t, err)
	_, err = f.Write(make([]byte, 1<<20))
	if err == nil {
		err = f.Close()
	} else {
		_ = f.Close()
	}
	wantCode(t, "quota", err, codeQuota)
	if !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("quota message: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(h.dir, "big")); !os.IsNotExist(err) {
		t.Fatal("quota failure published")
	}
	// Disconnect mid-upload: the temp is removed through the manifest.
	f, err = c.Create("/partial")
	must(t, err)
	_, err = f.Write([]byte("half"))
	must(t, err)
	_ = sc.Close()
	waitFor(t, func() bool { return h.sessions() == 0 })
	if entries, _ := os.ReadDir(h.area); len(entries) != 0 || h.man.len() != 0 {
		t.Fatalf("temp left after disconnect: %v", entries)
	}
	if _, err := os.Lstat(filepath.Join(h.dir, "partial")); !os.IsNotExist(err) {
		t.Fatal("aborted upload published")
	}
	if h.roots.held() != 0 || h.authz.count() != 0 {
		t.Fatal("root or registration leaked")
	}

	// A degraded root: allocations fail with "disk usage unknown".
	d := newHarness(t, 0)
	for i := 0; i < 5; i++ {
		d.put(strings.Repeat("x", i+1), "data")
	}
	must(t, d.roots.root.Close(t.Context())) // a fresh attach scans again
	degraded := degradedRoot(t, d.dir, d.man, d.serverID)
	d.roots.root = degraded
	_, dc := d.sftpClient()
	_, err = dc.Create("/new")
	if err == nil {
		err = errors.New("create succeeded")
	}
	wantCode(t, "degraded", err, codeFailure)
	if !strings.Contains(err.Error(), "disk usage unknown") {
		t.Fatalf("degraded message: %v", err)
	}
	st, err := dc.Stat("/x")
	if err != nil || st.Size() != 4 {
		t.Fatalf("read on a degraded root: %v", err)
	}
}

// TestQuotaStatus: a client library sees status 15 for an upload over the
// quota, on the write or on the close; the free-space reserve of the node is
// no quota and stays a failure.
// Task: TASK-0574 AC-02
func TestQuotaStatus(t *testing.T) {
	h := newHarness(t, 256<<10)
	_, c := h.sftpClient()
	f, err := c.Create("/big")
	must(t, err)
	_, err = f.Write(make([]byte, 1<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	wantCode(t, "quota", err, codeQuota)
	if !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("message: %v", err)
	}
	if got := fsStatus(fs.ErrNoSpace); got.Error() != "disk reserve exceeded" || errors.Is(got, errQuota.code) {
		t.Fatalf("reserve: %v", got)
	}
}

func waitFor(t testing.TB, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond) //nolint:forbidigo // these harness tests run outside a bubble; polls the server's session teardown
	}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TASK-0022 review S6: a file larger than fs's default 8 GiB read cap (here
// a sparse 9 GiB file, beyond the quota too) is readable over SFTP.
func TestReadSparseFileOver8GiB(t *testing.T) {
	h := newHarness(t, 0)
	f, err := os.Create(filepath.Join(h.dir, "big.sparse"))
	must(t, err)
	must(t, f.Truncate(9<<30))
	_, err = f.WriteAt([]byte("tail"), 9<<30-4)
	must(t, err)
	must(t, f.Close())
	_, c := h.sftpClient()
	r, err := c.Open("/big.sparse")
	must(t, err)
	buf := make([]byte, 4)
	n, err := r.ReadAt(buf, 9<<30-4)
	if n != 4 || string(buf) != "tail" {
		t.Fatalf("read at 9 GiB: %d %q %v", n, buf[:n], err)
	}
	must(t, r.Close())
}

// TASK-0022 review S3: an SFTP session on a root without a recovery area is
// refused (fail closed) and releases the root, its slots and registration.
func TestRootWithoutRecoveryAreaRefused(t *testing.T) {
	h := newHarness(t, 0)
	bare, err := fs.New(t.Context(), t.TempDir(), fs.Config{QuotaBytes: 1 << 20, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}})
	must(t, err)
	defer func() { _ = bare.Close(t.Context()) }()
	keep := h.roots.root
	h.roots.root = bare
	defer func() { h.roots.root = keep }()
	if c, err := h.connect("192.0.2.90", clientConfig(h.username(), testPassword)); err == nil {
		if _, err := sftp.NewClient(c); err == nil {
			t.Fatal("SFTP session admitted on a root without a recovery area")
		}
		_ = c.Close()
	}
	waitFor(t, func() bool { return h.sessions() == 0 && h.roots.held() == 0 && h.authz.count() == 0 })
}
