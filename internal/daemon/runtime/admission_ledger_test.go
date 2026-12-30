package runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
	"golang.org/x/sys/unix"
)

// diskBytes is the size of the filesystem of dir. The tests of other packages
// write and delete on it at the same time, so what is free changes from one
// call to the next, but it is never more than this.
func diskBytes(t *testing.T, dir string) uint64 {
	t.Helper()
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		t.Fatal(err)
	}
	return st.Blocks * uint64(st.Bsize) //nolint:gosec,unconvert,nolintlint // test arithmetic
}

// AC-22 (S1): after a low-disk restart the container headroom and the holds
// of open commands are restored without admission; the account is then
// negative and every new reservation on the filesystem fails, also a
// server root's write; releases bring admission back.
// AC: SPEC-0003 AC-22
func TestLedgerAdmissionRestoresCommitmentsBeforeNewReservations(t *testing.T) {
	dir := t.TempDir()
	ledger := fs.NewLedger()
	lock := &sync.Mutex{}
	a := NewLedgerAdmission(lock, ledger, dir, 1<<20, 1<<20)
	holds := NewLedgerAdmission(lock, ledger, dir, 1<<20, 0)
	// Two existing containers: each alone may still write more than can be free.
	logs := diskBytes(t, dir)
	a.Recount([]Container{{ServerID: "a", LogBytes: logs}, {ServerID: "b", LogBytes: logs}})
	holds.Restore("install:c1", 1<<20)
	if _, err := a.Acquire(context.Background(), "new"); Code(err) != "disk_reserve_exceeded" {
		t.Fatal("new container admitted on a negative account", err)
	}
	if err := holds.Hold(context.Background(), "pull:x", 1); Code(err) != "disk_reserve_exceeded" {
		t.Fatal("new hold admitted", err)
	}
	// The resumed command keeps its restored hold (no new admission).
	if err := holds.Hold(context.Background(), "install:c1", 1<<20); err != nil {
		t.Fatal("restored hold refused on resume", err)
	}
	// An existing container keeps its reservation.
	if fresh, err := a.Acquire(context.Background(), "a"); err != nil || fresh {
		t.Fatal(fresh, err)
	}
	// A root on the same filesystem is refused as well.
	root, err := fs.New(context.Background(), t.TempDir(), fs.Config{QuotaBytes: 1 << 30, Ledger: ledger, Options: fs.Options{Owner: owner(), MinFreeBytes: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close(context.Background()) }()
	if err = root.WriteFile(context.Background(), "f", strings.NewReader("x"), 1, 0); !errors.Is(err, fs.ErrNoSpace) {
		t.Fatal("root write admitted on a negative account")
	}
	// The other container alone keeps the account negative.
	a.Release("a")
	if err := holds.Hold(context.Background(), "pull:x", 1); Code(err) != "disk_reserve_exceeded" {
		t.Fatal("new hold admitted after the first release", err)
	}
	a.Release("b")
	holds.Unhold("install:c1")
	if err = root.WriteFile(context.Background(), "f", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatal("write refused after the releases", err)
	}
	if _, err = a.Acquire(context.Background(), "new"); err != nil {
		t.Fatal("container refused after the releases", err)
	}
}

func owner() fs.Owner {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}
