package safehttp

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

// AC: SPEC-0006 AC-06
func TestCONNECTProxyPublicAndPrivate(t *testing.T) {
	for _, ip := range []string{"8.8.8.8", "10.2.3.4", "fd00::1"} {
		t.Run(ip, func(t *testing.T) {
			server, pool := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Proxy-Authorization") != "" {
					t.Error("proxy auth leaked")
				}
				_, _ = io.WriteString(w, "tunneled")
			}))
			resolver := newResolver()
			resolver.set("example.com", ip)
			dialer := newDialer()
			dialer.route(net.JoinHostPort(ip, "443"), server.Listener.Addr().String())
			proxy, e := StartProxy(context.Background(), ProxyConfig{Endpoint: "https://example.com/repository", Resolver: resolver, Dialer: dialer, AllowPrivateNetwork: ip != "8.8.8.8", SavedAddresses: []netip.Addr{netip.MustParseAddr(ip)}})
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = proxy.Close() }()
			proxyURL, e := url.Parse(proxy.URL())
			if e != nil {
				t.Fatal(e)
			}
			tr := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
			defer tr.CloseIdleConnections()
			client := &http.Client{Transport: tr, Timeout: time.Second * 5}
			req, e := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.com/test", nil)
			if e != nil {
				t.Fatal(e)
			}
			resp, e := client.Do(req)
			if e != nil {
				t.Fatal(e)
			}
			b, e := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if e != nil || string(b) != "tunneled" {
				t.Fatal(string(b), e)
			}
			if len(dialer.dials()) != 1 || dialer.dials()[0] != net.JoinHostPort(ip, "443") {
				t.Fatal(dialer.dials())
			}
		})
	}
}

func connectStatus(t *testing.T, p *Proxy, authority, credential string) int {
	t.Helper()
	u, e := url.Parse(p.URL())
	if e != nil {
		t.Fatal(e)
	}
	d := net.Dialer{Timeout: time.Second}
	conn, e := d.DialContext(context.Background(), "tcp", u.Host)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = conn.Close() }()
	if e = conn.SetDeadline(time.Now().Add(time.Second * 5)); e != nil {
		t.Fatal(e)
	}
	if _, e = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", authority, authority, credential); e != nil {
		t.Fatal(e)
	}
	resp, e := http.ReadResponse(bufio.NewReader(conn), nil)
	if e != nil {
		t.Fatal(e)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}
func proxyCredential(p *Proxy) string {
	u, _ := url.Parse(p.URL())
	password, _ := u.User.Password()
	return base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + password))
}

// AC: SPEC-0006 AC-06
func TestAttackCONNECTRebindingAndPolicy(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1", "169.254.169.254", "169.254.1.1", "10.1.2.3", "fc00::1", "100.64.0.1", "0.0.0.0", "224.0.0.1", "::ffff:127.0.0.1"} {
		t.Run(ip, func(t *testing.T) {
			resolver := newResolver()
			resolver.set("example.com", ip)
			if p, e := StartProxy(context.Background(), ProxyConfig{Endpoint: "https://example.com", Resolver: resolver}); e == nil {
				_ = p.Close()
				t.Fatal("blocked endpoint accepted")
			}
		})
	}
	for _, tc := range []struct {
		name, initial, changed string
		allow                  bool
		saved                  []netip.Addr
	}{
		{"rebind", "8.8.8.8", "10.1.2.3", false, nil},
		{"private changed", "10.1.2.3", "10.1.2.4", true, []netip.Addr{netip.MustParseAddr("10.1.2.3")}},
		{"mixed answer", "8.8.8.8", "8.8.8.8,169.254.169.254", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := newResolver()
			resolver.set("example.com", tc.initial, tc.changed)
			dialer := newDialer()
			p, e := StartProxy(context.Background(), ProxyConfig{Endpoint: "https://example.com", Resolver: resolver, Dialer: dialer, AllowPrivateNetwork: tc.allow, SavedAddresses: tc.saved})
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = p.Close() }()
			if got := connectStatus(t, p, "example.com:443", proxyCredential(p)); got != http.StatusForbidden {
				t.Fatal(got)
			}
			if len(dialer.dials()) != 0 {
				t.Fatal("dial before checks")
			}
		})
	}
	resolver := newResolver()
	resolver.set("example.com", "8.8.8.8")
	p, e := StartProxy(context.Background(), ProxyConfig{Endpoint: "https://example.com", Resolver: resolver})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = p.Close() }()
	for _, authority := range []string{"evil.test:443", "example.com:80", "127.0.0.1:443", "example.com:443@evil.test:443"} {
		if s := connectStatus(t, p, authority, proxyCredential(p)); s != http.StatusForbidden && s != http.StatusBadRequest {
			t.Fatal(authority, s)
		}
	}
	if s := connectStatus(t, p, "example.com:443", base64.StdEncoding.EncodeToString([]byte("halvo:wrong"))); s != http.StatusProxyAuthRequired {
		t.Fatal(s)
	}
}

func TestAttackCONNECTActualPeerAndPrivatePins(t *testing.T) {
	server, _ := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	resolver := newResolver()
	resolver.set("example.com", "8.8.8.8")
	dialer := newDialer()
	dialer.route("8.8.8.8:443", server.Listener.Addr().String())
	dialer.remote["8.8.8.8:443"] = "169.254.169.254:443"
	p, e := StartProxy(context.Background(), ProxyConfig{Endpoint: "https://example.com", Resolver: resolver, Dialer: dialer})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = p.Close() }()
	if s := connectStatus(t, p, "example.com:443", proxyCredential(p)); s != http.StatusForbidden {
		t.Fatal(s)
	}
	for _, ip := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.2"} {
		r := newResolver()
		r.set("example.com", ip)
		saved := []netip.Addr{netip.MustParseAddr("10.0.0.1")}
		if strings.HasPrefix(ip, "127") || strings.HasPrefix(ip, "169") {
			saved = append(saved, netip.MustParseAddr(ip))
		}
		if p, e := StartProxy(context.Background(), ProxyConfig{Endpoint: "https://example.com", Resolver: r, AllowPrivateNetwork: true, SavedAddresses: saved}); e == nil {
			_ = p.Close()
			t.Fatal("unapproved private address accepted", ip)
		}
	}
}

func TestProxyKeepsResolverAnswersImmutable(t *testing.T) {
	r := newResolver()
	r.set("example.com", "::ffff:8.8.8.8")
	got, e := ResolveEndpoint(context.Background(), "https://example.com", r)
	if e != nil || got[0].String() != "8.8.8.8" {
		t.Fatal(got, e)
	}
	original, e := r.LookupNetIP(context.Background(), "ip", "example.com")
	if e != nil || !original[0].Is4In6() {
		t.Fatal("resolver's cached answer was mutated", original, e)
	}
}
