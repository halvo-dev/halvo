package runtime

import (
	"context"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// A larger log limit counts for the containers that exist, a smaller one only
// for new ones: an existing container keeps the limits it was created with.
//
// Task: TASK-0582 AC-01 (S-06)
func TestSetHeadroom(t *testing.T) {
	const mib = 1 << 20
	ledger, dir := fs.NewLedger(), t.TempDir()
	a := NewLedgerAdmission(&sync.Mutex{}, ledger, dir, 0, 10*mib)
	acquire := func(id string) {
		t.Helper()
		if _, err := a.Acquire(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, bytes int64) {
		t.Helper()
		got := int64(0)
		for _, r := range a.res {
			got += r.Bytes()
		}
		if got != bytes {
			t.Fatalf("%s: %d MiB reserved, want %d", what, got/mib, bytes/mib)
		}
	}
	acquire("a")
	if err := a.Hold(context.Background(), "pull", mib); err != nil {
		t.Fatal(err)
	}
	want("one container and a hold", 11*mib)
	a.SetHeadroom(30 * mib)
	want("a larger limit", 31*mib)
	a.SetHeadroom(5 * mib)
	want("a smaller limit", 31*mib)
	acquire("b")
	want("a new container", 36*mib)
	a.Release("a")
	acquire("a")
	want("created again", 11*mib)
}
