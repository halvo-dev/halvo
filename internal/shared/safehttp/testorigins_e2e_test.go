//go:build halvo_e2e

package safehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func testOriginSend(c *http.Client, rawURL string) (string, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); err == nil {
		err = cerr
	}
	return string(b), err
}

func listenerPort(t *testing.T, s *httptest.Server) string {
	t.Helper()
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// AC 3: with the halvo_e2e tag the allowlist reaches exactly the listed
// loopback origins over http and https, and nothing else.
func TestTestOriginClientReachesOnlyListedOrigins(t *testing.T) {
	var redirectTo string
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, redirectTo, http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "plain")
	}))
	t.Cleanup(plain.Close)
	unlisted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unlisted origin reached")
	}))
	t.Cleanup(unlisted.Close)
	roots, leaf := testCA(t, "127.0.0.1")
	secure := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "secure")
	}))
	secure.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	secure.StartTLS()
	t.Cleanup(secure.Close)

	plainURL := "http://127.0.0.1:" + listenerPort(t, plain)
	secureURL := "https://127.0.0.1:" + listenerPort(t, secure)
	c, err := NewTestOriginClient([]string{plainURL, secureURL + "/"}, PolicyClientOptions{RootCAs: roots, MaxRedirects: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	if got, err := testOriginSend(c, plainURL+"/index.json"); err != nil || got != "plain" {
		t.Fatal(got, err)
	}
	if got, err := testOriginSend(c, secureURL+"/egg.json"); err != nil || got != "secure" {
		t.Fatal(got, err)
	}
	unlistedURL := "http://127.0.0.1:" + listenerPort(t, unlisted)
	for _, raw := range []string{
		unlistedURL + "/", "https://127.0.0.1:" + listenerPort(t, plain) + "/", "http://127.0.0.1:" + listenerPort(t, secure) + "/",
		"http://127.0.0.2:" + listenerPort(t, plain) + "/", "http://localhost:" + listenerPort(t, plain) + "/",
		"http://[::ffff:127.0.0.1]:" + listenerPort(t, plain) + "/", "https://8.8.8.8/", "http://user@" + strings.TrimPrefix(plainURL, "http://") + "/",
	} {
		if _, err := testOriginSend(c, raw); !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("%s: %v", raw, err)
		}
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, plainURL+"/", nil)
	req.Host = "evil.example"
	resp, err := c.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrWrongAuthority) {
		t.Errorf("Host override: %v", err)
	}
	// Redirects stay on listed https origins.
	for target, ok := range map[string]bool{secureURL + "/egg.json": true, unlistedURL + "/": false, plainURL + "/": false} {
		redirectTo = target
		got, err := testOriginSend(c, plainURL+"/redirect")
		if ok != (err == nil) || ok && got != "secure" {
			t.Errorf("redirect to %s: %q %v", target, got, err)
		}
	}
}

func TestAttackTestOriginClientRefusesOrigins(t *testing.T) {
	for _, origins := range [][]string{
		nil, {}, make([]string, maxTestOrigins+1),
		{"http://localhost:8080"}, {"http://8.8.8.8:80"}, {"http://100.64.0.1:80"}, {"http://169.254.169.254:80"},
		{"http://[fd00:ec2::254]:80"}, {"http://[::ffff:127.0.0.1]:80"}, {"http://[fe80::1%25lo0]:80"}, {"http://0.0.0.0:80"},
		{"http://127.0.0.1"}, {"http://127.0.0.1:0"}, {"http://127.0.0.1:080"}, {"http://127.0.0.1:65536"},
		{"ftp://127.0.0.1:21"}, {"http://u@127.0.0.1:80"}, {"http://127.0.0.1:80/path"}, {"http://127.0.0.1:80?"},
		{"http://127.0.0.1:80#f"}, {"127.0.0.1:80"},
	} {
		if _, err := NewTestOriginClient(origins, PolicyClientOptions{}); !errors.Is(err, ErrInvalidTestOrigin) {
			t.Errorf("%q: %v", origins, err)
		}
	}
	if _, err := NewTestOriginClient([]string{"http://10.0.0.1:80"}, PolicyClientOptions{MaxRedirects: MaxRedirectsLimit + 1}); !errors.Is(err, ErrInvalidPolicyClientOptions) {
		t.Fatal(err)
	}
	for _, origins := range [][]string{{"http://10.0.0.1:80"}, {"https://[fd12::1]:8443/", "http://127.0.0.1:9000"}} {
		if _, err := NewTestOriginClient(origins, PolicyClientOptions{}); err != nil {
			t.Errorf("%q: %v", origins, err)
		}
	}
}

// The stream client admits the listed origins without the unary bounds and
// refuses everything else, redirects included.
func TestTestOriginStreamClient(t *testing.T) {
	big := strings.Repeat("s", MaxResponseBytes+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, big)
	}))
	defer srv.Close()
	c, err := NewTestOriginStreamClient([]string{srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := testOriginSend(c, srv.URL+"/"); err != nil || got != big {
		t.Fatalf("listed origin: %d bytes, %v", len(got), err)
	}
	if _, err := testOriginSend(c, srv.URL+"/redirect"); !errors.Is(err, ErrRedirect) {
		t.Fatalf("redirect: %v", err)
	}
	unlisted := "http://127.0.0.1:" + strconv.Itoa(1+srv.Listener.Addr().(*net.TCPAddr).Port%65535)
	for _, u := range []string{unlisted, "https" + strings.TrimPrefix(srv.URL, "http"), "http://1.1.1.1:80/"} {
		if _, err := testOriginSend(c, u); !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("%s: %v", u, err)
		}
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "example.com"
	resp, err := c.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrWrongAuthority) {
		t.Fatalf("Host override: %v", err)
	}
	for _, o := range [][]string{nil, {"https://1.1.1.1:443"}, {"https://example.com:443"}, {"http://127.0.0.1"}} {
		if _, err := NewTestOriginStreamClient(o, nil); !errors.Is(err, ErrInvalidTestOrigin) {
			t.Errorf("%v: %v", o, err)
		}
	}
}
