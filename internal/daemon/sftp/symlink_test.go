//go:build linux || darwin

package sftp

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/daemon/fs"
)

func (h *harness) wantLink(name, text string) {
	h.t.Helper()
	if got, err := os.Readlink(filepath.Join(h.dir, name)); err != nil || got != text {
		h.t.Fatalf("%s stores %q, %v; want %q", name, got, err, text)
	}
}

func (h *harness) wantAbsent(names ...string) {
	h.t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(h.dir, name)); !errors.Is(err, os.ErrNotExist) {
			h.t.Fatalf("%s exists: %v", name, err)
		}
	}
}

// linkHarness has world/level.dat, a/b, f.txt and links the container made.
func linkHarness(t *testing.T, quota int64, opts ...option) *harness {
	t.Helper()
	h := newHarness(t, quota, opts...)
	for _, d := range []string{"world", "a", "a/b"} {
		must(t, os.Mkdir(filepath.Join(h.dir, d), 0o700))
	}
	h.put("world/level.dat", "level")
	h.put("f.txt", "file")
	must(t, os.Symlink("/etc/passwd", filepath.Join(h.dir, "absolute")))
	must(t, os.Symlink("world", filepath.Join(h.dir, "dirlink")))
	must(t, unix.Mkfifo(filepath.Join(h.dir, "fifo"), 0o600))
	return h
}

// TestSymlinkAndReadlink: a client library makes links inside the server
// root, sees them as links and reads their text back.
// AC: SPEC-0003 AC-49
// AC: SPEC-0003 AC-50
// Task: TASK-0575 AC-01
func TestSymlinkAndReadlink(t *testing.T) {
	a := &fakeActivity{}
	h := linkHarness(t, 0, func(c *Config, _ *harness) { c.Activity = a })
	_, c := h.sftpClient()
	for _, tc := range []struct{ target, link, text string }{
		{"f.txt", "/same", "f.txt"},
		{"../f.txt", "/a/up", "../f.txt"},
		{"/world/level.dat", "/a/b/abs", "../../world/level.dat"},
		{"world", "relative-link-path", "world"},
	} {
		must(t, c.Symlink(tc.target, tc.link))
		h.wantLink(tc.link, tc.text)
		if text, err := c.ReadLink(tc.link); err != nil || text != tc.text {
			t.Fatalf("readlink %s = %q, %v", tc.link, text, err)
		}
	}
	if text, err := c.ReadLink("/absolute"); err != nil || text != "/etc/passwd" {
		t.Fatalf("a link of the container: %q, %v", text, err)
	}
	entries, err := c.ReadDir("/a")
	must(t, err)
	if !slices.ContainsFunc(entries, func(e os.FileInfo) bool { return e.Name() == "up" && e.Mode()&os.ModeSymlink != 0 }) {
		t.Fatalf("listing: %v", entries)
	}
	var paths []string
	for _, op := range a.all() {
		if op.name != gen.ServerSftpCreate {
			t.Fatalf("%+v", op)
		}
		paths = append(paths, op.path)
	}
	if !slices.Equal(paths, []string{"same", "a/up", "a/b/abs", "relative-link-path"}) {
		t.Fatalf("activity: %v", paths)
	}

	_, err = c.ReadLink("/f.txt")
	wantCode(t, "readlink of a file", err, codeFailure)
	_, err = c.ReadLink("/world")
	wantCode(t, "readlink of a directory", err, codeFailure)
	_, err = c.ReadLink("/missing")
	wantCode(t, "readlink of nothing", err, codeNoSuchFile)
	_, err = c.ReadLink("/dirlink/level.dat")
	wantCode(t, "readlink through a link", err, codeFailure)

	// The other operations see the link, never its target (D3).
	_, err = c.Open("/same")
	wantCode(t, "open", err, codeFailure)
	_, err = c.OpenFile("/same", os.O_WRONLY|os.O_TRUNC)
	wantCode(t, "open for writing", err, codeFailure)
	_, err = c.ReadDir("/relative-link-path")
	wantCode(t, "list", err, codeFailure)
	wantCode(t, "chmod", c.Chmod("/same", 0o777), codeFailure)
	wantCode(t, "truncate", c.Truncate("/same", 0), codeFailure)
	wantCode(t, "rename", c.Rename("/same", "/other"), codeFailure)
	must(t, c.Remove("/same"))
	h.wantAbsent("same", "other")
	if h.read("f.txt") != "file" {
		t.Fatal("the target changed")
	}
}

// TestAttackSymlinkRefused: a refused link leaves nothing behind, and the
// answer says nothing about the host.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-01, negative case 1
func TestAttackSymlinkRefused(t *testing.T) {
	a := &fakeActivity{}
	h := linkHarness(t, 0, func(c *Config, _ *harness) { c.Activity = a })
	_, c := h.sftpClient()
	before := tree(t, h.dir)
	messages := map[string]bool{}
	for what, target := range map[string]string{
		"above the root":      "../..",
		"absolute dot-dot":    "/../x",
		"a host file":         "/etc/passwd",
		"a host path":         h.dir + "/f.txt",
		"procfs":              "/proc/self/root",
		"missing":             "missing",
		"through a link":      "/dirlink/level.dat",
		"a link":              "/dirlink",
		"a FIFO":              "/fifo",
		"empty":               "",
		"NUL":                 "/f.txt\x00",
		"not UTF-8":           "/\xff",
		"4097 bytes":          strings.Repeat("/", 4092) + "f.txt",
		"the recovery area":   "/.halvo-tmp",
		"below that area":     "/.halvo-tmp/x",
		"a deep dot-dot path": strings.Repeat("../", 40) + "etc/passwd",
	} {
		err := c.Symlink(target, "/a/new")
		wantCode(t, what, err, codeFailure)
		messages[err.Error()] = true
	}
	if len(messages) != 1 || !strings.Contains(slices.Collect(maps.Keys(messages))[0], "link target must be") {
		t.Fatalf("the refusals tell targets apart: %v", messages)
	}
	wantCode(t, "existing name", c.Symlink("/world", "/f.txt"), codeFailure)
	wantCode(t, "existing link", c.Symlink("/world", "/dirlink"), codeFailure)
	wantCode(t, "through a link", c.Symlink("/f.txt", "/dirlink/new"), codeFailure)
	wantCode(t, "missing folder", c.Symlink("/f.txt", "/missing/new"), codeNoSuchFile)
	wantCode(t, "in the recovery area", c.Symlink("/f.txt", "/.halvo-tmp/new"), codeNoSuchFile)
	// The path of the link is cleaned like every path: it cannot leave "/".
	wantCode(t, "path above the root", c.Symlink("/f.txt", "/../../f.txt"), codeFailure)

	if after := tree(t, h.dir); after != before {
		t.Fatalf("before\n%s\nafter\n%s", before, after)
	}

	w, err := c.Create("/upload.txt")
	must(t, err)
	wantCode(t, "a name being written", c.Symlink("/f.txt", "/upload.txt"), codeFailure)
	h.wantAbsent("upload.txt")
	must(t, w.Close())
	must(t, c.Remove("/upload.txt"))

	for _, op := range a.all() {
		if op.path != "upload.txt" {
			t.Fatalf("a refusal is in the activity: %+v", op)
		}
	}
}

// TestSymlinkPermissions: symlink needs files.create, readlink files.read;
// each is refused with every other permission set.
// AC: SPEC-0003 AC-49
// AC: SPEC-0003 AC-50
// Task: TASK-0575 AC-01
func TestSymlinkPermissions(t *testing.T) {
	h := linkHarness(t, 0)
	all := Perms{Read: true, ReadContent: true, Create: true, Update: true, Delete: true}
	noCreate, noRead := all, all
	noCreate.Create, noRead.Read = false, false
	h.panel.perms = noCreate
	_, c := h.sftpClient()
	wantCode(t, "symlink without files.create", c.Symlink("/f.txt", "/l"), codePermission)
	h.wantAbsent("l")
	_, err := c.ReadLink("/dirlink")
	must(t, err)
	h.panel.perms = noRead
	_, c = h.sftpClient()
	_, err = c.ReadLink("/dirlink")
	wantCode(t, "readlink without files.read", err, codePermission)
	must(t, c.Symlink("/f.txt", "/l"))
}

// TestAttackSymlinkDenylist: the rules of the denylist reach the client as
// "permission denied", for the link, its target and the paths below them.
// AC: SPEC-0003 AC-49
// AC: SPEC-0003 AC-50
// Task: TASK-0575 AC-02
func TestAttackSymlinkDenylist(t *testing.T) {
	h := linkHarness(t, 0)
	for _, d := range []string{"mine", "sub"} {
		must(t, os.Mkdir(filepath.Join(h.dir, d), 0o700))
	}
	h.put("secret.yml", "secret")
	h.put("mine/file", "x")
	set := func(patterns ...string) {
		t.Helper()
		d, err := fs.CompileDenylist(patterns)
		must(t, err)
		h.deny.Set(d)
	}
	_, c := h.sftpClient()
	set("/secret.yml", "/cfg/secret.yml", "/sub/cfg/secret.yml")
	wantCode(t, "a denied target", c.Symlink("/secret.yml", "/l"), codePermission)
	wantCode(t, "the folder of a denied file", c.Symlink("/", "/a/l"), codePermission)
	wantCode(t, "a folder at a denied place", c.Symlink("/mine", "/cfg"), codePermission)
	wantCode(t, "a file at a denied place", c.Symlink("/mine/file", "/cfg"), codePermission)
	must(t, c.Symlink("/mine", "/x"))
	wantCode(t, "rename of a link", c.Rename("/x", "/cfg"), codeFailure) // links are never renamed
	must(t, c.Mkdir("/d"))
	must(t, c.Symlink("/mine", "/d/cfg"))
	must(t, c.RemoveDirectory("/sub"))
	wantCode(t, "a folder with a link to a denied place", c.Rename("/d", "/sub"), codePermission)
	h.wantAbsent("l", "a/l", "cfg", "sub")
	set("secret.yml", "dirlink")
	must(t, c.Symlink("/mine", "/cfg"))
	wantCode(t, "a denied name", c.Symlink("/mine", "/secret.yml"), codePermission)
	_, err := c.ReadLink("/dirlink")
	wantCode(t, "readlink of a denied link", err, codePermission)
}

// TestAttackRenameLinkThroughMount: a link that is allowed where it is made
// must not leave the root by the rename of its folder and come back to a
// denied file by the name under which the root is mounted.
// Task: TASK-0575 AC-02 (T-R02)
func TestAttackRenameLinkThroughMount(t *testing.T) {
	h := newHarness(t, 0)
	mount := filepath.Base(h.dir) // the last component stands for /home/container
	list, err := fs.CompileDenylist([]string{"/cfg/secret.yml"})
	must(t, err)
	h.deny.Set(list)
	must(t, os.Mkdir(filepath.Join(h.dir, "cfg"), 0o700))
	h.put("cfg/secret.yml", "secret")
	_, c := h.sftpClient()
	must(t, c.MkdirAll("/a/b"))
	must(t, c.MkdirAll("/"+mount+"/cfg"))
	must(t, c.Symlink("/"+mount+"/cfg", "/a/b/l"))
	wantCode(t, "rename", c.Rename("/a/b", "/b"), codePermission)
	// As the server's process would open it.
	for _, p := range []string{"a/b/l/secret.yml", "b/l/secret.yml"} {
		if _, err := os.Stat(filepath.Join(h.dir, p)); err == nil {
			t.Fatalf("%s is another name of the denied file", p)
		}
	}
}

// TestSymlinkQuota: a link is charged; a full server answers status 15.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-01
func TestSymlinkQuota(t *testing.T) {
	h := linkHarness(t, 256<<10)
	_, c := h.sftpClient()
	for i := range 200 {
		err := c.Symlink("/f.txt", fmt.Sprintf("/l%d", i))
		if err == nil {
			continue
		}
		wantCode(t, "link over the quota", err, codeQuota)
		h.wantAbsent(fmt.Sprintf("l%d", i))
		return
	}
	t.Fatal("links bypass the quota")
}

// TestSymlinkPacket pins the order of the fields in SSH_FXP_SYMLINK, in
// which OpenSSH and the SFTP draft differ: the target comes first.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-01
func TestSymlinkPacket(t *testing.T) {
	h := linkHarness(t, 0)
	_, status := runRaw(t, h, []rawRequest{
		{"symlink", 20, func(id uint32) []byte { return cat(be32(id), sstr("../f.txt"), sstr("/a/l")) }, true},
		{"the order of the draft", 20, func(id uint32) []byte { return cat(be32(id), sstr("/a/l2"), sstr("/f.txt")) }, true},
	})
	if status[1] != 0 || status[2] != codeFailure {
		t.Fatalf("status %v", status)
	}
	h.wantLink("a/l", "../f.txt")
	h.wantAbsent("a/l2")
	if h.read("f.txt") != "file" {
		t.Fatal("the target was replaced")
	}
}

// TestReadlinkAllowance: the answer with the longest text fits into the
// memory reserved for it before the request runs (S-08).
// AC: SPEC-0003 AC-50
// Task: TASK-0575 AC-01
func TestReadlinkAllowance(t *testing.T) {
	const statusOrName = 4 + 1 + 4 + 4 + 4 + 4 + 4 // length, type, id, count, two string lengths, flags
	if got := responseLimit(19, 5+4+1); got < statusOrName+2*4096 {
		t.Fatalf("%d bytes reserved for a readlink answer", got)
	}
	h := newHarness(t, 0)
	text := strings.Repeat("x/", 500) + "y" // the longest every platform stores is 1023
	must(t, os.Symlink(text, filepath.Join(h.dir, "l")))
	_, c := h.sftpClient()
	if got, err := c.ReadLink("/l"); err != nil || got != text {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
}

// TestReadlinkOverTheLimit: a stored text over the limit is a failure. The
// limit is lower here, because no file system of the tests stores 4097 bytes.
// AC: SPEC-0003 AC-50
// Task: TASK-0755 AC-01
func TestReadlinkOverTheLimit(t *testing.T) {
	h := newHarness(t, 0)
	must(t, h.roots.root.Close(t.Context()))
	root, err := fs.New(t.Context(), h.dir, fs.Config{QuotaBytes: 64 << 20, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}, Limits: fs.Limits{PathBytes: 16}, TempManifest: h.man, RootID: h.serverID, RecoveryDir: h.area, Denylist: h.deny})
	must(t, err)
	h.roots.root = root // closed with the harness
	must(t, os.Symlink(strings.Repeat("x", 16), filepath.Join(h.dir, "fits")))
	must(t, os.Symlink(strings.Repeat("x", 17), filepath.Join(h.dir, "long")))
	_, c := h.sftpClient()
	_, err = c.ReadLink("/fits")
	must(t, err)
	_, err = c.ReadLink("/long")
	wantCode(t, "a text over the limit", err, codeFailure)
}

const bridgeEnv = "HALVO_TEST_SFTP_BRIDGE"

// TestBridgeHelper is the program that the sftp command of the next test
// starts instead of ssh: it connects its input and output to the test.
func TestBridgeHelper(t *testing.T) {
	addr := os.Getenv(bridgeEnv)
	if addr == "" {
		return // not started by sftp
	}
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		os.Exit(1)
	}
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		_ = conn.(*net.TCPConn).CloseWrite()
	}()
	_, _ = io.Copy(os.Stdout, conn)
	os.Exit(0)
}

// TestOpenSSHSymlink: "ln -s" of the sftp command of OpenSSH makes the link
// the user means.
// AC: SPEC-0003 AC-49
// Task: TASK-0575 AC-01
func TestOpenSSHSymlink(t *testing.T) {
	program, err := exec.LookPath("sftp")
	if err != nil {
		t.Skip("needs the sftp command of OpenSSH; TestSymlinkPacket pins the packet")
	}
	h := linkHarness(t, 0)
	sc, err := h.connect("192.0.2.10", clientConfig(h.username(), testPassword))
	must(t, err)
	defer func() { _ = sc.Close() }()
	session, err := sc.NewSession()
	must(t, err)
	defer func() { _ = session.Close() }()
	stdin, err := session.StdinPipe()
	must(t, err)
	stdout, err := session.StdoutPipe()
	must(t, err)
	must(t, session.RequestSubsystem("sftp"))
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	must(t, err)
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() { _, _ = io.Copy(stdin, conn); _ = stdin.Close() }()
		_, _ = io.Copy(conn, stdout)
		_ = conn.Close()
	}()
	self, err := os.Executable()
	must(t, err)
	script := filepath.Join(t.TempDir(), "ssh")
	must(t, os.WriteFile(script, []byte("#!/bin/sh\nexec '"+self+"' -test.run='^TestBridgeHelper$'\n"), 0o700)) //nolint:gosec // a program
	cmd := exec.CommandContext(t.Context(), program, "-b", "-", "-S", script, "halvo.test")                     //nolint:gosec // found in PATH
	cmd.Env = append(os.Environ(), bridgeEnv+"="+ln.Addr().String())
	cmd.Stdin = strings.NewReader("ln -s ../f.txt /a/relative\ncd /a\nln -s /world/level.dat here\nls -l /a\n-ln -s /etc/passwd /a/outside\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	h.wantLink("a/relative", "../f.txt")
	h.wantLink("a/here", "../world/level.dat")
	h.wantAbsent("a/outside")
	if !strings.Contains(string(out), "lrwx") {
		t.Fatalf("not listed as a link:\n%s", out)
	}
}
