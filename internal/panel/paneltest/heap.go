package paneltest

import (
	"context"
	"io"
	"net/http"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// HeapOf sends r, reads the answer without keeping it and returns its status,
// its size and by how much the heap of the test, which the panel is a part of,
// grew at most meanwhile. Only what the collector found in use counts: on a
// busy machine it comes late, and what it has not freed yet says nothing about
// the panel. Not for parallel tests: their heap counts, too.
func (p *Panel) HeapOf(r Request) (status int, size, grown int64) {
	p.T.Helper()
	req, err := http.NewRequestWithContext(context.Background(), r.Method, p.URL+r.Path, nil)
	if err != nil {
		p.T.Fatal(err)
	}
	if r.Cookie != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-halvo_session", Value: r.Cookie, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	for k, v := range r.Headers {
		req.Header.Set(k, v)
	}
	// The collector looks again after every tenth that the heap grows, so that
	// it does not miss an answer that is in memory as a whole.
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	debug.FreeOSMemory()
	heap := func() int64 {
		live := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		metrics.Read(live)
		return int64(live[0].Value.Uint64()) //nolint:gosec // far below the limit of int64
	}
	before := heap()
	stop, peak := make(chan struct{}), make(chan int64)
	go func() {
		most := before
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				peak <- most
				return
			case <-tick.C:
				most = max(most, heap())
			}
		}
	}()
	// The largest answers have hundreds of MiB: a busy machine needs longer
	// for them than the limit of p.HTTP.
	client := *p.HTTP
	client.Timeout = 5 * time.Minute
	res, err := client.Do(req)
	if err == nil {
		status = res.StatusCode
		size, err = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
	}
	close(stop)
	grown = <-peak - before
	if err != nil {
		p.T.Fatal(err)
	}
	return status, size, grown
}
