package api

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
)

// sparse makes a file of size bytes that takes no disk space.
func (h *filesHarness) sparse(name string, size int64) {
	h.t.Helper()
	h.write(name, "")
	if err := os.Truncate(filepath.Join(h.data, name), size); err != nil {
		h.t.Fatal(err)
	}
}

func wantTooLarge(t *testing.T, res response, body []byte) {
	t.Helper()
	if res.StatusCode != http.StatusRequestEntityTooLarge || problemCode(t, body) != "file_too_large" {
		t.Errorf("a file above the limit answers %d with %d bytes", res.StatusCode, len(body))
	}
}

// readContent returns a file of exactly the limit and refuses one byte more. A
// change counts for the next read; without a value the limit is 4 MiB, and no
// value lifts it above 16 MiB.
//
// Task: TASK-0691 AC-01
func TestReadContentFollowsTheEditorLimit(t *testing.T) {
	h := newFilesHarness(t)
	var limit uint32
	for _, tc := range []struct {
		name  string
		set   uint32
		allow int64
	}{
		{"none", 0, ContentReadLimit},
		{"smaller", 10, 10},
		{"larger", 8 << 20, 8 << 20},
		{"largest", MaxContentReadLimit, MaxContentReadLimit},
		{"out of range", 1 << 30, MaxContentReadLimit},
	} {
		limit = tc.set
		h.files.EditorMaxBytes = func() uint32 { return limit }
		h.sparse("fits", tc.allow)
		h.sparse("over", tc.allow+1)
		if res, body := h.do(http.MethodGet, "/content?path=fits", readToken(h), nil); res.StatusCode != http.StatusOK || int64(len(body)) != tc.allow {
			t.Errorf("%s: a file of the limit answers %d with %d bytes", tc.name, res.StatusCode, len(body))
		}
		res, body := h.do(http.MethodGet, "/content?path=over", readToken(h), nil)
		wantTooLarge(t, res, body)
	}
	h.files.EditorMaxBytes = nil
	h.sparse("over", ContentReadLimit+1)
	res, body := h.do(http.MethodGet, "/content?path=over", readToken(h), nil)
	wantTooLarge(t, res, body)
}

// One server reads at most 8 files at once, and a read holds no more of its
// file in memory than a small buffer. The end of a read frees its place.
//
// Task: TASK-0691 AC-01 (S-07, S-08)
func TestContentReadsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		h.files.EditorMaxBytes = func() uint32 { return MaxContentReadLimit }
		h.sparse("large", MaxContentReadLimit)
		h.write("small", "x")
		p := h.pipe()
		defer drainBubble()
		heap := func() uint64 {
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			return m.HeapAlloc
		}
		before := heap()
		// Clients that send the request and never read the answer.
		var stalled []net.Conn
		for range ContentReadsPerServer {
			c := p.raw(nil)
			stalled = append(stalled, c)
			go func() {
				_, _ = fmt.Fprint(c, rawRequest(http.MethodGet, "/api/servers/"+h.serverID+"/fs/content?path=large", map[string]string{"Authorization": "Bearer " + readToken(h)}, ""))
			}()
		}
		synctest.Wait()
		if after := heap(); after > before+MaxContentReadLimit/2 {
			t.Errorf("%d open reads of 16 MiB hold %d KiB", ContentReadsPerServer, (after-before)>>10)
		}
		small := func() (status int, retryAfter string) {
			res, err := p.client().Do(mustRequest(t, http.MethodGet, "http://daemon/api/servers/"+h.serverID+"/fs/content?path=small", readToken(h), ""))
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			return res.StatusCode, res.Header.Get("Retry-After")
		}
		if status, retry := small(); status != http.StatusTooManyRequests || retry != "1" {
			t.Fatal("one read too many", status, retry)
		}
		_ = stalled[0].Close()
		synctest.Wait()
		if status, _ := small(); status != http.StatusOK {
			t.Fatal("after the end of a read", status)
		}
		for _, c := range stalled {
			_ = c.Close()
		}
		synctest.Wait()
		if h.files.readsAll != 0 || len(h.files.reads) != 0 || h.roots.held.Load() != 0 {
			t.Fatal("leak", h.files.readsAll, h.files.reads, h.roots.held.Load())
		}
	})
}
