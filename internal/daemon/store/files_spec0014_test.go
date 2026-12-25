package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0014 D13: three open pulls per server, checked in one transaction;
// pulls and compress/extract have separate slots.
func TestInsertPullOperationSlots(t *testing.T) {
	t.Parallel()
	s, err := Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	server := ids.New(ids.Server)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, full := 0, 0
	for range 10 {
		wg.Go(func() {
			op := &FileOperation{ID: ids.New(ids.FileOperation), ServerID: server, Kind: "pull", State: OpRunning, CreatedAt: time.Now()}
			err := s.InsertPullOperation(ctx, op, 3)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrOperationSlot):
				full++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if ok != 3 || full != 7 {
		t.Fatalf("ok %d full %d", ok, full)
	}
	// A compress still has its own slot next to three pulls.
	if err = s.InsertFileOperation(ctx, &FileOperation{ID: ids.New(ids.FileOperation), ServerID: server, Kind: "compress", State: OpQueued, CreatedAt: time.Now()}, 32); err != nil {
		t.Fatal(err)
	}
	if err = s.InsertFileOperation(ctx, &FileOperation{ID: ids.New(ids.FileOperation), ServerID: server, Kind: "extract", State: OpQueued, CreatedAt: time.Now()}, 32); !errors.Is(err, ErrOperationSlot) {
		t.Fatal("second compress/extract", err)
	}
}

// SPEC-0014 D24: the sweep lists only old records of final or unknown file
// operations, never those of open operations or other owners.
func TestStaleOperationTemps(t *testing.T) {
	t.Parallel()
	s, err := Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	root := ids.New(ids.Server)
	final := &FileOperation{ID: ids.New(ids.FileOperation), ServerID: root, Kind: "pull", State: OpFailed, CreatedAt: time.Now()}
	open := &FileOperation{ID: ids.New(ids.FileOperation), ServerID: root, Kind: "pull", State: OpRunning, CreatedAt: time.Now()}
	for _, op := range []*FileOperation{final, open} {
		if err = s.UpdateFileOperation(ctx, op); err != nil {
			t.Fatal(err)
		}
	}
	m := s.Manifest()
	old := time.Now().Add(-48 * time.Hour)
	for name, owner := range map[string]string{"final": final.ID, "open": open.ID, "gone": ids.New(ids.FileOperation), "restore": "fence-1", "young": final.ID} {
		if err = m.Reserve(WithTempOwner(ctx, owner), root, name, fs.TempKind("file")); err != nil {
			t.Fatal(err)
		}
		created := old
		if name == "young" {
			created = time.Now()
		}
		if err = m.Confirm(ctx, root, name, "id", "parent", created); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := m.StaleOperationTemps(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range recs {
		names = append(names, r.Name)
	}
	if len(names) != 2 || names[0] != "final" || names[1] != "gone" {
		t.Fatalf("stale %v", names)
	}
}
