package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/clientip"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// A trusted proxy has half of the connections of a listener. Every other address
// keeps its tenth, one in the same IPv6 network included.
//
// Task: TASK-0749 AC-01, AC-03 (S-08, S-09)
func TestShareOfATrustedProxy(t *testing.T) {
	trusted := func(peer netip.Addr) bool {
		return peer == netip.MustParseAddr("192.0.2.2") || peer == netip.MustParseAddr("2001:db8::2")
	}
	for _, tc := range []struct {
		limit   int
		from    string
		trusted func(netip.Addr) bool
		want    int
	}{
		{409, "192.0.2.2", trusted, 204},
		{409, "::ffff:192.0.2.2", trusted, 204},
		{409, "2001:db8::2", trusted, 204},
		{409, "2001:db8::3", trusted, 40},
		{409, "192.0.2.3", trusted, 40},
		{409, "192.0.2.2", noProxy, 40},
		{minCap, "192.0.2.2", trusted, 8},
		{minCap, "192.0.2.3", trusted, 4},
	} {
		synctest.Test(t, func(t *testing.T) {
			n := newNetwork(t)
			l := newLimitListener(n, tc.limit, nil, tc.trusted)
			defer func() { _ = l.Close() }()
			go func() {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					t.Cleanup(func() { _ = c.Close() })
				}
			}()
			n.dial(tc.from, tc.want+1)
			synctest.Wait()
			if l.Open() != tc.want || l.Rejected() != 1 {
				t.Errorf("%s of %d: %d connections are open and %d were refused, want %d and 1", tc.from, tc.limit, l.Open(), l.Rejected(), tc.want)
			}
		})
	}
}

// slowConfig is a setting that can take its time.
type slowConfig struct {
	clientip.Config
	proxies chan []netip.Prefix
	asked   int
}

func (c *slowConfig) TrustedProxies(context.Context) []netip.Prefix {
	c.asked++
	return <-c.proxies
}

// A listener gets its answer at once, however long the database takes. It is the
// last known one until the new one is there.
//
// Task: TASK-0749 AC-01 (S-08)
func TestTheListenerDoesNotWaitForTheSetting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		old, next := netip.MustParsePrefix("192.0.2.2/32"), netip.MustParsePrefix("198.51.100.0/24")
		config := &slowConfig{proxies: make(chan []netip.Prefix, 1)}
		config.proxies <- []netip.Prefix{old}
		p := newProxies(ctx, config)
		for range 100 {
			if !p.has(old.Addr()) || p.has(next.Addr()) {
				t.Fatal("the last known proxies are not used")
			}
			synctest.Wait()
		}
		if config.asked != 2 {
			t.Errorf("the setting was read %d times, want one more time that has not ended", config.asked)
		}
		config.proxies <- []netip.Prefix{next}
		synctest.Wait()
		if p.has(old.Addr()) || !p.has(next.Addr()) {
			t.Error("the new proxies are not used")
		}
		close(config.proxies) // no proxy any more, and no waiting
		synctest.Wait()
		if p.has(next.Addr()) {
			t.Error("the proxies of before are still used")
		}
	})
}

// Everybody behind a trusted proxy together has used up its connections. A
// visitor who comes directly and the daemon of a node still get in, also when
// the proxy goes on. The listener follows the setting without a restart.
//
// Task: TASK-0749 AC-01, AC-02 (S-08, S-09)
func TestAttackShareBehindATrustedProxy(t *testing.T) {
	const (
		proxy, visitor, node = "192.0.2.2", "203.0.113.7", "203.0.113.8"
		tenth, half          = 20, 100
	)
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("a")
	trusted := trustedProxies(t.Context(), p.App.Settings, p.Clock)
	set := func(proxies string, want bool) {
		t.Helper()
		if _, err := p.App.Settings.Update(t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
			map[string]settings.Change{"security.trusted_proxies": {Value: proxies}}); err != nil {
			t.Fatal(err)
		}
		paneltest.Eventually(t, 10*time.Second, "the listener knows the setting", func() bool {
			return trusted.has(netip.MustParseAddr(proxy)) == want
		})
	}

	n := newNetwork(t)
	srv, l, err := panelServer(n, 10*tenth, trusted.has, httpserver.Config{Handler: p.App.Handler, Dev: true, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close(); <-served })
	want := func(when string, open int, displaced uint64) {
		t.Helper()
		paneltest.Eventually(t, 10*time.Second, when, func() bool { return l.Open() == open && l.Displaced() == displaced })
		if l.Rejected() != 0 {
			t.Errorf("%s: %d connections were refused", when, l.Rejected())
		}
	}
	get := func(ip string) {
		t.Helper()
		c := n.dial(ip, 1)
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		go func() {
			_, _ = io.WriteString(c, "GET /api/client/account HTTP/1.1\r\nHost: "+p.PublicURL.Host+"\r\nConnection: close\r\n\r\n")
		}()
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("from %s: %v", ip, err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized { // the panel has answered
			t.Errorf("from %s: %s", ip, res.Status)
		}
	}

	n.dial(proxy, tenth+1)
	want("the proxy is like any other address", tenth, 1)
	set(proxy+"/32", true)
	n.dial(proxy, half+1)
	want("the proxy has its share", tenth+half, 2)

	h2 := new(http.Protocols)
	h2.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: h2, DialContext: func(context.Context, string, string) (net.Conn, error) { return n.dial(node, 1), nil }}
	defer transport.CloseIdleConnections()
	direct, client := p.URL, p.H2C
	p.URL, p.H2C = "http://node.invalid", &http.Client{Transport: transport}
	defer func() { p.URL, p.H2C = direct, client }()
	d.MustHello(t)
	get(visitor)
	want("both got in", tenth+half+1, 2)
	n.dial(proxy, half)
	want("the proxy goes on", tenth+half+1, 2+half)
	d.MustHello(t)
	get(visitor)

	n.dial(visitor, tenth+1)
	want("a visitor next to the proxy", tenth+half+1+tenth, 2+half+1)
	set("", false)
	n.dial(proxy, 1)
	want("the proxy is like any other address again", tenth+half+1+tenth, 2+half+2)
}

// serve gives both of its listeners the proxies of the setting, a proxy on the
// same machine included. Without one an address has its tenth, as before.
//
// Task: TASK-0749 AC-01, AC-03 (S-08, S-09)
func TestServeKnowsTheTrustedProxies(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	for _, tc := range []struct {
		name, proxies   string
		https, redirect int // connections that stay, of 60 and of 20
	}{
		{"no proxy", "", 34, 5}, // the 35th one is the request below
		{"a proxy on this machine", "127.0.0.1/32,::1/128", 60, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: "https://panel.example.com",
				envTLSAuto: "true", envTLSDir: t.TempDir(), envACMEDir: t.TempDir(), envHTTPListen: "127.0.0.1:0", "HALVO_DATA_DIR": t.TempDir(),
				"HALVO_SECURITY_TRUSTED_PROXIES": tc.proxies,
			}
			ctx, cancel := context.WithCancel(t.Context())
			ready, done := make(chan string, 1), make(chan int, 1)
			var logs lines
			go func() {
				done <- Main(ctx, []string{"serve", "--dev", "--listen", "127.0.0.1:0"}, IO{Env: mapEnv(env), Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &logs,
					Ready: func(addr string) { ready <- addr }, openFiles: func() (uint64, error) { return 1024, nil }})
			}()
			defer func() { cancel(); <-done }()
			var https string
			select {
			case https = <-ready:
			case code := <-done:
				done <- code
				t.Fatalf("serve ended with %d: %s", code, logs.String())
			}
			// stay opens count idle connections and returns how many the panel
			// leaves open. It has dealt with all of them when it has answered or
			// ended one more.
			stay := func(addr string, count int) (open int) {
				t.Helper()
				dial := func() net.Conn {
					c, err := new(net.Dialer).DialContext(t.Context(), "tcp", addr)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = c.Close() })
					_ = c.SetDeadline(time.Now().Add(20 * time.Second))
					return c
				}
				var conns []net.Conn
				for range count {
					conns = append(conns, dial())
				}
				c := dial()
				_, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: panel\r\n\r\n") // not TLS, but that ends it as well
				_, _ = c.Read(make([]byte, 1))
				for _, c := range conns {
					_ = c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
					if _, err := io.Copy(io.Discard, c); err != nil { // not the end of the connection
						open++
					}
				}
				return open
			}
			if got := stay(https, 60); got != tc.https {
				t.Errorf("%d of 60 connections to the panel stay, want %d", got, tc.https)
			}
			if got := stay(logs.find(t, "automatic TLS on", "http_listen"), 20); got != tc.redirect {
				t.Errorf("%d of 20 connections to the redirect stay, want %d", got, tc.redirect)
			}
		})
	}
}

// lines is a log that can be read while it is written.
type lines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// find returns an attribute of the line with the message msg.
func (l *lines) find(t *testing.T, msg, key string) string {
	t.Helper()
	for line := range strings.Lines(l.String()) {
		var attrs map[string]any
		if json.Unmarshal([]byte(line), &attrs) == nil && attrs["msg"] == msg {
			value, _ := attrs[key].(string)
			return value
		}
	}
	t.Fatalf("no line %q in %s", msg, l)
	return ""
}
