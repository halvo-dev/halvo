//go:build linux || darwin

package archive

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// lyingZip (the TASK-0022 review's shape) has one local header and n central
// directory headers that all point to it. The end record declares
// declared entries and a directory of dirSize bytes at the real offset
// (dirSize < 0 means the real size).
func lyingZip(n, declared int, dirSize int) []byte {
	var b bytes.Buffer
	le := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	le(uint32(0x04034b50))
	le([5]uint16{20, 0, 0, 0, 0})
	le([3]uint32{0, 0, 0})
	le([2]uint16{1, 0})
	b.WriteString("a")
	cdStart := b.Len()
	for i := 0; i < n; i++ {
		le(uint32(0x02014b50))
		le([6]uint16{20, 20, 0, 0, 0, 0})
		le([3]uint32{0, 0, 0})
		le([5]uint16{1, 0, 0, 0, 0})
		le([2]uint32{0, 0})
		b.WriteString("a")
	}
	if dirSize < 0 {
		dirSize = b.Len() - cdStart
	}
	le(uint32(0x06054b50))
	le([4]uint16{0, 0, uint16(declared), uint16(declared)}) //nolint:gosec // wraps on purpose
	le([2]uint32{uint32(dirSize), uint32(cdStart)})         //nolint:gosec // test sizes
	le(uint16(0))
	return b.Bytes()
}

// peakHeap runs f and reports the peak heap growth over the heap before.
func peakHeap(f func()) uint64 {
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var ms runtime.MemStats
		for {
			runtime.ReadMemStats(&ms)
			if ms.HeapAlloc > peak.Load() {
				peak.Store(ms.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	<-done
	if peak.Load() < before.HeapAlloc {
		return 0
	}
	return peak.Load() - before.HeapAlloc
}

// TASK-0022 review B2 (S-07): archive/zip parses every central header up to
// the next non-header signature, whatever the end record declares. A 94 MB
// archive with 2 000 001 headers behind a 47-byte declared directory made
// archive/zip allocate 458 MiB before any limit applied. The bounded
// pre-scan refuses it before archive/zip runs.
func TestZipCentralDirectoryIsScannedBeforeArchiveZip(t *testing.T) {
	e := newEnv(t, 1<<30)
	ctx := context.Background()
	const n = 2_000_001
	for _, c := range []struct {
		name string
		data []byte
		want error
	}{
		{"declared 47 bytes, 2 000 001 real headers", lyingZip(n, n, 47), ErrInvalid},
		{"real size, entry count declared modulo 65 536", lyingZip(n, n, -1), ErrLimit},
	} {
		t.Run(c.name, func(t *testing.T) {
			e.n++
			src := "bomb.zip"
			_ = e.root.Remove(ctx, src)
			must(t, e.root.Create(ctx, src, bytes.NewReader(c.data), int64(len(c.data)), 0))
			staging, err := e.root.CreateStaging(ctx, "extract-bomb")
			must(t, err)
			var xerr error
			grew := peakHeap(func() { _, xerr = Extract(ctx, e.root, src, "out", staging, DefaultLimits(), nil) })
			e.cleanup(t, staging)
			if !errors.Is(xerr, c.want) {
				t.Fatalf("err = %v, want %v", xerr, c.want)
			}
			if grew > 32<<20 {
				t.Fatalf("heap grew by %d MiB before the refusal", grew>>20)
			}
			t.Logf("refused with %v; heap growth %d KiB", xerr, grew>>10)
		})
	}
	// Smaller shapes of the same lie, each refused.
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"count lies within the limit", lyingZip(10, 9, -1)},
		{"size lies within the limit", lyingZip(10, 10, 46*10)},
		{"declared size beyond the end record", lyingZip(10, 10, 47*11)},
	} {
		_, _, err := e.extract(t, c.data, Limits{})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// The honest shape of the same archive is accepted by the scan (it then
	// fails as a collision of 10 entries with the same name "a").
	_, _, err := e.extract(t, lyingZip(10, 10, -1), Limits{})
	if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrLimit) {
		t.Fatalf("honest directory: %v", err)
	}
}
