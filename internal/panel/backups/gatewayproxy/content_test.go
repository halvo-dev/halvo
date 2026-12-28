package gatewayproxy

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TASK-0472 (T-K01): restic names data, index, snapshots, keys and locks files
// by the SHA-256 of their bytes. Through the production upstream transport, a
// body that does not hash to its ID loses its final bytes, so the upstream only
// ever sees an incomplete request (io.ErrUnexpectedEOF) and cannot store it.
func TestContentAddressedUploadsMatchTheirID(t *testing.T) {
	type received struct {
		n   int
		err error
	}
	got := make(chan received, 1)
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		data, err := io.ReadAll(r.Body)
		got <- received{len(data), err}
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)
	tr, err := localTransport(Config{Network: "tcp", Upstream: upstream.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	p, id := newTestProxy(t, 64<<20, 64<<20, 128<<20, tr)
	post := func(path string, body []byte) int {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+id+path, bytes.NewReader(body))
		r.SetBasicAuth(id, "fixture")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w.Code
	}
	// Large enough to be forwarded in many reads; the forgery differs only
	// in its last byte, so it matches until the final read.
	valid := bytes.Repeat([]byte("restic object "), 1<<16)
	forged := bytes.Clone(valid)
	forged[len(forged)-1] ^= 1
	var charged int64
	for _, kind := range []string{"data", "index", "snapshots", "keys", "locks"} {
		path := "/" + kind + "/" + objectID(valid)
		if status := post(path, forged); status != http.StatusBadRequest {
			t.Fatalf("forged %s upload = %d", kind, status)
		}
		if r := <-got; r.n >= len(forged) || !errors.Is(r.err, io.ErrUnexpectedEOF) {
			t.Fatalf("upstream received %d of %d forged %s bytes: %v", r.n, len(forged), kind, r.err)
		}
		if status := post(path, nil); status != http.StatusBadRequest {
			t.Fatalf("empty %s upload = %d", kind, status)
		}
		if status := post(path, valid); status != http.StatusOK {
			t.Fatalf("valid %s upload = %d", kind, status)
		}
		if r := <-got; r.n != len(valid) || r.err != nil {
			t.Fatalf("upstream received %d of %d valid %s bytes: %v", r.n, len(valid), kind, r.err)
		}
		charged += int64(len(forged) + len(valid))
	}
	// The empty object is named by the SHA-256 of no bytes.
	if status := post("/data/"+objectID(nil), nil); status != http.StatusOK {
		t.Fatalf("empty object upload = %d", status)
	}
	if r := <-got; r.n != 0 || r.err != nil {
		t.Fatalf("empty object: %d bytes, %v", r.n, r.err)
	}
	// config and the repository itself are not named by their content.
	plain := []byte("not content-addressed")
	for _, path := range []string{"/config", "/"} {
		if status := post(path, plain); status != http.StatusOK {
			t.Fatalf("%s upload = %d", path, status)
		}
		if r := <-got; r.n != len(plain) || r.err != nil {
			t.Fatalf("%s: upstream received %d bytes: %v", path, r.n, r.err)
		}
		charged += int64(len(plain))
	}
	// Empty forgeries never reach the upstream: 5 forged, 5 valid, 1 empty
	// object, config and the repository root.
	if n := calls.Load(); n != 13 {
		t.Fatalf("upstream saw %d requests", n)
	}
	// SPEC-0006 D87: every received byte stays charged until the next
	// measurement, including the withheld end of a forged body.
	if u := p.Usage()[id]; u.InFlight != 0 || u.Used != charged {
		t.Fatalf("usage %+v, want %d used", u, charged)
	}
}

// restic crashes on a snapshot, index or lock file shorter than its nonce and
// its MAC. The gateway refuses what restic cannot have written before the
// upstream sees it, and charges nothing for it.
//
// Task: TASK-0679 AC-02
func TestUploadsShorterThanResticWritesThem(t *testing.T) {
	forwarded := 0
	p, id := newTestProxy(t, 64<<20, 64<<20, 128<<20, transportFunc(func(r *http.Request) (*http.Response, error) {
		forwarded++
		_, err := io.Copy(io.Discard, r.Body)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, err
	}))
	charged := 0
	for _, tc := range []struct {
		kind  string
		size  int
		taken bool
	}{
		{"snapshots", 0, false},
		{"snapshots", 15, false},
		{"snapshots", 16, false},
		{"snapshots", 63, false},
		{"snapshots", 64, true},
		{"index", 0, false},
		{"index", 15, false},
		{"index", 32, false},
		{"index", 33, true},
		{"locks", 15, false},
		{"locks", 32, false},
		{"locks", 33, true},
		{"data", 15, true},
		{"keys", 15, true},
	} {
		body := bytes.Repeat([]byte("x"), tc.size)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+id+"/"+tc.kind+"/"+objectID(body), bytes.NewReader(body))
		r.SetBasicAuth(id, "fixture")
		w := httptest.NewRecorder()
		before := forwarded
		p.ServeHTTP(w, r)
		want := http.StatusBadRequest
		if tc.taken {
			want = http.StatusOK
			charged += tc.size
		}
		if w.Code != want || (forwarded > before) != tc.taken {
			t.Errorf("%s of %d bytes: %d, forwarded %v", tc.kind, tc.size, w.Code, forwarded > before)
		}
	}
	if u := p.Usage()[id]; u.InFlight != 0 || u.Used != int64(charged) {
		t.Errorf("usage %+v, want %d used", u, charged)
	}
}
