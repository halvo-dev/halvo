package webhooks

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0191 AC-01 (D67).

// AC: SPEC-0008 AC-11
// TASK-0191 AC-04 (D67).
// AC: SPEC-0008 AC-11
func TestD67ResponseClasses(t *testing.T) {
	for _, status := range []int{200, 204, 301, 400, 401, 403, 404, 408, 418, 429, 500, 502, 503, 504, 599} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer srv.Close()
			now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
			d := &Deliverer{Clock: clock.NewManual(now)}
			a := &attempt{deliveryID: "first", endpoint: secret.New(srv.URL), scope: ScopeGlobal, allowPrivate: true,
				deny: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:443")}, created: now, attempts: 1}
			out := d.do(context.Background(), a)
			want := classFinal
			if status >= 200 && status < 300 {
				want = classSent
			} else if status == 429 || status >= 500 {
				want = classRetry
			}
			if out.class != want || out.status != status {
				t.Fatalf("got %+v, want %s/%d", out, want, status)
			}
		})
	}
}

// TASK-0191 AC-01 (D67).

// AC: SPEC-0008 AC-11
// TASK-0191 AC-04 (D67).
// AC: SPEC-0008 AC-11
func TestD67BackoffAndDeadline(t *testing.T) {
	var previous time.Duration
	for n := 1; n <= 20; n++ {
		delay := transientBackoff("first", n)
		ceiling := min(InitialBackoff*time.Duration(1<<min(n-1, 10)), MaxTransientBackoff)
		if delay < ceiling/2 || delay > ceiling || n <= 6 && delay < previous {
			t.Fatalf("attempt %d: delay %s, ceiling %s, previous %s", n, delay, ceiling, previous)
		}
		if delay != transientBackoff("first", n) {
			t.Fatal("jitter changed on restart")
		}
		previous = delay
	}
	if transientBackoff("first", 1) == transientBackoff("second", 1) {
		t.Fatal("independent deliveries have identical jitter")
	}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	clk := clock.NewManual(now)
	d := &Deliverer{Clock: clk}
	a := &attempt{deliveryID: "first", attempts: 8, created: now}
	if got := d.transient(a, 503, ""); got.class != classRetry {
		t.Fatalf("old five-attempt ceiling: %+v", got)
	}
	clk.Advance(RetryLifetime - time.Second)
	if got := d.transient(a, 503, ""); got.class != classFinal {
		t.Fatalf("retry scheduled beyond 24 h: %+v", got)
	}
	// A lease reclaimed after an outage must not send after the deadline.
	a.expired, a.lastStatus = true, 503
	if got := d.do(context.Background(), a); got.class != classFinal || got.status != 503 {
		t.Fatalf("expired attempt: %+v", got)
	}
	a.expired = false
	clk.Advance(time.Second)
	if got := d.do(context.Background(), a); got.class != classFinal || got.status != 503 {
		t.Fatalf("deadline passed between claim and send: %+v", got)
	}
}

// TASK-0191 AC-01 (D67).

// AC: SPEC-0008 AC-11
// TASK-0191 AC-04 (D67).
// AC: SPEC-0008 AC-11
func TestD67TimeoutAndConnectionError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("deadline-expired request reached receiver")
	}))
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	d := &Deliverer{Clock: clock.NewManual(now)}
	a := &attempt{deliveryID: "timeout", endpoint: secret.New(srv.URL), scope: ScopeGlobal, allowPrivate: true,
		deny: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:443")}, created: now, attempts: 7}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if out := d.do(ctx, a); out.class != classRetry || out.status != 0 || out.errorType != ErrorEndpointRefused {
		t.Fatalf("timeout: %+v", out)
	}
	srv.Close()
	if out := d.do(context.Background(), a); out.class != classRetry || out.status != 0 || out.errorType != ErrorEndpointRefused {
		t.Fatalf("connection: %+v", out)
	}
}
