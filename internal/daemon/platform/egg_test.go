package platform

import (
	"context"
	"net/netip"
	"os"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

// Review S1: the last known-good panel addresses survive a restart.
func TestPanelAddrsPersist(t *testing.T) {
	dir := t.TempDir()
	if got := readPanelAddrs(dir); got != nil {
		t.Fatal(got)
	}
	want := []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("fd12::5")}
	writePanelAddrs(dir, want)
	got := readPanelAddrs(dir)
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatal(got)
	}
}

// Review S2: two directories on the same secondary filesystem share one
// budget; their reservations are summed.
func TestSameSecondaryFilesystemSharesReservations(t *testing.T) {
	dir := t.TempDir()
	sub := dir + "/state"
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	base := runtime.NewAdmission(func(context.Context) (uint64, error) { return 1000, nil }, 100, 0)
	// /dev and the temporary directory are distinct real filesystems.
	disks := newDiskAdmissions(base, "/dev", 100)
	a, b := disks.For(dir), disks.For(sub)
	if a != b {
		t.Fatal("one filesystem got two budgets")
	}
	a.Free = func(context.Context) (uint64, error) { return 1000, nil }
	if err := a.Hold(context.Background(), "volume", 600); err != nil {
		t.Fatal(err)
	}
	if err := b.Hold(context.Background(), "staging", 600); err == nil {
		t.Fatal("admitted 1200 pending bytes against 900 available on the same filesystem")
	}
	if disks.For("/dev") != base {
		t.Fatal("the Docker filesystem does not reuse the base admission")
	}
}
