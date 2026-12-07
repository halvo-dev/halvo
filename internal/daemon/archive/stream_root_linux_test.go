//go:build linux && halvo_root

package archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// TestRootStreamTreeSpecialFilesOwnersAndMounts: SPEC-0011 AC-02 as root.
// Devices and sockets are skipped and counted without being opened, foreign
// owners and setuid/setgid bits do not survive, and a mount inside the tree
// is never crossed (no data of the mounted filesystem reaches the stream).
// AC: SPEC-0011 AC-02
func TestRootStreamTreeSpecialFilesOwnersAndMounts(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	ctx := context.Background()
	src := newEnv(t, 1<<30)
	sourceTree(t, src.dir)
	// /dev/zero's numbers: opening it for the stream would never end.
	must(t, unix.Mknod(filepath.Join(src.dir, "zero"), unix.S_IFCHR|0666, int(unix.Mkdev(1, 5)))) //nolint:gosec // small device numbers
	must(t, unix.Mknod(filepath.Join(src.dir, "loop"), unix.S_IFBLK|0600, int(unix.Mkdev(7, 0)))) //nolint:gosec // small device numbers
	sock, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(src.dir, "s"), Net: "unix"})
	if err != nil {
		// The temp path may be longer than sun_path: bind relative to it.
		wd, _ := os.Getwd()
		must(t, os.Chdir(src.dir))
		sock, err = net.ListenUnix("unix", &net.UnixAddr{Name: "s", Net: "unix"})
		must(t, os.Chdir(wd))
	}
	must(t, err)
	defer func() { _ = sock.Close() }()
	must(t, os.WriteFile(filepath.Join(src.dir, "suid"), []byte("#!/bin/sh\n"), 0755)) //nolint:gosec // fixture mode
	must(t, os.Chmod(filepath.Join(src.dir, "suid"), os.ModeSetuid|os.ModeSetgid|0755))
	must(t, os.Lchown(filepath.Join(src.dir, "suid"), 0, 0))
	must(t, os.Lchown(filepath.Join(src.dir, "start.sh"), 12345, 23456))
	must(t, os.Lchown(filepath.Join(src.dir, "world/latest"), 0, 0))

	// A bind mount inside the tree: the walk refuses to cross it.
	secret := t.TempDir()
	must(t, os.WriteFile(filepath.Join(secret, "host-secret"), []byte("must not leave the host"), 0600))
	mnt := filepath.Join(src.dir, "mnt")
	must(t, os.Mkdir(mnt, 0700))
	must(t, unix.Mount(secret, mnt, "", unix.MS_BIND, ""))
	var leaked bytes.Buffer
	_, err = StreamTree(ctx, src.root, &leaked, fs.RestoreLimits{}, nil)
	_, merr := src.root.MeasureTree(ctx, fs.RestoreLimits{})
	must(t, unix.Unmount(mnt, unix.MNT_DETACH))
	if err == nil || merr == nil {
		t.Fatal("walk crossed a mount inside the tree", err, merr)
	}
	if zr, zerr := gzip.NewReader(bytes.NewReader(leaked.Bytes())); zerr == nil {
		plain, _ := io.ReadAll(zr) // the stream is incomplete by design
		if bytes.Contains(plain, []byte("host-secret")) || bytes.Contains(plain, []byte("must not leave")) {
			t.Fatal("mounted data reached the stream")
		}
	}
	measured, err := src.root.MeasureTree(ctx, fs.RestoreLimits{})
	must(t, err)
	stream, res := streamOf(t, src.root, fs.RestoreLimits{MaxTotalBytes: measured.Bytes})
	if res.Skipped != 4 || res.Entries != measured.Entries || res.Usage != measured.Usage { // fifo, zero, loop, s
		t.Fatalf("stream %+v measure %+v", res, measured)
	}
	e, o, s, got, err := receive(t, stream, TransferLimits{ClaimedBytes: measured.Bytes})
	must(t, err)
	if int64(got.Entries) != res.Entries {
		t.Fatal(got, res)
	}
	publish(t, e, o, s)
	for _, name := range []string{"zero", "loop", "s", "fifo"} {
		if _, err := os.Lstat(filepath.Join(e.dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s transferred: %v", name, err)
		}
	}
	var st unix.Stat_t
	must(t, unix.Lstat(filepath.Join(e.dir, "suid"), &st))
	if st.Mode&07000 != 0 || st.Mode&0777 != 0755 {
		t.Fatalf("suid mode %o", st.Mode)
	}
	want := owner()
	must(t, filepath.Walk(e.dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil || p == e.dir {
			return err
		}
		var st unix.Stat_t
		must(t, unix.Lstat(p, &st))
		if int(st.Uid) != want.UID || int(st.Gid) != want.GID {
			t.Fatalf("%s owned by %d:%d, want the container owner", p, st.Uid, st.Gid)
		}
		return nil
	}))
	got2, err := os.ReadFile(filepath.Join(e.dir, "start.sh"))
	must(t, err)
	if string(got2) != "#!/bin/sh\n" {
		t.Fatal(string(got2))
	}
}
