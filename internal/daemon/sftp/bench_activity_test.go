//go:build linux || darwin

package sftp

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/store"
)

// BenchmarkSFTPMetadataOps measures a busy SFTP session of mkdir + rmdir
// pairs (both recorded as SPEC-0008 activity) with 1 and 8 client
// goroutines, without activity and with the recorder journaling into a real
// store (review R3: the cost of journaling SFTP operations). Run it with
// TMPDIR on the disk under test; a tmpfs hides the fsync cost.
func BenchmarkSFTPMetadataOps(b *testing.B) {
	for _, workers := range []int{1, 8} {
		for _, record := range []bool{false, true} {
			b.Run(fmt.Sprintf("workers=%d/recorded=%v", workers, record), func(b *testing.B) {
				benchmarkSFTPMetadataOps(b, workers, record)
			})
		}
	}
}

func benchmarkSFTPMetadataOps(b *testing.B, workers int, record bool) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var opts []option
	var rec *activity.Recorder
	if record {
		db, err := store.Open(ctx, b.TempDir(), 1)
		if err != nil {
			b.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		rec = &activity.Recorder{Sink: db}
		done := make(chan struct{})
		go func() { defer close(done); rec.Run(ctx) }()
		defer func() { cancel(); <-done; rec.Close(context.Background()) }()
		opts = append(opts, func(c *Config, _ *harness) { c.Activity = rec })
	}
	h := newHarness(b, 0, opts...)
	_, c := h.sftpClient()
	b.ResetTimer()
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for n := w; n < b.N; n += workers {
				p := fmt.Sprintf("/d%d", n)
				if err := c.Mkdir(p); err != nil {
					b.Error(err)
					return
				}
				if err := c.RemoveDirectory(p); err != nil {
					b.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	b.ReportMetric(float64(2*b.N)/b.Elapsed().Seconds(), "ops/s")
}
