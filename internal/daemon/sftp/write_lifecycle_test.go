package sftp

import (
	"os"
	"strings"
	"sync"
	"testing"
)

// closeCountingSource wraps an existing source and records its lifecycle.
type closeCountingSource struct {
	existingSource
	mu     sync.Mutex
	read   int64
	closes int
}

func (c *closeCountingSource) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.existingSource.ReadAt(p, off)
	c.mu.Lock()
	c.read += int64(n)
	c.mu.Unlock()
	return n, err
}

func (c *closeCountingSource) Close() error {
	c.mu.Lock()
	c.closes++
	c.mu.Unlock()
	return c.existingSource.Close()
}

// DAEMON-06: the existing content an append or resume copies is closed even
// when the destination fails before reading it to its end.
func TestAppendSourceClosedOnDestinationFailure(t *testing.T) {
	cases := map[string]struct {
		quota    int64
		existing int
		midCopy  bool
	}{
		"reservation refused": {quota: 1, existing: 4 << 10},
		"mid-copy failure":    {quota: 256 << 10, existing: 1 << 20, midCopy: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tc.quota)
			h.put("big.bin", strings.Repeat("x", tc.existing))
			var sources []*closeCountingSource
			var mu sync.Mutex
			prev := openExisting
			openExisting = func(w *writeStream) (existingSource, error) {
				f, err := prev(w)
				if err != nil {
					return nil, err
				}
				c := &closeCountingSource{existingSource: f}
				mu.Lock()
				sources = append(sources, c)
				mu.Unlock()
				return c, nil
			}
			t.Cleanup(func() { openExisting = prev })
			_, c := h.sftpClient()
			f, err := c.OpenFile("/big.bin", os.O_WRONLY|os.O_APPEND)
			must(t, err)
			_, werr := f.Write([]byte("tail"))
			cerr := f.Close()
			if werr == nil && cerr == nil {
				t.Fatal("append succeeded beyond the quota")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(sources) != 1 {
				t.Fatalf("%d sources opened, want 1", len(sources))
			}
			s := sources[0]
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.closes != 1 {
				t.Fatalf("source closed %d times, want 1 (read %d of %d bytes)", s.closes, s.read, tc.existing)
			}
			if tc.midCopy != (s.read > 0 && s.read < int64(tc.existing)) {
				t.Fatalf("read %d of %d bytes; mid-copy case %v", s.read, tc.existing, tc.midCopy)
			}
			if h.read("big.bin") != strings.Repeat("x", tc.existing) {
				t.Fatal("failed append changed the file")
			}
		})
	}
}
