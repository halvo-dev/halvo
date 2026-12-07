package fs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// Audit follow-up of TASK-0032, F06: CopyTree reports the cumulative copied
// bytes after every file, and a Progress error ends the copy.
func TestCopyTreeProgress(t *testing.T) {
	ctx := context.Background()
	src, srcDir := fixture(t, Config{})
	dst, _ := copyFixture(t, Config{})
	for i, n := range []int{3, 5, 7} {
		must(t, os.WriteFile(filepath.Join(srcDir, string(rune('a'+i))), []byte(strings.Repeat("x", n)), 0o600))
	}
	var seen []int64
	stats, err := CopyTree(ctx, src, dst, CopyOptions{Progress: func(b int64) error { seen = append(seen, b); return nil }})
	must(t, err)
	// After every file (3, 10, 15) and within files; never decreasing.
	for i := 1; i < len(seen); i++ {
		if seen[i] < seen[i-1] {
			t.Fatal("progress decreased", seen)
		}
	}
	// One cumulative value per file at least (the visit order is the
	// filesystem's), ending at the total.
	if stats.Bytes != 15 || len(slices.Compact(slices.Clone(seen))) < 3 || seen[len(seen)-1] != 15 {
		t.Fatal("progress", seen, stats.Bytes)
	}
	dst2, _ := copyFixture(t, Config{})
	stop := errors.New("stop")
	calls := 0
	_, err = CopyTree(ctx, src, dst2, CopyOptions{Progress: func(int64) error { calls++; return stop }})
	if err == nil || calls != 1 {
		t.Fatal("a Progress error did not end the copy", err, calls)
	}
}

// Audit follow-up of TASK-0032, F09: HashFile hashes a multiply-linked
// regular file (which Open keeps refusing), honors its byte bound and its
// context, and refuses symlinks and FIFOs without opening them for I/O.
func TestHashFileLinkedBoundedCancelable(t *testing.T) {
	ctx := context.Background()
	r, dir := fixture(t, Config{})
	content := []byte(strings.Repeat("halvo", 1000))
	must(t, os.WriteFile(filepath.Join(dir, "file"), content, 0o600))
	must(t, os.Link(filepath.Join(dir, "file"), filepath.Join(dir, "link")))
	_, err := r.Open(ctx, "link", 0)
	wantError(t, err, ErrHardlinkRefused) // tenant access stays refused
	sum := sha256.Sum256(content)
	got, err := r.HashFile(ctx, "link", int64(len(content)))
	must(t, err)
	if got != hex.EncodeToString(sum[:]) {
		t.Fatal("hash", got)
	}
	_, err = r.HashFile(ctx, "link", int64(len(content))-1)
	wantError(t, err, ErrLimitExceeded)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = r.HashFile(canceled, "link", int64(len(content)))
	if !errors.Is(err, context.Canceled) {
		t.Fatal("a canceled hash read on", err)
	}
	must(t, os.Symlink("file", filepath.Join(dir, "sym")))
	_, err = r.HashFile(ctx, "sym", 1<<20)
	wantError(t, err, ErrSymlinkRefused)
	must(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0o600))
	_, err = r.HashFile(ctx, "fifo", 1<<20)
	wantError(t, err, ErrNotRegular)
	_, err = r.HashFile(ctx, "../escape", 1<<20)
	if err == nil {
		t.Fatal("a path outside the root was accepted")
	}
}

// cancelAfter reports Canceled from its n-th Err call on (a cancellation
// that arrives while HashFile reads).
type cancelAfter struct {
	context.Context
	calls, n int
}

func (c *cancelAfter) Err() error {
	c.calls++
	if c.calls >= c.n {
		return context.Canceled
	}
	return nil
}

// F09: a cancellation during the hash of a large linked file ends the read
// at the next chunk instead of reading to the end.
func TestHashFileStopsMidRead(t *testing.T) {
	r, dir := fixture(t, Config{})
	big := make([]byte, 8*hashChunk)
	must(t, os.WriteFile(filepath.Join(dir, "big"), big, 0o600))
	must(t, os.Link(filepath.Join(dir, "big"), filepath.Join(dir, "big-link")))
	ctx := &cancelAfter{Context: context.Background(), n: 3}
	_, err := r.HashFile(ctx, "big-link", int64(len(big)))
	if !errors.Is(err, context.Canceled) {
		t.Fatal("the hash did not stop mid-read", err)
	}
	if ctx.calls > 4 {
		t.Fatal("read past the cancellation", ctx.calls)
	}
}
