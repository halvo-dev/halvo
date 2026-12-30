package nodelink_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/golang-jwt/jwt/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func craft(t *testing.T, key ed25519.PrivateKey, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	tok.Header["typ"] = "halvo-node+jwt"
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func jti() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// call runs one NodeLink RPC with the daemon's current assertion source.
func call(t *testing.T, d *paneltest.Daemon, rpc string) error {
	t.Helper()
	c := d.Client()
	switch rpc {
	case "Hello":
		_, err := d.Hello(nil, nil)
		return err
	case "GetServer":
		_, err := c.GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: "srv_01m834d12we2ev08cr3baqwge8"})
		return err
	case "Connect":
		s, err := c.Connect(context.Background())
		if err != nil {
			return err
		}
		defer func() { _ = s.Close() }()
		if err := s.Send(paneltest.Heartbeat()); err != nil && !errors.Is(err, context.Canceled) {
			_, rerr := s.Receive()
			return rerr
		}
		_, err = s.Receive()
		return err
	}
	t.Fatalf("unknown rpc %s", rpc)
	return nil
}

func wantNodeAuthFailed(t *testing.T, what string, err error) {
	t.Helper()
	if connect.CodeOf(err) != connect.CodeUnauthenticated || paneltest.ErrorCode(err) != "node_auth_failed" {
		t.Errorf("%s: err = %v (code %v, detail %q), want unauthenticated node_auth_failed", what, err, connect.CodeOf(err), paneltest.ErrorCode(err))
	}
}

// AC-19: every NodeLink RPC rejects a missing, malformed, expired,
// wrong-aud, foreign-key or replayed assertion with node_auth_failed.
// AC: SPEC-0001 AC-19
func TestAssertionRejectedPerRPC(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("n1")
	d.MustHello(t)
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)

	for _, rpc := range []string{"Hello", "GetServer", "Connect"} {
		now := p.Clock.Now()
		base := jwt.MapClaims{"iss": d.NodeID, "aud": "halvo-panel", "iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(60 * time.Second).Unix()}
		with := func(k string, v any) jwt.MapClaims {
			c := jwt.MapClaims{"jti": jti()}
			for kk, vv := range base {
				c[kk] = vv
			}
			c[k] = v
			return c
		}
		cases := map[string]func() string{
			"missing":     func() string { return "" },
			"malformed":   func() string { return "not.a.jwt" },
			"expired":     func() string { return craft(t, d.Key, with("exp", now.Add(-31*time.Second).Unix())) },
			"wrong aud":   func() string { return craft(t, d.Key, with("aud", "halvo-daemon")) },
			"foreign key": func() string { return craft(t, otherKey, with("jti", jti())) },
			"unknown node": func() string {
				return craft(t, d.Key, with("iss", "node_01m834d12we2e8b2v8d8353hcz"))
			},
			"too long lifetime": func() string { return craft(t, d.Key, with("exp", now.Add(61*time.Second).Unix())) },
		}
		for name, mk := range cases {
			d.Assertion = mk
			wantNodeAuthFailed(t, rpc+" "+name, call(t, d, rpc))
		}
		// Replay inside the validity window.
		fixed := d.SignAssertion()
		d.Assertion = func() string { return fixed }
		if err := call(t, d, rpc); rpc != "Connect" && rpc != "GetServer" && err != nil {
			t.Fatalf("%s first use: %v", rpc, err)
		}
		wantNodeAuthFailed(t, rpc+" replay", call(t, d, rpc))
		// Replay after exp but within exp + 30 s: valid by time, rejected
		// as replay.
		p.Clock.Advance(80 * time.Second)
		wantNodeAuthFailed(t, rpc+" replay after exp", call(t, d, rpc))
		d.Assertion = nil
	}

	// Two concurrent uses of one assertion: exactly one succeeds.
	shared := d.SignAssertion()
	d.Assertion = func() string { return shared }
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, rejected := 0, 0
	for range 8 {
		wg.Go(func() {
			_, err := d.Hello(nil, nil)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else if paneltest.ErrorCode(err) == "node_auth_failed" {
				rejected++
			}
		})
	}
	wg.Wait()
	if ok != 1 || rejected != 7 {
		t.Fatalf("concurrent uses: %d ok, %d rejected", ok, rejected)
	}
}

// AC-19: jti rows are kept at least until exp + 30 s and pruned no earlier
// than exp + 60 s.
// AC: SPEC-0001 AC-19
func TestJTIPruning(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("prune")
	start := p.Clock.Now()
	tok := d.SignAssertion()
	d.Assertion = func() string { return tok }
	d.MustHello(t)
	count := func() int {
		var n int
		_ = p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM nodelink.assertion_jtis").Scan(&n)
		return n
	}
	p.Clock.Set(start.Add(60*time.Second + 59*time.Second)) // exp + 59 s
	if err := p.App.NodeLink.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatal("jti pruned before exp + 60 s")
	}
	wantNodeAuthFailed(t, "replay before pruning", call(t, d, "Hello"))
	p.Clock.Set(start.Add(60*time.Second + 61*time.Second))
	if err := p.App.NodeLink.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Fatal("jti not pruned after exp + 60 s")
	}
	// After pruning the assertion is far past exp + skew and still fails.
	wantNodeAuthFailed(t, "old assertion after pruning", call(t, d, "Hello"))
}

// AC-22: the pre-auth slot per IP (16) is taken before the assertion is
// verified and released on every path.
// AC: SPEC-0001 AC-22
func TestPreAuthLimit(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("preauth")
	ctx := context.Background()
	// Rejected requests release their slot: far more than 16 in a row.
	d.Assertion = func() string { return "bad" }
	for i := range 40 {
		if err := call(t, d, "Hello"); paneltest.ErrorCode(err) != "node_auth_failed" {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	d.Assertion = nil

	// Hold 16 requests in verification (the jti insert waits on a table
	// lock); the 17th from the same IP waits for a second and is refused.
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE nodelink.assertion_jtis IN EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, nodelink.PreAuthPerIP)
	for range nodelink.PreAuthPerIP {
		wg.Go(func() { _, err := d.Hello(nil, nil); errs <- err })
	}
	paneltest.Eventually(t, 10*time.Second, "all pre-auth requests reaching verification", func() bool {
		var waiting int
		_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%assertion_jtis%'").Scan(&waiting)
		return waiting == nodelink.PreAuthPerIP
	})
	_, err = d.Hello(nil, nil)
	if connect.CodeOf(err) != connect.CodeResourceExhausted || paneltest.ErrorCode(err) != "rate_limited" {
		t.Fatalf("17th pre-auth request: %v", err)
	}
	// One that still waits when a slot is free goes on.
	p.App.NodeLink.WaitForSlots(time.Minute)
	next := make(chan error, 1)
	go func() { _, err := d.Hello(nil, nil); next <- err }()
	paneltest.Eventually(t, 10*time.Second, "the next request waiting", func() bool {
		known, others := p.App.NodeLink.WaitingCalls()
		return known+others == 1
	})
	_ = tx.Rollback(ctx)
	if err := paneltest.Outcome(t, next); err != nil {
		t.Fatalf("the request that waited: %v", err)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("held request: %v", err)
		}
	}
	if _, err := d.Hello(nil, nil); err != nil {
		t.Fatalf("after release: %v", err)
	}
}
