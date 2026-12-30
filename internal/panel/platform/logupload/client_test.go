package logupload_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/logupload"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

func protected(deny ...netip.AddrPort) logupload.Protection {
	return func(context.Context) ([]netip.AddrPort, []netip.Addr, error) { return deny, nil, nil }
}

// The exception for a private target belongs to the request that asks for it.
// It never reaches the panel's own listeners, and every other rule stays:
// https, no redirect, a bounded answer.
//
// Task: TASK-0543 AC-02
func TestClientPrivateTarget(t *testing.T) {
	var hits atomic.Int64
	web := paneltest.NewFakeWeb(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(rw, r, "/ok", http.StatusTemporaryRedirect)
		case "/long":
			_, _ = io.WriteString(rw, strings.Repeat("a", logupload.MaxResponseBytes+1))
		default:
			_, _ = io.WriteString(rw, strings.Repeat("a", logupload.MaxResponseBytes))
		}
	}))
	address := netip.MustParseAddrPort(web.Server.Listener.Addr().String())
	elsewhere := netip.AddrPortFrom(address.Addr(), address.Port()^1)
	wildcard := netip.AddrPortFrom(netip.IPv4Unspecified(), address.Port())
	target := "https://" + address.String()
	for _, c := range []struct {
		name       string
		url        string
		private    bool
		protection logupload.Protection
		status     int
		hits       int64
		err        error
	}{
		{"admitted", target + "/ok", true, protected(elsewhere), 200, 1, nil},
		{"without the exception, after a request with it", target + "/ok", false, protected(elsewhere), 0, 0, safehttp.ErrBlockedAddress},
		{"a listener of the panel", target + "/ok", true, protected(elsewhere, address), 0, 0, safehttp.ErrBlockedAddress},
		{"a listener on every address", target + "/ok", true, protected(wildcard), 0, 0, safehttp.ErrBlockedAddress},
		{"unknown listeners", target + "/ok", true, protected(), 0, 0, errors.ErrUnsupported},
		{"http", "http://" + address.String() + "/ok", true, protected(elsewhere), 0, 0, safehttp.ErrWrongAuthority},
		{"http to a public target", "http://" + web.PublicHost() + "/ok", false, protected(elsewhere), 0, 0, safehttp.ErrWrongAuthority},
		{"a redirect", target + "/redirect", true, protected(elsewhere), 307, 1, safehttp.ErrRedirect},
		{"a long answer", target + "/long", true, protected(elsewhere), 200, 1, safehttp.ErrResponseTooLarge},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, err := logupload.NewClient(web.Config, c.protection)
			if err != nil {
				t.Fatal(err)
			}
			if c.name == "without the exception, after a request with it" {
				if _, err := client.Post(t.Context(), logupload.Request{URL: c.url, AllowPrivate: true}); err != nil {
					t.Fatal(err)
				}
			}
			hits.Store(0)
			got, err := client.Post(t.Context(), logupload.Request{URL: c.url, AllowPrivate: c.private, ContentType: "text/plain", Body: []byte("body")})
			if got.Status != c.status || hits.Load() != c.hits || got.Sent != (c.hits > 0) {
				t.Errorf("status %d, sent %v, %d requests: %v", got.Status, got.Sent, hits.Load(), err)
			}
			if c.err == nil && (err != nil || len(got.Body) != logupload.MaxResponseBytes) || c.err != nil && err == nil {
				t.Errorf("%d bytes, %v; want %v", len(got.Body), err, c.err)
			}
			if c.err != nil && c.name != "unknown listeners" && !errors.Is(err, c.err) {
				t.Errorf("%v, want %v", err, c.err)
			}
		})
	}
	// The panel behind an address that no local interface has, such as a NAT.
	own := netip.MustParseAddr("10.255.255.254")
	client, err := logupload.NewClient(web.Config, func(context.Context) ([]netip.AddrPort, []netip.Addr, error) {
		return []netip.AddrPort{wildcard}, []netip.Addr{own}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := client.Post(t.Context(), logupload.Request{URL: "https://" + netip.AddrPortFrom(own, wildcard.Port()).String(), AllowPrivate: true}); got.Sent || !errors.Is(err, safehttp.ErrBlockedAddress) {
		t.Errorf("the panel's own address: %+v, %v", got, err)
	}
	if _, err := logupload.NewClient(web.Config, nil); err == nil {
		t.Error("a client without the panel's own addresses")
	}
}

type resolverFunc func() ([]netip.Addr, error)

func (f resolverFunc) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) { return f() }

// The client asks once more whether it may send, after the lookup and before
// it connects: for a name and an address, public and private, and also when a
// connection is still open.
//
// Task: TASK-0543 AC-01
func TestClientAsksBeforeItConnects(t *testing.T) {
	off := errors.New("turned off")
	var hits atomic.Int64
	web := paneltest.NewFakeWeb(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	address := netip.MustParseAddrPort(web.Server.Listener.Addr().String())
	allowed := true
	cfg := web.Config
	lookups := 0
	cfg.Resolver = resolverFunc(func() ([]netip.Addr, error) {
		lookups++
		allowed = false
		return web.Config.Resolver.LookupNetIP(t.Context(), "ip", web.PublicHost())
	})
	client, err := logupload.NewClient(cfg, protected(netip.AddrPortFrom(address.Addr(), address.Port()^1)))
	if err != nil {
		t.Fatal(err)
	}
	still := func(context.Context) error {
		if allowed {
			return nil
		}
		return off
	}
	for _, c := range []struct {
		name    string
		request logupload.Request
		allowed bool // before the lookup
	}{
		{"a name", logupload.Request{URL: "https://" + web.PublicHost() + "/x"}, true},
		{"a name with the exception", logupload.Request{URL: "https://" + web.PublicHost() + "/x", AllowPrivate: true}, true},
		{"an address", logupload.Request{URL: "https://" + address.String() + "/x", AllowPrivate: true}, false},
	} {
		allowed, lookups = c.allowed, 0
		c.request.Still = still
		if got, err := client.Post(t.Context(), c.request); got.Sent || got.Status != 0 || !errors.Is(err, off) {
			t.Errorf("%s: %+v, %v", c.name, got, err)
		}
		if d := web.Dials(); len(d) != 0 || hits.Load() != 0 || (lookups > 0) != c.allowed {
			t.Errorf("%s: %d lookups, connections %v", c.name, lookups, d)
		}
	}
	open := logupload.Request{URL: "https://" + web.PublicHost() + "/x"}
	if _, err := client.Post(t.Context(), open); err != nil || hits.Load() != 1 {
		t.Fatalf("%d requests, %v", hits.Load(), err)
	}
	open.Still, allowed = still, false
	if _, err := client.Post(t.Context(), open); !errors.Is(err, off) || hits.Load() != 1 {
		t.Errorf("over the open connection: %d requests, %v", hits.Load(), err)
	}
}

type deadlineResolver struct{ left time.Duration }

func (r *deadlineResolver) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	if at, ok := ctx.Deadline(); ok {
		r.left = time.Until(at)
	}
	return nil, errors.New("no such host")
}

// A target that hangs costs at most 10 seconds, the lookup included.
//
// Task: TASK-0543 AC-02
func TestClientTimeout(t *testing.T) {
	resolver := &deadlineResolver{}
	client, err := logupload.NewClient(safehttp.PublicConfig{Resolver: resolver}, protected(netip.MustParseAddrPort("192.0.2.1:1")))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := client.Post(t.Context(), logupload.Request{URL: "https://paste.example.com", AllowPrivate: true}); err == nil || got.Sent || resolver.left <= 0 || resolver.left > 10*time.Second {
		t.Errorf("%+v, %v: %s left at the lookup, want at most 10 s", got, err, resolver.left)
	}
}

// The panel sends an upload to a private paste server only when the operator
// allows it, and never to itself.
//
// Task: TASK-0543 AC-02
func TestUploadToAPrivateTarget(t *testing.T) {
	w := newPasteWorld(t)
	target := "https://" + w.web.Server.Listener.Addr().String() + "/new"
	w.set(map[string]any{"integrations.paste.enabled": true, "integrations.paste.url": target, "integrations.telemetry.allow_private_network": true})
	body := digest(w.preview(w.logPath() + "/upload-preview"))
	refused(t, "a private target", w.post(w.logPath()+"/upload", body), http.StatusBadGateway, apierrors.IntegrationFailed)
	if len(w.sent()) != 0 {
		t.Fatal("the private target got a request")
	}
	w.set(map[string]any{"integrations.paste.allow_private_network": true})
	if res := w.post(w.logPath()+"/upload", body); res.Status != http.StatusOK || len(w.sent()) != 1 {
		t.Errorf("an allowed private target: %d %s", res.Status, res.Body)
	}
	before := strings.Count(w.p.Logs.String(), safehttp.ErrBlockedAddress.Error())
	w.set(map[string]any{"integrations.paste.url": "https://" + w.p.PublicURL.Host + "/new"})
	refused(t, "the panel itself", w.post(w.logPath()+"/upload", body), http.StatusBadGateway, apierrors.IntegrationFailed)
	if n := strings.Count(w.p.Logs.String(), safehttp.ErrBlockedAddress.Error()); n != before+1 {
		t.Errorf("the panel was not blocked before the connection:\n%s", w.p.Logs)
	}
}

// Everything the integrations send goes through safehttp: their code has no
// other client.
//
// Task: TASK-0543 AC-01
func TestIntegrationsHaveOneClient(t *testing.T) {
	files, err := filepath.Glob("*.go")
	more, moreErr := filepath.Glob("../../telemetry/*.go")
	if err != nil || moreErr != nil || len(files) < 4 || len(more) < 4 {
		t.Fatalf("%d and %d files: %v, %v", len(files), len(more), err, moreErr)
	}
	for _, name := range append(files, more...) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name) //nolint:gosec // the sources of the two packages
		if err != nil {
			t.Fatal(err)
		}
		if found := regexp.MustCompile(`http\.(DefaultClient|DefaultTransport|Get|Head|Post|PostForm|Client\{|Transport\{)|net\.Dial|tls\.Dial`).Find(source); found != nil {
			t.Errorf("%s uses %s", name, found)
		}
	}
}
