package gatewayproxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestUploadDeclarationIsCappedAndFitsRemainingDuration(t *testing.T) {
	for _, test := range []struct {
		name      string
		length    int64
		remaining time.Duration
		want      int
	}{
		{"oversized", (256 << 20) + 1, time.Hour, 413},
		{"impossible-in-window", 1 << 20, 10 * time.Second, 413},
		{"exact-window-capacity", 640 << 10, 10 * time.Second, 200},
		{"exact-size-cap", 256 << 20, 6 * time.Hour, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, id := newTestProxy(t, 1<<40, 1<<40, 1<<40, transportFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}))
				ctx, cancel := context.WithTimeout(t.Context(), test.remaining)
				defer cancel()
				body := &unreadBody{}
				r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/"+id+"/config", body)
				r.ContentLength = test.length
				r.SetBasicAuth(id, "fixture")
				w := httptest.NewRecorder()
				p.ServeHTTP(w, r)
				if w.Code != test.want || body.reads != 0 {
					t.Fatalf("declared upload: status=%d want=%d reads=%d", w.Code, test.want, body.reads)
				}
				if p.Usage()[id] != (Usage{}) {
					t.Fatal("oversized declaration held target-wide budget")
				}
				j, err := ReadRefusals(p.cfg.StateFile)
				if err != nil || j.Through != 0 {
					t.Fatal("size refusal created D107 evidence")
				}
				if got := upload(p, id, 1); got != 200 {
					t.Fatalf("next writer could not use target budget: %d", got)
				}
			})
		})
	}
}

func TestOversizedSlowDeclarationCannotHoldTargetBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, id := newTestProxy(t, 1<<40, 1<<40, 1<<40, nil)
		reader, writer := io.Pipe() // The client keeps its body open without sending.
		var wg sync.WaitGroup
		t.Cleanup(func() { _ = writer.Close(); _ = reader.Close(); wg.Wait() })
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+id+"/config", reader)
		r.ContentLength = 1 << 40
		r.SetBasicAuth(id, "fixture")
		w := httptest.NewRecorder()
		done := make(chan struct{})
		wg.Go(func() { defer close(done); p.ServeHTTP(w, r) })
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("oversized slow body retained an admitted request")
		}
		if w.Code != 413 || p.Usage()[id] != (Usage{}) {
			t.Fatal("oversized slow declaration reserved target budget")
		}
		if status := upload(p, id, 1); status != 200 {
			t.Fatalf("another upload was blocked by a declaration: %d", status)
		}
	})
}

type deadlineResponse struct {
	*httptest.ResponseRecorder
	mu       sync.Mutex
	deadline time.Time
}

func (w *deadlineResponse) SetReadDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadline = deadline
	return nil
}

func TestSlowUploadAbortsAndReleasesReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, id := newTestProxy(t, 8<<20, 16<<20, 32<<20, nil)
		reader, writer := io.Pipe()
		t.Cleanup(func() { _ = writer.Close(); _ = reader.Close() })
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+id+"/config", reader)
		r.ContentLength = 4 << 20
		r.SetBasicAuth(id, "fixture")
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { defer close(done); p.ServeHTTP(w, r) }()
		if _, err := writer.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if u := p.Usage()[id]; u.InFlight != 4<<20 {
			t.Fatalf("missing live reservation: %+v", u)
		}
		synctest.Sleep(61 * time.Second)
		select {
		case <-done:
		default:
			t.Fatal("slow upload survived the minimum-throughput window")
		}
		if w.Code != http.StatusBadGateway {
			t.Fatalf("slow upload status: %d", w.Code)
		}
		if u := p.Usage()[id]; u.InFlight != 0 || u.Used != 1 {
			t.Fatalf("slow upload accounting: %+v", u)
		}
	})
}

func TestUploadAboveMinimumThroughputRenewsReadWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, id := newTestProxy(t, 16<<20, 32<<20, 64<<20, nil)
		reader, writer := io.Pipe()
		t.Cleanup(func() { _ = writer.Close(); _ = reader.Close() })
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+id+"/config", reader)
		r.ContentLength = 8 << 20
		r.SetBasicAuth(id, "fixture")
		w := &deadlineResponse{ResponseRecorder: httptest.NewRecorder()}
		done := make(chan struct{})
		go func() { defer close(done); p.ServeHTTP(w, r) }()
		for i := range 4 {
			if _, err := io.WriteString(writer, strings.Repeat("x", 2<<20)); err != nil {
				t.Fatalf("healthy upload aborted: %v", err)
			}
			if i == 1 {
				w.mu.Lock()
				deadline := w.deadline
				w.mu.Unlock()
				if !deadline.After(time.Now().Add(59 * time.Second)) {
					t.Fatal("read deadline did not roll with body progress before the rate window")
				}
			}
			synctest.Sleep(30 * time.Second)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		<-done
		if w.Code != 200 {
			t.Fatalf("healthy upload status: %d", w.Code)
		}
		if u := p.Usage()[id]; u.InFlight != 0 || u.Used != 8<<20 {
			t.Fatalf("healthy upload accounting: %+v", u)
		}
	})
}
