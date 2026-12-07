//go:build linux && halvo_root

package transfer

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// SPEC-0011 AC-05 as root: a transfer of a tree with a character device, a
// block device, a setuid file and foreign owners arrives with the server
// owner on every entry, without the special files or the setuid bit, and
// with modes and modification times kept (D44); the source stays fenced.
// AC: SPEC-0011 AC-05
func TestRootTransferOwnersAndSpecialFiles(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	ctx := context.Background()
	f := newFixture(t)
	f.tree(t)
	dir := f.src.dataDir(f.serverID)
	must(t, unix.Mknod(filepath.Join(dir, "zero"), unix.S_IFCHR|0666, int(unix.Mkdev(1, 5)))) //nolint:gosec // small device numbers
	must(t, unix.Mknod(filepath.Join(dir, "loop"), unix.S_IFBLK|0600, int(unix.Mkdev(7, 0)))) //nolint:gosec // small device numbers
	must(t, os.WriteFile(filepath.Join(dir, "suid"), []byte("#!/bin/sh\n"), 0700))            //nolint:gosec // fixture: an executable
	must(t, os.Chmod(filepath.Join(dir, "suid"), 04755))                                      //nolint:gosec // fixture: a setuid file must not survive
	must(t, os.Chown(filepath.Join(dir, "server.properties"), 0, 0))
	must(t, os.Chown(filepath.Join(dir, "world"), 4242, 4242))
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	must(t, os.Chtimes(filepath.Join(dir, "server.properties"), old, old))
	wait, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	out, err := f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
	must(t, err)
	if out.GetSkippedSpecialFiles() != 3 { // fifo, zero, loop
		t.Fatalf("skipped %d special files", out.GetSkippedSpecialFiles())
	}
	must(t, (<-wait).err)
	_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
	must(t, err)
	live := f.dst.dataDir(f.serverID)
	o := owner()
	must(t, filepath.Walk(live, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p == live {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatal("no stat")
		}
		if int(st.Uid) != o.UID || int(st.Gid) != o.GID {
			t.Fatalf("%s owned by %d:%d", p, st.Uid, st.Gid)
		}
		if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeDevice|os.ModeCharDevice|os.ModeNamedPipe) != 0 {
			t.Fatalf("%s: mode %v", p, info.Mode())
		}
		return nil
	}))
	st, err := os.Stat(filepath.Join(live, "server.properties"))
	must(t, err)
	if !st.ModTime().Equal(old) || st.Mode().Perm() != 0600 {
		t.Fatal(st.ModTime(), st.Mode())
	}
	if !f.src.svc.Fenced(ctx, f.serverID) {
		t.Fatal("source fence released")
	}
}
