package admin_test

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/clientip"
)

// SPEC-0010 AC-15, D18, D28, D39, D44 (S-09, T-B11, T-B13): the
// settings-backed proxy configuration through the installed resolver
// middleware. The test panel's requests come from 127.0.0.1; the session
// a login creates records the client address the resolver gave every
// consumer.
// AC: SPEC-0010 AC-15
func TestAttackClientIPThroughTheMiddleware(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	u := p.CreateUser("visitor", false)
	set := func(values map[string]any) {
		t.Helper()
		changes := map[string]settings.Change{}
		for k, v := range values {
			changes[k] = settings.Change{Value: v}
		}
		if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, changes); err != nil {
			t.Fatal(err)
		}
	}
	login := func(headers map[string]string) (int, string) {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Headers: headers,
			Body: map[string]string{"identifier": u.Username, "password": u.Password}})
		if res.Status != http.StatusOK {
			return res.Status, res.Code()
		}
		var ip string
		if err := p.Pool.QueryRow(ctx, `SELECT ip FROM auth.sessions WHERE user_id = $1 ORDER BY id DESC LIMIT 1`, u.ID).Scan(&ip); err != nil {
			t.Fatal(err)
		}
		return res.Status, ip
	}
	cf := clientip.CloudflareRanges()[0].Addr().Next().String() // inside the bundled ranges
	forged := map[string]string{"X-Forwarded-For": "203.0.113.7", "CF-Connecting-IP": "198.51.100.9"}

	// No trusted proxy: the socket peer, forged headers ignored.
	if st, ip := login(forged); st != http.StatusOK || ip != "127.0.0.1" {
		t.Fatalf("untrusted peer: %d %s", st, ip)
	}
	// A trusted nginx on loopback: the right-most untrusted XFF hop; a
	// forged CF-Connecting-IP from a non-Cloudflare hop is ignored even
	// with edge = cloudflare.
	set(map[string]any{"security.trusted_proxies": "127.0.0.1/32, 10.0.0.0/8", "security.edge": "cloudflare"})
	for name, c := range map[string]struct {
		headers map[string]string
		want    string
	}{
		"trusted nginx, forged CF header":    {forged, "203.0.113.7"},
		"mixed trusted and untrusted hops":   {map[string]string{"X-Forwarded-For": "198.51.100.1, 203.0.113.50, 10.1.2.3"}, "203.0.113.50"},
		"Cloudflare hop with edge":           {map[string]string{"X-Forwarded-For": cf, "CF-Connecting-IP": "198.51.100.9"}, "198.51.100.9"},
		"only trusted hops":                  {map[string]string{"X-Forwarded-For": "10.0.0.9, 10.0.0.8"}, "10.0.0.9"},
		"no forwarding header":               {nil, "127.0.0.1"},
		"untrusted garbage left of a client": {map[string]string{"X-Forwarded-For": "unknown, 203.0.113.8"}, "203.0.113.8"},
	} {
		if st, ip := login(c.headers); st != http.StatusOK || ip != c.want {
			t.Errorf("%s: %d %s, want %s", name, st, ip, c.want)
		}
	}
	// Without edge = cloudflare the CF header is never the client.
	set(map[string]any{"security.edge": "none"})
	if st, ip := login(map[string]string{"X-Forwarded-For": cf, "CF-Connecting-IP": "198.51.100.9"}); st != http.StatusOK || ip != cf {
		t.Fatalf("Cloudflare hop without edge: %d %s", st, ip)
	}
	// Malformed, oversized and duplicate headers behind the trusted proxy
	// are refused (400), never attributed to the proxy.
	long := strings.Repeat("203.0.113.1, ", 200) + "203.0.113.2"
	many := strings.Repeat("10.0.0.1,", 20) + "203.0.113.3"
	for name, req := range map[string]*http.Request{
		"malformed": request(t, p, map[string][]string{"X-Forwarded-For": {"not-an-ip"}}),
		"oversized": request(t, p, map[string][]string{"X-Forwarded-For": {long}}),
		"too many":  request(t, p, map[string][]string{"X-Forwarded-For": {many}}),
		"duplicate": request(t, p, map[string][]string{"X-Forwarded-For": {"203.0.113.4", "203.0.113.5"}}),
		"two CF":    request(t, p, map[string][]string{"X-Forwarded-For": {cf}, "CF-Connecting-IP": {"198.51.100.1", "198.51.100.2"}}),
	} {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil || res.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"bad_request"`) || !strings.Contains(string(body), "The forwarding headers of the request are invalid.") {
			t.Errorf("%s: %d %s, %v; want 400 bad_request", name, res.StatusCode, body, err)
		}
	}
	// An invalid stored list is refused by the store (cidr_list, ≤ 64).
	bad := strings.Repeat("10.0.0.0/8,", 64) + "10.0.0.0/8"
	for _, v := range []string{"10.0.0.0/33", "example.test", bad} {
		if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
			map[string]settings.Change{"security.trusted_proxies": {Value: v}}); err == nil {
			t.Errorf("trusted proxies %q accepted", v)
		}
	}
}

func request(t *testing.T, p *paneltest.Panel, h map[string][]string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, p.URL+"/api/client/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	return req
}

// SPEC-0010 AC-15, D39 (seam): no panel HTTP consumer reads the socket
// address or a forwarding header itself; the one resolver
// (internal/shared/clientip) does, and consumers read its result from
// the request context (authhttp.ClientIP).
// AC: SPEC-0010 AC-15
func TestAttackClientIPSeam(t *testing.T) {
	root := filepath.Join("..")
	headers := []string{"x-forwarded-for", "cf-connecting-ip", "x-real-ip", "forwarded", "true-client-ip"}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(path)
		if d.IsDir() {
			if strings.HasSuffix(rel, "/paneltest") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) //nolint:gosec // a path of the walked source tree
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.SelectorExpr:
				// The listener's connection cap counts socket peers in
				// internal/shared/connlimit (SPEC-0014 D3, TASK-0231),
				// outside the panel tree.
				if v.Sel.Name == "RemoteAddr" {
					t.Errorf("%s reads RemoteAddr; use authhttp.ClientIP", rel)
				}
			case *ast.BasicLit:
				if v.Kind == token.STRING {
					s, _ := strconv.Unquote(v.Value)
					for _, h := range headers {
						if strings.EqualFold(s, h) {
							t.Errorf("%s names the forwarding header %q; only internal/shared/clientip reads it", rel, s)
						}
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TASK-0092 review L2: the proxy settings are a snapshot, not a query per
// request. A committed update through the store applies to the next
// request; a write the store does not see (another process) is picked up
// after admin.ProxyRefresh.
func TestProxyConfigSnapshot(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	u := p.CreateUser("visitor", false)
	clientOf := func() string {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Headers: map[string]string{"X-Forwarded-For": "203.0.113.7"},
			Body: map[string]string{"identifier": u.Username, "password": u.Password}})
		if res.Status != http.StatusOK {
			t.Fatalf("login: %d %s", res.Status, res.Body)
		}
		var ip string
		if err := p.Pool.QueryRow(ctx, `SELECT ip FROM auth.sessions WHERE user_id = $1 ORDER BY id DESC LIMIT 1`, u.ID).Scan(&ip); err != nil {
			t.Fatal(err)
		}
		return ip
	}
	if ip := clientOf(); ip != "127.0.0.1" {
		t.Fatalf("no trusted proxy: %s", ip)
	}
	if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"security.trusted_proxies": {Value: "127.0.0.1/32"}}); err != nil {
		t.Fatal(err)
	}
	if ip := clientOf(); ip != "203.0.113.7" {
		t.Fatalf("after the update through the store: %s", ip)
	}
	// Another process clears the list: the snapshot holds until it is
	// older than ProxyRefresh.
	if _, err := p.Pool.Exec(ctx, `UPDATE platform.settings SET value = '""' WHERE key = 'security.trusted_proxies'`); err != nil {
		t.Fatal(err)
	}
	if ip := clientOf(); ip != "203.0.113.7" {
		t.Fatalf("the snapshot was not used: %s", ip)
	}
	p.Clock.Advance(admin.ProxyRefresh + time.Second)
	if ip := clientOf(); ip != "127.0.0.1" {
		t.Fatalf("after ProxyRefresh: %s", ip)
	}
}
