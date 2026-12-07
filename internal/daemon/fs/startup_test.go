//go:build linux || darwin

package fs

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestInitialScanFailureAllowsReadsAndCleanup(t *testing.T) {
	dir := t.TempDir()
	anchor, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { must(t, anchor.Close()) }()
	for _, name := range []string{"a", "b", "c"} {
		must(t, anchor.WriteFile(name, []byte("inside"), 0600))
	}
	r, err := New(context.Background(), dir, Config{QuotaBytes: 1 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}, Limits: Limits{WalkEntries: 2}})
	must(t, err)
	defer func() { must(t, r.Close(context.Background())) }()
	if got := read(t, r, "a"); got != "inside" {
		t.Fatal(got)
	}
	_, err = r.Stat(context.Background(), "a")
	must(t, err)
	cursor, err := r.OpenDir(context.Background(), ".")
	must(t, err)
	must(t, cursor.Close())
	wantError(t, r.Create(context.Background(), "new", strings.NewReader("x"), 1, 0600), ErrLimitExceeded)
	wantError(t, r.Mkdir(context.Background(), "new-dir", 0700), ErrLimitExceeded)
	must(t, r.Remove(context.Background(), "c"))
	// Deletion changes the tree, but only successful reconciliation unlocks
	// allocation. The failed initial scan cannot be treated as zero usage.
	wantError(t, r.Create(context.Background(), "new", strings.NewReader("x"), 1, 0600), ErrLimitExceeded)
	usage, err := r.DiskUsage(context.Background())
	must(t, err)
	if usage < 12 {
		t.Fatal(usage)
	}
	must(t, r.RemoveAll(context.Background(), "b"))
	must(t, r.Create(context.Background(), "new", strings.NewReader("x"), 1, 0600))
}

func TestReconciliationProgressesDuringParkedUpload(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 10})
	_, block, err := space(int(r.dir.Fd()))
	must(t, err)
	r.cfg.QuotaBytes = 16 * block
	source := held(t, "data")
	result := make(chan error, 1)
	go func() { result <- r.Create(context.Background(), "pending", source, 8*block, 0600) }()
	awaitSource(t, source)
	defer func() { source.release(); must(t, <-result) }()
	anchor, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { must(t, anchor.Close()) }()
	must(t, anchor.WriteFile("container-write", []byte(strings.Repeat("x", int(4*block))), 0600))
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	usage, err := r.DiskUsage(ctx)
	must(t, err)
	if usage != 14*block {
		t.Fatal("reconciliation ignored external writes or double-counted the private temp", usage)
	}
	wantError(t, r.Create(ctx, "overcommit", strings.NewReader("x"), 1, 0600), ErrQuotaExceeded)
}

func TestMetadataGateSerializesDuplicateHandleAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, dir := fixture(t, Config{})
		second, err := New(context.Background(), dir, r.cfg)
		must(t, err)
		defer func() { must(t, second.Close(context.Background())) }()
		_, release, err := r.enter(context.Background())
		must(t, err)
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, err = second.Stat(ctx, ".")
		wantError(t, err, context.DeadlineExceeded)
		cancel()
		ctx, cancel = context.WithTimeout(context.Background(), 500*time.Millisecond)
		wantError(t, r.Close(ctx), context.DeadlineExceeded)
		cancel()
		release()
		_, err = second.Stat(context.Background(), ".")
		must(t, err)
	})
}
