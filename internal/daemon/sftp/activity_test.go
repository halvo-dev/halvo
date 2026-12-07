//go:build linux || darwin

package sftp

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	gen "github.com/halvo/halvo/gen/activity"
)

type activityOp struct {
	name                   gen.Name
	server, user, ip, path string
}

// fakeActivity records every hook call (SPEC-0008 D10).
type fakeActivity struct {
	mu  sync.Mutex
	ops []activityOp
}

func (f *fakeActivity) SFTP(name gen.Name, serverID, userID, ip, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, activityOp{name, serverID, userID, ip, path})
}

func (f *fakeActivity) all() []activityOp {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ops)
}

// SPEC-0008 D10, review F10 (S-16): every completed write, create, rename
// and delete reports its event with the root-relative path (a rename its
// source), the session's user, server and client IP; a write only once it
// is published at close. A failed operation, a refused overwrite and a
// rename of a file being written report nothing.
func TestActivityHooks(t *testing.T) {
	a := &fakeActivity{}
	h := newHarness(t, 0, func(c *Config, _ *harness) { c.Activity = a })
	h.put("old.txt", "old")
	h.put("gone.txt", "gone")
	must(t, os.Mkdir(filepath.Join(h.dir, "empty"), 0o700))
	must(t, os.Mkdir(filepath.Join(h.dir, "world"), 0o700))
	_, c := h.sftpClient()

	f, err := c.Create("/world/level.dat")
	must(t, err)
	_, err = f.Write([]byte("level"))
	must(t, err)
	if len(a.all()) != 0 {
		t.Fatal("write reported before it was published")
	}
	must(t, f.Close())
	must(t, c.Mkdir("/plugins"))
	must(t, c.Rename("/old.txt", "/new.txt"))
	must(t, c.Remove("/gone.txt"))
	must(t, c.RemoveDirectory("/empty"))

	// Failures report nothing.
	if c.Remove("/missing.txt") == nil || c.Rename("/new.txt", "/world/level.dat") == nil || c.Mkdir("/plugins") == nil || c.RemoveDirectory("/world") == nil {
		t.Fatal("a failing operation succeeded")
	}
	busy, err := c.Create("/busy.txt")
	must(t, err)
	_, err = busy.Write([]byte("partial"))
	must(t, err)
	if c.Rename("/busy.txt", "/moved.txt") == nil {
		t.Fatal("rename of a file being written succeeded")
	}
	if got := len(a.all()); got != 5 {
		t.Fatalf("failed operations reported: %v", a.all())
	}
	must(t, busy.Close())

	want := []activityOp{
		{gen.ServerSftpWrite, h.serverID, h.userID, "192.0.2.10", "world/level.dat"},
		{gen.ServerSftpCreate, h.serverID, h.userID, "192.0.2.10", "plugins"},
		{gen.ServerSftpRename, h.serverID, h.userID, "192.0.2.10", "old.txt"},
		{gen.ServerSftpDelete, h.serverID, h.userID, "192.0.2.10", "gone.txt"},
		{gen.ServerSftpDelete, h.serverID, h.userID, "192.0.2.10", "empty"},
		{gen.ServerSftpWrite, h.serverID, h.userID, "192.0.2.10", "busy.txt"},
	}
	if got := a.all(); !slices.Equal(got, want) {
		t.Fatalf("hooks:\n got %v\nwant %v", got, want)
	}
}
