package safehttp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
)

// TestAttackHostOverride is the S1 regression test (security review of
// TASK-0012): a Host override must not select another virtual host behind
// the pinned authority. It fails before any dial.
func TestAttackHostOverride(t *testing.T) {
	e := newEnv(t)
	var seen atomic.Value
	e.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Host)
		_, _ = io.WriteString(w, "ok")
	})
	c := e.client(t, "https://example.com", false)
	do := func(d doer, host string) error {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.com/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := d.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	for _, host := range []string{"admin.internal", "example.com:8443", "example.com.evil.test", "user@example.com", "example.com/x", "10.0.0.5", "example.com:443 "} {
		for _, d := range []doer{c.Unary(), c.Stream()} {
			if err := do(d, host); !errors.Is(err, ErrWrongAuthority) {
				t.Errorf("Host %q: err = %v, want ErrWrongAuthority", host, err)
			}
		}
	}
	if n := len(e.dialer.dials()); n != 0 {
		t.Fatalf("dialed %d times for refused Host overrides", n)
	}
	if seen.Load() != nil {
		t.Fatalf("server saw Host %v", seen.Load())
	}
	for _, host := range []string{"example.com", "EXAMPLE.com", "example.com:443"} {
		if err := do(c.Unary(), host); err != nil {
			t.Errorf("Host %q: %v", host, err)
		}
	}
	if got := seen.Load(); got == "admin.internal" {
		t.Fatalf("server saw Host %v", got)
	}

	// The public client binds Host to the request URL as well.
	pub, err := NewPublic(PublicConfig{RootCAs: e.pool, Resolver: e.resolver, Dialer: e.dialer})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.CloseIdleConnections()
	if err := do(pub.Unary(), "admin.internal"); !errors.Is(err, ErrWrongAuthority) {
		t.Errorf("public client Host override: %v", err)
	}
}

// TestAttackGuardsCannotBeRemoved is the S2 regression test: the senders
// handed out by a Client expose nothing but Do, so no caller can replace
// the guarded transport, the timeout or the redirect policy for others.
func TestAttackGuardsCannotBeRemoved(t *testing.T) {
	c, err := New(Config{Authority: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"Unary": c.Unary(), "Stream": c.Stream()} {
		typ := reflect.TypeOf(v)
		if typ == reflect.TypeOf((*http.Client)(nil)) {
			t.Fatalf("%s returns the shared *http.Client", name)
		}
		base := typ
		if base.Kind() == reflect.Pointer {
			base = base.Elem()
		}
		if base.Kind() == reflect.Struct {
			for i := range base.NumField() {
				if base.Field(i).IsExported() {
					t.Errorf("%s: exported field %s", name, base.Field(i).Name)
				}
			}
		}
		for i := range typ.NumMethod() {
			if m := typ.Method(i).Name; m != "Do" {
				t.Errorf("%s: method %s besides Do", name, m)
			}
		}
	}
	// The PoC: a plain-HTTP loopback server stays unreachable through the
	// client no matter what a caller does with what it was handed.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	if _, err := get(t, c.Unary(), srv.URL); !errors.Is(err, ErrWrongAuthority) {
		t.Fatalf("plain HTTP loopback: %v", err)
	}
	var zero Doer
	if _, err := get(t, zero, "https://example.com/"); err == nil {
		t.Fatal("zero Doer sent a request")
	}
}
