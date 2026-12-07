//go:build linux || darwin

package sftp

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pkg/sftp"
)

// BenchmarkSmallFileOpens measures OPEN-heavy traffic (the cost of the B1
// OPEN serialization): 8 client goroutines each open, read and close 1 KiB
// files over one session.
func BenchmarkSmallFileOpens(b *testing.B) {
	h := newHarness(b, 0)
	for i := 0; i < 64; i++ {
		h.put(fmt.Sprintf("f%02d", i), strings.Repeat("x", 1024))
	}
	_, c := h.sftpClient()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := g; i < 64; i += 8 {
					f, err := c.Open(fmt.Sprintf("/f%02d", i))
					if err != nil {
						b.Error(err)
						return
					}
					_, _ = io.Copy(io.Discard, f)
					_ = f.Close()
				}
			}(g)
		}
		wg.Wait()
	}
	b.ReportMetric(float64(64*b.N)/b.Elapsed().Seconds(), "files/s")
}

// BenchmarkLargeRead measures bulk reads on one open handle (unaffected by
// the OPEN serialization).
func BenchmarkLargeRead(b *testing.B) {
	h := newHarness(b, 0)
	f, err := os.Create(filepath.Join(h.dir, "big"))
	if err != nil {
		b.Fatal(err)
	}
	if err := f.Truncate(32 << 20); err != nil {
		b.Fatal(err)
	}
	_ = f.Close()
	_, c := h.sftpClient(sftp.MaxConcurrentRequestsPerFile(64))
	b.SetBytes(32 << 20)
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		r, err := c.Open("/big")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := r.WriteTo(io.Discard); err != nil {
			b.Fatal(err)
		}
		_ = r.Close()
	}
}
