//go:build linux || darwin

package fs

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type stepReader struct {
	requested chan struct{}
	chunks    chan []byte
}

func (r *stepReader) Read(p []byte) (int, error) { return r.ReadContext(context.Background(), p) }
func (r *stepReader) ReadContext(ctx context.Context, p []byte) (int, error) {
	select {
	case r.requested <- struct{}{}:
	case <-ctx.Done():
		return 0, context.Cause(ctx)
	}
	select {
	case b := <-r.chunks:
		return copy(p, b), nil
	case <-ctx.Done():
		return 0, context.Cause(ctx)
	}
}

func TestSlowUploadDoesNotReserveDeclaredFilesystemSpace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, _ := fixture(t, Config{QuotaBytes: 256 << 20, Options: Options{MinFreeBytes: 8 << 20, Owner: testOwner()}, IdleTimeout: 2 * time.Second})
		b, _ := fixture(t, Config{QuotaBytes: 128 << 20, Options: Options{MinFreeBytes: 8 << 20, Owner: testOwner()}})
		if a.accounting != b.accounting {
			t.Fatal("fixtures must share a filesystem")
		}
		_, block, err := space(int(a.dir.Fd()))
		must(t, err)
		fs := a.accounting
		fs.Lock()
		original := fs.space
		fs.space = func(int) (int64, int64, error) { return 200 << 20, block, nil }
		fs.Unlock()
		defer func() { fs.Lock(); fs.space = original; fs.Unlock() }()
		ctx, cancel := context.WithCancel(context.Background())
		source := &stepReader{requested: make(chan struct{}), chunks: make(chan []byte)}
		result := make(chan error, 1)
		go func() { result <- a.Create(ctx, "slow", source, 180<<20, 0600) }()
		defer func() { cancel(); wantError(t, <-result, context.Canceled) }()
		<-source.requested
		for i := 0; i < 3; i++ {
			<-time.After(time.Second)
			source.chunks <- []byte("x")
			<-source.requested // the previous byte was written; the source is parked
			must(t, b.WriteFile(context.Background(), "other", io.LimitReader(zeroReader{}, 40<<20), 40<<20, 0600))
			fs.Lock()
			reserved := fs.reserved
			fs.Unlock()
			if reserved > 8<<20+2*block {
				t.Fatal("slow upload pinned more than one default chunk", reserved)
			}
		}
	})
}

type firstByteThenHeld struct {
	first  bool
	parked *heldReader
}

func (r *firstByteThenHeld) Read(p []byte) (int, error) {
	return r.ReadContext(context.Background(), p)
}
func (r *firstByteThenHeld) ReadContext(ctx context.Context, p []byte) (int, error) {
	if !r.first {
		r.first = true
		p[0] = 'a'
		return 1, nil
	}
	return r.parked.ReadContext(ctx, p)
}

func TestConfiguredFilesystemChunkAndGrowthFailure(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 1 << 20})
	_, block, err := space(int(r.dir.Fd()))
	must(t, err)
	r.cfg.ReservationChunkBytes = 4 * block
	must(t, r.WriteFile(context.Background(), "original", strings.NewReader("keep"), 4, 0600))
	fs := r.accounting
	fs.Lock()
	original := fs.space
	calls := 0
	fs.space = func(int) (int64, int64, error) {
		calls++
		if calls > 2 {
			return block, block, nil
		}
		return 100 * block, block, nil
	}
	fs.Unlock()
	defer func() { fs.Lock(); fs.space = original; fs.Unlock() }()
	wantError(t, r.WriteFile(context.Background(), "original", io.LimitReader(zeroReader{}, 8*block), 8*block, 0600), ErrNoSpace)
	if got := read(t, r, "original"); got != "keep" {
		t.Fatal("growth failure replaced destination", got)
	}
	entries, err := r.ReadDir(context.Background(), ".", 0, 10)
	must(t, err)
	if len(entries) != 1 || entries[0].Name != "original" {
		t.Fatal("partial temporary entry", dir, entries)
	}
}
