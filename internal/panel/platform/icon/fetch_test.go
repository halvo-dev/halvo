package icon_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/upload"
)

const (
	publicAddr = "93.184.215.14"
	otherAddr  = "93.184.215.20"
	secretPart = "TOKEN-MARKER"
)

type fetchEnv struct {
	*testing.T
	svc    *icon.Service
	web    *paneltest.FakeWeb
	clock  *clock.Manual
	logs   *bytes.Buffer
	own    []netip.Addr
	ownErr error
	seen   []*http.Request
	pool   *pgxpool.Pool
}

// newFetchEnv serves pictures and redirects on example.com, the name of the
// test certificate.
func newFetchEnv(t *testing.T) *fetchEnv {
	t.Helper()
	e := &fetchEnv{T: t, clock: clock.NewManual(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), logs: &bytes.Buffer{}}
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewNRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	e.web = paneltest.NewFakeWeb(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.seen = append(e.seen, r.Clone(context.Background()))
		switch r.URL.Path {
		case "/a.png":
			http.SetCookie(w, &http.Cookie{Name: "c", Value: "1", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			_, _ = w.Write(pic.Bytes())
		case "/text":
			_, _ = w.Write([]byte("hello"))
		case "/big":
			_, _ = w.Write(make([]byte, icon.MaxSourceBytes+1))
		case "/slow":
			<-r.Context().Done()
		case "/missing":
			http.NotFound(w, r)
		case "/to":
			http.Redirect(w, r, r.URL.Query().Get("u"), http.StatusFound) //nolint:gosec // the test server redirects to the hosts under test on purpose
		default:
			var n int
			if _, err := fmt.Sscanf(r.URL.Path, "/redirect/%d", &n); err != nil || n < 1 {
				http.NotFound(w, r)
				return
			}
			to := "/a.png"
			if n > 1 {
				to = fmt.Sprintf("/redirect/%d", n-1)
			}
			http.SetCookie(w, &http.Cookie{Name: "c", Value: "1", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			http.Redirect(w, r, to, http.StatusFound)
		}
	}))
	e.web.PublicHost()
	e.pool = paneltest.PoolFor(t, paneltest.DatabaseURL(t))
	var err error
	if e.svc, err = icon.New(icon.Config{Pool: e.pool, Uploads: upload.NewReader(), Clock: e.clock, Logger: slog.New(slog.NewTextHandler(e.logs, nil)), Public: e.web.Config,
		OwnAddresses: func(context.Context) ([]netip.Addr, error) { return e.own, e.ownErr }}); err != nil {
		t.Fatal(err)
	}
	return e
}

// fetch uses a new caller each time, so no test but the one of the limit
// meets the limit.
func (e *fetchEnv) fetch(url string) (icon.Icon, error) {
	e.clock.Advance(icon.FetchWindow)
	return e.svc.Fetch(e.Context(), "usr_a", url)
}

func (e *fetchEnv) refused(name, url string, dials int) {
	e.Helper()
	before := len(e.web.Dials())
	_, err := e.fetch(url)
	p, ok := errors.AsType[*problem.Error](err)
	if !ok || p.Code != apierrors.IconFetchFailed {
		e.Errorf("%s: %v, want icon_fetch_failed", name, err)
		return
	}
	if n := len(e.web.Dials()) - before; n != dials {
		e.Errorf("%s: %d connections, want %d", name, n, dials)
	}
	w := httptest.NewRecorder()
	problem.Write(w, httptest.NewRequestWithContext(e.Context(), http.MethodPost, "/", nil), slog.New(slog.NewTextHandler(e.logs, nil)), err)
	for _, part := range []string{secretPart, "example.com", publicAddr} {
		if strings.Contains(w.Body.String(), part) || strings.Contains(e.logs.String(), part) {
			e.Errorf("%s: the answer or the log holds %q: %s %s", name, part, w.Body, e.logs)
		}
	}
}

// Task: TASK-0571
func TestFetch(t *testing.T) {
	e := newFetchEnv(t)
	for _, url := range []string{"https://example.com/a.png?t=" + secretPart, "https://example.com/redirect/3"} {
		i, err := e.fetch(url)
		if err != nil {
			t.Fatalf("%s: %v", url, err)
		}
		if i.Width != 64 || i.Height != 64 || !i.UpdatedAt.Equal(e.clock.Now()) {
			t.Errorf("%s: %d × %d at %v", url, i.Width, i.Height, i.UpdatedAt)
		}
	}
	for _, r := range e.seen {
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Method != http.MethodGet || r.Header.Get("Referer") != "https://example.com/" {
			t.Errorf("%s was sent with %v", r.URL, r.Header)
		}
		if ua := strings.ToLower(r.UserAgent()); strings.Contains(ua, "halvo") {
			t.Errorf("user agent %q names the panel", ua)
		}
	}
	if _, err := e.fetch("https://example.com/text"); problem.CodeOf(err) != apierrors.IconInvalid {
		t.Errorf("no picture: %v, want icon_invalid", err)
	}
}

// Task: TASK-0571
func TestFetchFailures(t *testing.T) {
	e := newFetchEnv(t)
	e.refused("status 404", "https://example.com/missing?t="+secretPart, 1)
	e.refused("body over 1 MiB", "https://example.com/big?t="+secretPart, 1)
	e.refused("four redirects", "https://example.com/redirect/4", 1)
	e.refused("unknown name", "https://"+secretPart+".example/a.png", 0)
	e.svc.SetTimeout(50 * time.Millisecond)
	e.refused("no answer in time", "https://example.com/slow?t="+secretPart, 1)
}

// S-15, SSRF: no address that is not public is reached, neither directly,
// through a name nor through a redirect, and no other scheme or user info.
//
// Task: TASK-0571
func TestAttackIconFetchTargets(t *testing.T) {
	e := newFetchEnv(t)
	for name, addr := range map[string]string{
		"loopback": "127.0.0.1", "loopback v6": "::1", "private 10": "10.0.0.5", "private 172": "172.17.0.1", "private 192": "192.168.1.1",
		"link local": "169.254.10.10", "metadata": "169.254.169.254", "metadata v6": "fd00:ec2::254", "link local v6": "fe80::1", "unique local": "fd12::1",
		"carrier NAT": "100.64.0.1", "multicast": "224.0.0.1", "unspecified": "0.0.0.0", "mapped loopback": "::ffff:127.0.0.1",
	} {
		host := addr
		if strings.Contains(addr, ":") {
			host = "[" + addr + "]"
		}
		e.refused(name, "https://"+host+"/a.png", 0)
		e.web.Resolve("inside.example", addr)
		e.refused(name+" by name", "https://inside.example/a.png", 0)
		e.web.Resolve("inside.example", publicAddr, addr)
		e.refused(name+" as second answer", "https://inside.example/a.png", 0)
		e.refused("redirect to "+name, "https://example.com/to?u=https://"+host+"/a.png", 1)
	}
	e.refused("redirect to http", "https://example.com/to?u=http://example.com/a.png", 1)
	e.refused("user info", "https://user:"+secretPart+"@example.com/a.png", 0)
	e.refused("no host", "https:///a.png", 0)
	e.refused("invalid escape", "https://example.com/%zz", 0)
}

// The panel's and the nodes' own public addresses are refused on every port,
// also after a redirect. If they cannot be determined, nothing is fetched.
//
// Task: TASK-0571
func TestAttackIconFetchOwnAddresses(t *testing.T) {
	e := newFetchEnv(t)
	e.web.Resolve("node.example", otherAddr)
	e.web.Route(otherAddr + ":443")
	e.own = []netip.Addr{netip.MustParseAddr("::ffff:" + otherAddr), netip.MustParseAddr("2606:2800:21f:cb07::1")}
	e.refused("own address", "https://"+otherAddr+"/a.png", 0)
	e.refused("own address by name", "https://node.example/a.png", 0)
	e.refused("own address, another port", "https://node.example:8443/a.png", 0)
	e.refused("own v6 address", "https://[2606:2800:21f:cb07::1]/a.png", 0)
	e.refused("redirect to an own address", "https://example.com/to?u=https://node.example/a.png", 1)
	if _, err := e.fetch("https://example.com/a.png"); err != nil {
		t.Errorf("another address: %v", err)
	}
	e.ownErr = errors.New("no database")
	e.refused("own addresses unknown", "https://example.com/a.png", 0)
}

// S-09: ten fetches per caller and ten minutes, refused ones included; one
// caller does not use up another's.
//
// Task: TASK-0571
func TestFetchLimit(t *testing.T) {
	e := newFetchEnv(t)
	for n := range icon.FetchLimit {
		url := "https://example.com/a.png"
		if n%2 == 1 {
			url = "https://127.0.0.1/a.png"
		}
		if _, err := e.svc.Fetch(t.Context(), "usr_a", url); problem.CodeOf(err) == apierrors.RateLimited {
			t.Fatalf("fetch %d is over the limit", n+1)
		}
	}
	seen := len(e.seen)
	_, err := e.svc.Fetch(t.Context(), "usr_a", "https://example.com/a.png")
	if p, ok := errors.AsType[*problem.Error](err); !ok || p.Code != apierrors.RateLimited || p.RetryAfter <= 0 || p.RetryAfter > icon.FetchWindow {
		t.Errorf("fetch 11: %v", err)
	}
	if len(e.seen) != seen {
		t.Error("the refused fetch was sent")
	}
	if _, err := e.svc.Fetch(t.Context(), "usr_b", "https://example.com/a.png"); err != nil {
		t.Errorf("another caller: %v", err)
	}
	if _, err := e.fetch("https://example.com/a.png"); err != nil {
		t.Errorf("after the window: %v", err)
	}
}

// The log says why a fetch failed, which the answer does not.
//
// Task: TASK-0571
func TestFetchFailureReasons(t *testing.T) {
	e := newFetchEnv(t)
	e.web.Resolve("node.example", otherAddr)
	e.web.Route(otherAddr + ":443")
	e.own = []netip.Addr{netip.MustParseAddr(otherAddr)}
	for url, want := range map[string]string{
		"https://127.0.0.1/a.png":                            "address not allowed",
		"https://node.example/a.png":                         "address not allowed",
		"https://example.com/to?u=https://192.168.0.1/a.png": "address not allowed",
		"https://example.com/to?u=http://example.com/a.png":  "redirect not followed",
		"https://gone.example/a.png":                         "DNS lookup",
	} {
		e.logs.Reset()
		if _, err := e.fetch(url); err == nil {
			t.Errorf("%s: fetched", url)
		}
		if !strings.Contains(e.logs.String(), `reason="`+want+`"`) {
			t.Errorf("%s: %s, want %q", url, e.logs, want)
		}
	}
}
