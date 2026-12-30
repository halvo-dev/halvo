//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// The account of a directory is found by device and inode. ext4 gives the
// inode of a removed directory to the next new one. A root whose Close failed
// never leaves its account, and the garbage collector closes its files, so the
// account itself has to keep the inode: otherwise the directory of a new
// server meets it, and the foreign gate refuses every root there.
//
// Task: TASK-0761
func TestAccountIsNotFoundForAnotherDirectory(t *testing.T) {
	dir, ledger := filepath.Join(t.TempDir(), "data"), NewLedger()
	open := func() (*Root, error) {
		if err := os.Mkdir(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		return New(t.Context(), dir, Config{QuotaBytes: 1 << 20, Gate: NewRepairGate(), Ledger: ledger, Options: Options{Owner: testOwner(), MinFreeBytes: 1}})
	}
	lost, err := open()
	if err != nil {
		t.Fatal(err)
	}
	// Another handle is busy for longer than the Close may wait.
	lost.gate <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = lost.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("close: %v", err)
	}
	<-lost.gate
	if err = errors.Join(lost.dir.Close(), lost.root.Close()); err != nil { // as the garbage collector does
		t.Fatal(err)
	}
	for range 20 {
		if err = os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		next, err := open()
		if err != nil {
			t.Fatalf("the directory of a new server: %v", err)
		}
		if err = next.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var st unix.Stat_t
	pin := lost.usageState.dir
	if err = unix.Fstat(int(pin.Fd()), &st); err != nil || identity(st) != lost.key {
		t.Errorf("the account of %s does not keep its directory: %s, %v", lost.key, identity(st), err)
	}
	// The last handle ends the account, and nothing stays open.
	lost.detach()
	if _, err = pin.Stat(); !errors.Is(err, os.ErrClosed) || len(lost.accounting.roots) != 0 {
		t.Errorf("after the last handle: %v, %d accounts", err, len(lost.accounting.roots))
	}
}
