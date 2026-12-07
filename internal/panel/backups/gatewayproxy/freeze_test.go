package gatewayproxy

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// T-K01: while the panel verifies and prunes a repository, node uploads to it
// are refused after their reservation is durable, nothing reaches the upstream
// and no byte stays charged. Reads, other repositories and expired or removed
// markers are unaffected; an unreadable marker fails closed.
func TestFreezeRefusesUploadsAfterReservation(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	var forwarded []string
	tr := transportFunc(func(r *http.Request) (*http.Response, error) {
		forwarded = append(forwarded, r.Method+" "+r.URL.Path)
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	p, id := newTestProxy(t, 1<<20, 1<<30, 1<<40, tr)
	p.cfg.Now = func() time.Time { return now }
	dir := filepath.Dir(p.cfg.BudgetsFile)

	if got := upload(p, id, 10); got != http.StatusOK {
		t.Fatalf("unfrozen upload %d", got)
	}
	before := p.Usage()[id]
	if err := WriteFreeze(dir, id, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	forwarded = nil
	if got := upload(p, id, 10); got != http.StatusLocked {
		t.Fatalf("frozen upload %d", got)
	}
	if len(forwarded) != 0 {
		t.Fatalf("frozen upload reached the upstream: %v", forwarded)
	}
	after := p.Usage()[id]
	if after.Used != before.Used || after.InFlight != 0 {
		t.Fatalf("refused upload stayed charged: %+v → %+v", before, after)
	}
	if n, err := InFlight(p.cfg.StateFile, id); err != nil || n != 0 {
		t.Fatalf("published reservation %d %v", n, err)
	}
	read := func() int {
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "/"+id+"/config", nil)
		r.SetBasicAuth(id, "fixture")
		w := &recorder{header: http.Header{}}
		p.ServeHTTP(w, r)
		return w.code
	}
	if got := read(); got != http.StatusOK {
		t.Fatalf("frozen read %d", got)
	}

	// Expired: a crashed panel cannot freeze beyond its deadline.
	p.cfg.Now = func() time.Time { return now.Add(time.Hour) }
	if got := upload(p, id, 10); got != http.StatusOK {
		t.Fatalf("expired freeze %d", got)
	}
	// Malformed or unreadable markers fail closed.
	p.cfg.Now = func() time.Time { return now }
	path, _ := FreezePath(dir, id)
	if err := writePanelFile(path, []byte("not a time")); err != nil {
		t.Fatal(err)
	}
	if got := upload(p, id, 10); got != http.StatusLocked {
		t.Fatalf("malformed marker %d", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := upload(p, id, 10); got != http.StatusLocked {
		t.Fatalf("unreadable marker %d", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// Thawed.
	if err := WriteFreeze(dir, id, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := RemoveFreeze(dir, id); err != nil || RemoveFreeze(dir, id) != nil {
		t.Fatal("thaw is not idempotent")
	}
	if got := upload(p, id, 10); got != http.StatusOK {
		t.Fatalf("thawed upload %d", got)
	}
	if _, ok := FreezePath(dir, "../"+id); ok {
		t.Fatal("marker path accepted a non-ID")
	}
	if WriteFreeze(dir, "rep_bad", now) == nil {
		t.Fatal("marker for a non-ID")
	}
}

type recorder struct {
	header http.Header
	code   int
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *recorder) WriteHeader(code int)        { r.code = code }

// InFlight reads exactly the reservations the proxy publishes.
func TestInFlightReadsPublishedReservations(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	if n, err := InFlight(state, "rep_x"); err != nil || n != 0 {
		t.Fatalf("missing state %d %v", n, err)
	}
	if err := writePanelFile(state, []byte(`{"revision":1,"used":5,"repositories":{"a":5},"uploaded":{"a":5},"total_uploaded":5,"reserved":{"a":3}}`)); err != nil {
		t.Fatal(err)
	}
	if n, err := InFlight(state, "a"); err != nil || n != 3 {
		t.Fatalf("reserved %d %v", n, err)
	}
	if err := writePanelFile(state, []byte(`{"reserved":{"a":-1}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := InFlight(state, "a"); err == nil {
		t.Fatal("negative reservation accepted")
	}
	if err := writePanelFile(state, []byte(`{"unknown":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := InFlight(state, "a"); err == nil {
		t.Fatal("malformed state accepted")
	}
}
