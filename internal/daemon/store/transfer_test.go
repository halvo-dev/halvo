package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Transfer tombstones are bounded in number and age.
func TestTransferTombstonesBounded(t *testing.T) {
	s, err := Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	// Serial: transferTombstoneLimit is a package variable that other tests read.
	limit := transferTombstoneLimit
	transferTombstoneLimit = 200
	defer func() { transferTombstoneLimit = limit }()
	ctx := context.Background()
	now := time.Now()
	for i := range transferTombstoneLimit + 5 {
		if err = s.AddTransferTombstone(ctx, fmt.Sprintf("trf_%05d", i), "srv_x", now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM transfer_tombstones").Scan(&n); err != nil || n != transferTombstoneLimit {
		t.Fatal(n, err)
	}
	if ok, _ := s.TransferTombstoned(ctx, "trf_00000"); ok {
		t.Fatal("the oldest tombstone kept beyond the limit")
	}
	if ok, _ := s.TransferTombstoned(ctx, fmt.Sprintf("trf_%05d", transferTombstoneLimit+4)); !ok {
		t.Fatal("the newest tombstone missing")
	}
	if err = s.Prune(ctx, now.Add(TransferTombstoneTTL+2*time.Hour+time.Duration(transferTombstoneLimit+5)*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM transfer_tombstones").Scan(&n); err != nil || n != 0 {
		t.Fatal("not pruned", n, err)
	}
}
