package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// AC-20 (S5): a root whose usage is not reconciled answers reads, listings
// and deletes, and refuses allocations with disk_usage_unknown (503,
// Retry-After 30).
// AC: SPEC-0003 AC-20
func TestDegradedRootRefusesAllocationsOnly(t *testing.T) {
	if unix.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory, so the initial scan cannot be made to fail; covered by the fs degraded tests")
	}
	var locked string
	h := newFilesHarness(t, beforeOpen(func(data string) {
		if err := os.WriteFile(filepath.Join(data, "keep.txt"), []byte("k"), 0o600); err != nil {
			t.Fatal(err)
		}
		locked = filepath.Join(data, "locked")
		if err := os.Mkdir(locked, 0); err != nil {
			t.Fatal(err)
		}
	}))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // a directory needs its search bit for t.TempDir cleanup
	if known, _, _ := h.root.UsageState(); known {
		t.Fatal("root reconciled despite the failed scan")
	}
	res, body := h.do(http.MethodPut, "/content?path=new.txt&mode=create", writeToken(h), strings.NewReader("x"), header("Content-Type", "application/octet-stream"))
	if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "disk_usage_unknown") || res.Header.Get("Retry-After") != "30" {
		t.Fatal("allocation on a degraded root", res.StatusCode, string(body), res.Header)
	}
	res, body = h.do(http.MethodPost, "/directories", writeToken(h), strings.NewReader(`{"path":"d"}`))
	if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "disk_usage_unknown") {
		t.Fatal("mkdir on a degraded root", res.StatusCode, string(body))
	}
	if res, _ = h.do(http.MethodGet, "/entries?path=.", readToken(h), nil); res.StatusCode != http.StatusOK {
		t.Fatal("listing", res.StatusCode)
	}
	if res, body = h.do(http.MethodGet, "/content?path=keep.txt", readToken(h), nil); res.StatusCode != http.StatusOK || string(body) != "k" {
		t.Fatal("read", res.StatusCode)
	}
	if res, body = h.do(http.MethodPost, "/deletions", writeToken(h), strings.NewReader(`{"paths":["keep.txt"]}`)); res.StatusCode != http.StatusOK || strings.Contains(string(body), `"error":"`) {
		t.Fatal("delete", res.StatusCode, string(body))
	}
}
