//go:build linux && halvo_root

package fs

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// AC-48 (fs), halvo_root: on a 256 MiB filesystem the default inner reserve
// is 5 % (12.8 MiB rounded down to blocks); daemon writes up to it are
// accepted, a write beyond it is refused, and the reserve stays free.
// AC: SPEC-0002 AC-48
func TestInnerReserveOn256MiBVolume(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	dir := t.TempDir()
	if err := unix.Mount("tmpfs", dir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=256m,mode=0700"); err != nil {
		t.Fatalf("mount 256 MiB tmpfs: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(dir, unix.MNT_DETACH) })
	r, err := New(context.Background(), dir, Config{QuotaBytes: 256 << 20, Options: Options{Owner: Owner{UID: 1000, GID: 1000}}})
	must(t, err)
	defer func() { must(t, r.Close(context.Background())) }()
	free, block, err := space(int(r.dir.Fd()))
	must(t, err)
	reserve := r.cfg.Options.MinFreeBytes
	if want := int64(256<<20) / 20 / block * block; reserve != want {
		t.Fatalf("inner reserve %d, want %d", reserve, want)
	}
	// Fill up to the reserve minus the metadata allowance of one write.
	payload := (free - reserve - 4*block) / block * block
	must(t, r.WriteFile(context.Background(), "fill", io.LimitReader(zero{}, payload), payload, 0))
	wantError(t, r.WriteFile(context.Background(), "beyond", strings.NewReader(strings.Repeat("x", int(8*block))), 8*block, 0), ErrNoSpace)
	after, _, err := space(int(r.dir.Fd()))
	must(t, err)
	if after < reserve {
		t.Fatalf("free %d below the inner reserve %d", after, reserve)
	}
	var st unix.Stat_t
	must(t, unix.Stat(dir+"/fill", &st))
	if st.Uid != 1000 || st.Gid != 1000 || st.Mode&0777 != 0644 {
		t.Fatalf("owner %d:%d mode %o", st.Uid, st.Gid, st.Mode&0777)
	}
}

type zero struct{}

func (zero) Read(p []byte) (int, error) { clear(p); return len(p), nil }
