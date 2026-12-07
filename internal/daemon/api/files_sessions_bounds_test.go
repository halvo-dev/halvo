package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// countingReaderAt is a large virtual file that counts the bytes read.
type countingReaderAt struct {
	size int64
	read atomic.Int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= c.size {
		return 0, io.EOF
	}
	n := int64(len(p))
	if off+n > c.size {
		n = c.size - off
	}
	clear(p[:n])
	c.read.Add(n)
	if off+n == c.size {
		return int(n), io.EOF
	}
	return int(n), nil
}

// Review M1: a Range is read at its offset; the prefix is never read.
func TestWriteRangedReadsOnlyTheRange(t *testing.T) {
	src := &countingReaderAt{size: 50 << 30}
	for _, c := range []struct {
		rng  string
		want int64
	}{{"bytes=-1", 1}, {"bytes=45097156608-45097156707", 100}} {
		src.read.Store(0)
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
		req.Header.Set("Range", c.rng)
		rec := httptest.NewRecorder()
		writeRanged(context.Background(), rec, req, src, src.size, `"t"`, nil, nil, func() {})
		if rec.Code != http.StatusPartialContent || int64(rec.Body.Len()) != c.want || src.read.Load() != c.want {
			t.Fatalf("%s: status %d body %d read %d", c.rng, rec.Code, rec.Body.Len(), src.read.Load())
		}
	}
}

// Review M1: the bytes one session serves are bounded; past the budget the
// session is invalid (the uniform 404) and gone.
func TestDownloadSessionReadBudget(t *testing.T) {
	h := newFilesHarness(t)
	h.write("a.bin", "0123456789")
	h.files.SessionReadAllowance = 2 // budget 4 × 10 + 2 bytes
	location, cookie := h.exchange(t, "a.bin")
	for i := range 4 {
		if res, body := h.session(t, http.MethodGet, location, cookie); res.StatusCode != http.StatusOK || len(body) != 10 {
			t.Fatalf("GET %d: %d %q", i, res.StatusCode, body)
		}
	}
	res, body := h.session(t, http.MethodGet, location, cookie, header("Range", "bytes=0-1"))
	if res.StatusCode != http.StatusPartialContent {
		t.Fatal("range within the budget", res.StatusCode, string(body))
	}
	res, body = h.session(t, http.MethodGet, location, cookie)
	invalidSession(t, "over the budget", res, body)
	if h.files.DownloadSessions() != 0 {
		t.Fatal("exhausted session kept")
	}
}

// Review M2 (S-09): live sessions are bounded per user and per server
// besides the node; another user and another server still get sessions.
func TestDownloadSessionLimitsPerUserAndServer(t *testing.T) {
	h := newFilesHarness(t)
	h.write("a.txt", "x")
	for range DownloadSessionsPerUser {
		h.exchange(t, "a.txt")
	}
	if res, b := h.do(http.MethodPost, "/download-sessions", "", sessionForm(readToken(h), "a.txt"), header("Content-Type", formContent)); res.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(b), "rate_limited") {
		t.Fatal("user over its limit", res.StatusCode, string(b))
	}
	other := h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: ids.New(ids.User), ServerID: h.serverID, Scope: tokens.ScopeFilesRead,
		Perms: []string{tokens.PermFilesReadContent}, AuthVersion: 1, GrantGeneration: 1, Lifetime: DownloadTokenLifetime})
	res, b := h.do(http.MethodPost, "/download-sessions", "", strings.NewReader(url.Values{"token": {other}, "path": {"a.txt"}}.Encode()), header("Content-Type", formContent))
	if res.StatusCode != http.StatusSeeOther {
		t.Fatal("another user", res.StatusCode, string(b))
	}
	// The per-server bound, with another server next to the full one.
	var table sessionTable
	full, free := ids.New(ids.Server), ids.New(ids.Server)
	for range DownloadSessionsPerServer {
		if !table.add(&downloadSession{id: ids.New(ids.DownloadSession), serverID: full, userID: ids.New(ids.User)}) {
			t.Fatal("refused below the server limit")
		}
	}
	if table.add(&downloadSession{id: ids.New(ids.DownloadSession), serverID: full, userID: ids.New(ids.User)}) {
		t.Fatal("server over its limit")
	}
	if !table.add(&downloadSession{id: ids.New(ids.DownloadSession), serverID: free, userID: ids.New(ids.User)}) {
		t.Fatal("another server refused")
	}
}
