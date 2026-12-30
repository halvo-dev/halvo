package servers_test

import (
	"bytes"
	"fmt"
	"net/http"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
)

const eggsPath, importsPath = "/api/application/eggs", "/api/application/egg-imports"

// One user holds 8 MiB of JSON at most, however many bodies stop before their
// last byte, and others still send large ones. Not in parallel: the heap is the
// one of all tests that run.
//
// Task: TASK-0753 AC-02 (S-07, S-09)
func TestAttackSlowJSON(t *testing.T) {
	w := newIW(t)
	other := w.p.Login(w.p.CreateUser("other", true))
	const n, size = 100, 1 << 20
	const held = jsonbody.PerUser / size
	part := append([]byte(`{"a":"`), bytes.Repeat([]byte("a"), size-9)...)
	type answer struct {
		status int
		retry  string
	}
	send := func(t *testing.T, size int, part []byte, out chan<- answer) {
		conn := w.dial(t)
		go func() { // the panel may answer and hang up before it has read all of it
			_, _ = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: panel\r\nCookie: __Host-halvo_session=%s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", eggsPath, w.admin, size)
			_, _ = conn.Write(part)
		}()
		go func() {
			status, retry := answered(conn)
			_ = conn.Close()
			out <- answer{status, retry}
		}()
	}
	answers := make(chan answer, n)
	// What the first requests leave, as the connections to the database, is
	// there before it is measured.
	for range n {
		send(t, 2, []byte("{}"), answers)
	}
	for range n {
		if got := <-answers; got.status != http.StatusUnprocessableEntity {
			t.Fatalf("an egg without a definition: %+v", got)
		}
	}
	live := func() int64 {
		runtime.GC() // twice, so that the buffers in pools are gone
		runtime.GC()
		s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}} // as paneltest.HeapOf
		metrics.Read(s)
		return int64(s[0].Value.Uint64()) //nolint:gosec // far below the limit of int64
	}
	before, most := live(), int64(0)
	for range n {
		send(t, size, part, answers)
	}
	again := time.NewTicker(100 * time.Millisecond)
	defer again.Stop()
	for i := 0; i < n-held; {
		select {
		case got := <-answers:
			if i++; got.status != http.StatusTooManyRequests || got.retry == "" {
				t.Fatalf("answer %d: %+v", i, got)
			}
		case <-again.C:
			most = max(most, live()-before)
		}
	}
	most = max(most, live()-before)
	t.Logf("%d bodies: at most %d KiB", n, most>>10)
	if most > 16<<20 {
		t.Errorf("%d bodies of one user hold %d MiB", n, most>>20)
	}
	wantStatus(t, "another user", w.do(other, http.MethodPost, importsPath, map[string]string{"content": strings.Repeat("a", 2<<20)}), http.StatusUnprocessableEntity, "")
	if len(answers) != 0 {
		t.Errorf("a body that has a place was answered: %+v", <-answers)
	}
}

// What the web interface sends at the same time for one user, each as large as
// it can be, is not refused for its size.
//
// Task: TASK-0753 AC-04 (S-07)
func TestLargeBodiesAtTheSameTime(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	srv := w.newServer()
	variables := map[string]string{}
	for i := range 15 {
		variables[fmt.Sprintf("V%d", i)] = strings.Repeat("a", 4<<10)
	}
	requests := []paneltest.Request{
		{Method: http.MethodPost, Path: importsPath, Body: `{"content":"` + strings.Repeat(`\u0061`, (4<<20-32)/6) + `"}`},
		{Method: http.MethodPost, Path: eggsPath, Body: `{"definition":{"a":"` + strings.Repeat("a", 1<<20-64) + `"}}`},
		{Method: http.MethodPost, Path: w.clientPath(srv, "/files-token"), Body: `{"access":"write"}`},
		{Method: http.MethodPatch, Path: w.clientPath(srv, "/startup"), Body: map[string]any{"variables": variables}},
	}
	for range 16 { // the route of a client has a limit of its own
		requests = append(requests, paneltest.Request{Method: http.MethodPatch, Path: w.adminPath(srv, "/startup"), Body: map[string]any{"expected_generation": 1, "variables": variables}})
	}
	got := make(chan string, len(requests))
	for _, r := range requests {
		r.Cookie = w.admin
		go func() {
			res := w.p.Do(r)
			got <- fmt.Sprintf("%s %s: %d %s", r.Method, r.Path, res.Status, res.Code())
		}()
	}
	for range requests { // validation_failed or a conflict: all of the body was read
		if s := <-got; strings.Contains(s, "rate_limited") || strings.Contains(s, "bad_request") {
			t.Error(s)
		}
	}
}
